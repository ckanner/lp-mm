"""Offline validation with disposable test certificates and synthetic image references."""

import copy
import ipaddress
import json
import pathlib
import re
import subprocess
import tempfile
import unittest
import unittest.mock

from check_egress import GATEWAY, MAIL, POST, domains

SEOUL = pathlib.Path(__file__).resolve().parent
SOURCE = SEOUL / "nomad"
INSTITUTION = {"platform-api", "platform-site", "ops-api", "ops-site", "worker"}
WALLET = {"wallet-api", "wallet-site"}
SWITCHES = dict.fromkeys(("LPMM_ENABLE_OTC_DESK", "LPMM_ENABLE_INSTITUTION_CREDIT"), "true")


def exits(groups, market, mail=""):
    """Raise unless the worker alone is sent to the proxy, for the names that it admits, and the wallet API to one mail server at most."""
    for name, group in groups.items():
        config = group["Tasks"][0]["Config"]
        if name == "worker":
            expected = ["--action", "worker", "--market", market]
            if market == "testnet":
                expected += ["--testnet-file", "/srv/lpmm/spot-testnet.json"]
            if config["args"] != expected:
                raise ValueError("market source")
            if config.get("extra_hosts") != [f"{host}:{GATEWAY}" for host in domains(market)]:
                raise ValueError("names differ from the proxy")
        elif {k: v for k, v in config.items() if k == "extra_hosts"} != ({"extra_hosts": [f"{mail}:{POST}"]} if mail and name == "wallet-api" else {}):
            raise ValueError(name + " has an exit")


class TestSeoul(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = pathlib.Path(temp.name)
        self.images = {k: "registry.example.test/" + k + "@sha256:" + "1" * 64
                       for k in ("platform", "ops", "wallet", "backend")}

    def nomad(self, *args, success=True):
        result = subprocess.run(["nomad", *map(str, args)], cwd=self.root,
                                capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode == 0, success, result.stderr)
        return result.stdout + result.stderr

    def test_agent(self):
        self.assertIn("Nomad v2.1.1", self.nomad("version"))
        self.nomad("fmt", "-check", SOURCE)
        self.nomad("tls", "ca", "create")
        self.nomad("tls", "cert", "create", "-server")
        config = (SOURCE / "agent.hcl").read_text()
        # Each group mounts its own directory only, and always read-only.
        volumes = re.findall(r'host_volume "([^"]+)" \{\s+path\s+= "([^"]+)"\s+read_only = true\s+\}', config)
        self.assertEqual(dict(volumes), {name: "/etc/octoport/" + name for name in INSTITUTION | WALLET})
        self.assertEqual(config.count("host_volume "), len(volumes))
        for target, origin in [("ca", "nomad-agent-ca"), ("server", "global-server-nomad"),
                               ("server-key", "global-server-nomad-key")]:
            config = config.replace(f"/etc/nomad.d/tls/{target}.pem", str(self.root / f"{origin}.pem"))
        (self.root / "agent.hcl").write_text(config)
        output = self.nomad("config", "validate", "agent.hcl")
        self.assertNotIn("Error when parsing TLS", output)
        self.assertIn("Configuration is valid", output)

    def job(self, success=True, override="", wallet=None, market="testnet", documents=None, channels=None, **more):
        text = "images = " + json.dumps(self.images) + "\nops_backend = " + json.dumps(override)
        text += "".join(f"\n{name} = {json.dumps(value)}" for name, value in more.items())
        if market is not None:
            text += "\nmarket = " + json.dumps(market)
        if wallet is not None:
            text += "\nwallet_enabled = " + json.dumps(wallet)
        if documents is not None:
            text += "\nwallet_documents_enabled = " + json.dumps(documents)
        if channels is not None:
            text += "\nwallet_channels_enabled = " + json.dumps(channels)
        (self.root / "images.vars").write_text(text)
        return self.nomad("job", "run", "-output", "-var-file=images.vars",
                          SOURCE / "lpmm.nomad.hcl", success=success)

    def test_reject_tags(self):
        for role in self.images:
            with self.subTest(role=role), unittest.mock.patch.dict(self.images, {role: "registry.example.test/lpmm:latest"}):
                self.assertIn("by digest", self.job(success=False))
        # A variable file from before the wallet cannot be reused unnoticed.
        del self.images["wallet"]
        self.assertIn('"wallet" is required', self.job(success=False))

    def test_market_is_named(self):
        self.assertIn('Unset variable "market"', self.job(success=False, market=None))
        for market in ("", "kraken", "synthetic", "MULTI", "multi "):
            with self.subTest(market=market):
                self.assertIn("Name the market source", self.job(success=False, market=market))

    def test_only_the_worker_has_an_exit(self):
        self.assertEqual((len(domains("multi")), len(domains("testnet"))), (4, 5))
        for market, other in (("testnet", "multi"), ("multi", "testnet")):
            groups, _ = self.groups(wallet=True, market=market)
            exits(groups, market)
            hosts = groups["worker"]["Tasks"][0]["Config"]["extra_hosts"]
            for name, value in [(name, hosts[:1]) for name in INSTITUTION | WALLET if name != "worker"] + [
                    ("platform-api", []), ("worker", hosts[1:]), ("worker", hosts + ["api.example.test:" + GATEWAY]), ("worker", None),
                    ("worker", [hosts[0].replace(GATEWAY, "203.0.113.10"), *hosts[1:]])]:
                with self.subTest(market=market, name=name, value=value):
                    changed = copy.deepcopy(groups)
                    changed[name]["Tasks"][0]["Config"]["extra_hosts"] = value
                    with self.assertRaises(ValueError):
                        exits(changed, market)
            with self.assertRaises(ValueError):
                exits(groups, other)
        # Choosing the source restarts the worker and nobody else.
        testnet, _ = self.groups(wallet=True)
        self.assertEqual({name for name in groups if groups[name] != testnet[name]}, {"worker"})
        # The testnet credentials lie in the directory of the worker, which no other group mounts.
        for name, group in testnet.items():
            self.assertEqual([(v["Source"], v["ReadOnly"]) for v in group["Volumes"].values()], [(name, True)])
            self.assertEqual("spot-testnet" in json.dumps(group), name == "worker")

    def test_ops_patch(self):
        self.assertIn("by digest", self.job(success=False, override="registry.example.test/api:latest"))
        patch = "registry.example.test/backend@sha256:" + "2" * 64
        for override in ("", patch):
            groups = json.loads(self.job(override=override))["Job"]["TaskGroups"]
            actual = {g["Name"]: g["Tasks"][0]["Config"]["image"] for g in groups}
            self.assertEqual(actual, {
                "ops-site": self.images["ops"], "platform-site": self.images["platform"],
                "ops-api": override or self.images["backend"],
                "platform-api": self.images["backend"], "worker": self.images["backend"],
            })

    def groups(self, **options):
        job = json.loads(self.job(**options))["Job"]
        return {g["Name"]: g for g in job["TaskGroups"]}, {k: v for k, v in job.items() if k != "TaskGroups"}

    def test_wallet_is_a_separate_change(self):
        closed, base = self.groups()
        self.assertEqual(set(closed), INSTITUTION)
        self.assertEqual(self.groups(wallet=False), (closed, base))
        # Opening or closing the wallet never restarts an institution service.
        opened, same = self.groups(wallet=True)
        self.assertEqual(set(opened), INSTITUTION | WALLET)
        self.assertEqual(({name: opened[name] for name in INSTITUTION}, same), (closed, base))
        # Before the wallet, institution and monitoring groups reserve 4544 MiB of
        # a node that has less than 5120 left for tasks.
        memory = {n: g["Tasks"][0]["Resources"]["MemoryMB"] for n, g in opened.items()}
        monitor = re.findall(r"\(1[0-3], (\d+)\)", (SEOUL / "monitor/render.py").read_text())
        self.assertEqual((sum(memory[n] for n in INSTITUTION), sum(map(int, monitor))), (3328, 1216))
        self.assertEqual({n: memory[n] for n in WALLET}, {"wallet-site": 112, "wallet-api": 112})
        # The optional patch reaches the operations API alone, not the wallet.
        patch = "registry.example.test/backend@sha256:" + "2" * 64
        patched, _ = self.groups(wallet=True, override=patch)
        self.assertEqual({n for n, g in patched.items() if g["Tasks"][0]["Config"]["image"] == patch}, {"ops-api"})

    def test_wallet_file_is_a_separate_change(self):
        closed, opened = self.groups(), self.groups(wallet=True)
        # Without the file, or without the wallet, the other values change nothing at all.
        more = {"wallet_smtp_host": MAIL, "wallet_api_memory": 160}
        self.assertEqual(self.groups(wallet=True, wallet_file=False, **more), opened)
        self.assertEqual(self.groups(wallet_file=True, **more), closed)
        for given, mail, memory in (({}, "", 112), ({"wallet_api_memory": 160}, "", 160), (more, MAIL, 160)):
            with self.subTest(given=given):
                groups, base = self.groups(wallet=True, wallet_file=True, **given)
                self.assertEqual(base, opened[1])
                expected = copy.deepcopy(opened[0])
                task = expected["wallet-api"]["Tasks"][0]
                # Only the path is named. What the file holds appears nowhere in the job.
                task["Config"]["args"] += ["--wallet-file", "/srv/lpmm/wallet.json"]
                task["Env"] = {"GOMEMLIMIT": "56MiB"}
                task["Resources"]["MemoryMB"] = memory
                if mail:
                    task["Config"]["extra_hosts"] = [f"{mail}:{POST}"]
                self.assertEqual(groups, expected)
                exits(groups, "testnet", mail)
                for other in {"", MAIL, "other.example.test"} - {mail}:
                    with self.assertRaises(ValueError):
                        exits(groups, "testnet", other)
                changed = copy.deepcopy(groups)
                changed["wallet-site"]["Tasks"][0]["Config"]["extra_hosts"] = [f"{MAIL}:{POST}"]
                with self.assertRaises(ValueError):
                    exits(changed, "testnet", mail)
        for host in ("192.0.2.1", "mail", "Mail.example.test", "mail.example.test:465", "mail.example.test ", "a.example.test b.example.test", "-a.example.test",
                     "*.example.test", "169.254.169.254", "https://mail.example.test"):
            with self.subTest(host=host):
                self.assertIn("Name one mail server", self.job(success=False, wallet=True, wallet_file=True, wallet_smtp_host=host))
        for memory in (111, 257, 0):
            with self.subTest(memory=memory):
                self.assertIn("between 112 and 256", self.job(success=False, wallet=True, wallet_file=True, wallet_api_memory=memory))

    def test_documents_are_a_third_change(self):
        self.one_more("documents", "wallet-documents")

    def test_channels_are_a_fourth_change(self):
        self.one_more("channels", "wallet-channels", {"GOMEMLIMIT": "64MiB"})
        # Neither needs the other, and both together are the two changes and no more.
        opened, base = self.groups(wallet=True)
        papers, _ = self.groups(wallet=True, documents=True)
        channels, _ = self.groups(wallet=True, channels=True)
        self.assertEqual(self.groups(wallet=True, documents=True, channels=True), ({**opened, **papers, **channels}, base))
        self.assertNotEqual(*(g["Tasks"][0]["Config"]["ipv4_address"] for g in (papers["wallet-documents"], channels["wallet-channels"])))

    def one_more(self, option, name, env=None):
        """The option adds this one background group beside the wallet, and touches nothing else."""
        closed, _ = self.groups()
        opened, base = self.groups(wallet=True)
        self.assertEqual(self.groups(wallet=True, **{option: False}), (opened, base))
        # Alone it opens nothing.
        self.assertEqual(self.groups(**{option: True}), (closed, base))
        checked, same = self.groups(wallet=True, **{option: True})
        self.assertEqual(set(checked) - set(opened), {name})
        self.assertEqual(({n: checked[n] for n in opened}, same), (opened, base))
        group = checked[name]
        task = group["Tasks"][0]
        self.assertEqual(task["Config"]["args"], ["--action", name, "--wallet-file", "/srv/lpmm/wallet.json"])
        self.assertEqual((task["Config"]["image"], task["Config"]["network_mode"]), (self.images["backend"], "octoport-wallet"))
        self.assertNotIn(task["Config"]["ipv4_address"], {g["Tasks"][0]["Config"]["ipv4_address"] for g in opened.values()})
        self.assertEqual((task["User"], task["Env"] or {}, task["Resources"]["MemoryMB"]), ("65532:65532", env or {}, 112))
        # Its own directory, so that the API never sees what this process may read.
        self.assertEqual([(v["Source"], v["ReadOnly"]) for v in group["Volumes"].values()], [(name, True)])
        # The accounts of the API are another change. Neither touches the group of the other.
        both, _ = self.groups(wallet=True, wallet_file=True, wallet_api_memory=160, wallet_smtp_host=MAIL, **{option: True})
        self.assertEqual({n for n in both if both[n] != checked[n]}, {"wallet-api"})
        self.assertEqual(set(both), set(checked))
        exits(both, "testnet", MAIL)
        exits(checked, "testnet")

    def test_topology(self):
        for wallet in (False, True):
            with self.subTest(wallet=wallet):
                self.topology(wallet)

    def topology(self, wallet):
        groups, _ = self.groups(wallet=wallet)
        sites = ("platform", "ops", "wallet") if wallet else ("platform", "ops")
        addresses = {}
        for name, group in groups.items():
            self.assertEqual(group["Count"], 1)
            # The worker keeps trying in the same allocation, so there is never a second one. The others stop and wait for a person.
            self.assertEqual({k: v for k, v in group["RestartPolicy"].items() if k in ("Attempts", "Interval", "Delay", "Mode")},
                             {"Attempts": 3, "Interval": 600 * 10**9, "Delay": 15 * 10**9, "Mode": "delay" if name == "worker" else "fail"})
            self.assertEqual((group["ReschedulePolicy"]["Attempts"], group["ReschedulePolicy"]["Unlimited"]), (0, False))
            self.assertEqual(group["Update"]["Canary"], 0)
            self.assertEqual(group["Volumes"]["runtime"]["Source"], name)
            self.assertTrue(group["Volumes"]["runtime"]["ReadOnly"])
            self.assertFalse(group["Networks"] or group["Services"])
            task, = group["Tasks"]
            self.assertEqual(task["User"], "65532:65532")
            cfg = task["Config"]
            self.assertTrue(cfg["readonly_rootfs"])
            # One internal network each, nothing published on the host.
            self.assertFalse({"ports", "port_map", "privileged", "networks", "dns", "links"} & cfg.keys())
            self.assertEqual(cfg["network_mode"], "octoport-" + name.split("-")[0])
            addresses.setdefault(cfg["network_mode"], []).append(ipaddress.ip_address(cfg["ipv4_address"]))
            self.assertEqual(task["Env"] or {} if name.endswith(("api", "worker")) else {},
                             SWITCHES if name == "platform-api" else {})
        # No subnet serves two networks, so no group reaches another one's.
        subnets = {net: {ipaddress.ip_network(f"{ip}/24", strict=False) for ip in ips} for net, ips in addresses.items()}
        self.assertTrue(all(len(found) == 1 for found in subnets.values()))
        self.assertEqual(len(set.union(*subnets.values())), len(sites) + 1)
        self.assertEqual(len({ip for ips in addresses.values() for ip in ips}), len(groups))
        exits(groups, "testnet")
        for site in sites:
            web = groups[site + "-site"]["Tasks"][0]
            api = groups[site + "-api"]["Tasks"][0]["Config"]
            self.assertEqual(api["args"][:3:2], ["--action", "--" + site])
            self.assertEqual(api["args"][1], site)
            self.assertEqual(api["args"][3].split(":")[0], api["ipv4_address"])
            self.assertEqual(api["args"][7], web["Config"]["ipv4_address"])
            # The operations API alone finds the program that shows documents in its image.
            self.assertEqual(api["args"][8:], ["--preview-dir", "/page"] if site == "ops" else [])
            self.assertEqual(web["Env"]["LPMM_SITE_API"], "https://" + api["args"][3])
            self.assertEqual(web["Env"]["LPMM_SITE_ORIGIN"], api["args"][5])
            # The small wallet group was measured with this option. The others keep Node's defaults.
            self.assertEqual(web["Env"].get("NODE_OPTIONS"), "--max-semi-space-size=1" if site == "wallet" else None)

    def test_wallet_stays_private(self):
        groups, _ = self.groups(wallet=True)
        origin = groups["wallet-site"]["Tasks"][0]["Env"]["LPMM_SITE_ORIGIN"]
        self.assertEqual(origin, "https://wallet.localhost:15175")
        # The public edge knows neither the name nor the network of the wallet.
        edge = (SEOUL / "edge/Caddyfile").read_text()
        self.assertIn("172.28.20.31", edge)
        for private in ("wallet", "15175", "172.28.24."):
            self.assertNotIn(private, edge)


if __name__ == "__main__":
    unittest.main()
