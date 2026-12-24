"""Offline validation with disposable test certificates and synthetic image references."""

import ipaddress
import json
import pathlib
import re
import subprocess
import tempfile
import unittest
import unittest.mock

SEOUL = pathlib.Path(__file__).resolve().parent
SOURCE = SEOUL / "nomad"
INSTITUTION = {"platform-api", "platform-site", "ops-api", "ops-site", "worker"}
WALLET = {"wallet-api", "wallet-site"}
SWITCHES = dict.fromkeys(("LPMM_ENABLE_OTC_DESK", "LPMM_ENABLE_INSTITUTION_CREDIT"), "true")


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

    def job(self, success=True, override="", wallet=None):
        text = "images = " + json.dumps(self.images) + "\nops_backend = " + json.dumps(override)
        if wallet is not None:
            text += "\nwallet_enabled = " + json.dumps(wallet)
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
            self.assertEqual(group["Update"]["Canary"], 0)
            self.assertEqual(group["Volumes"]["runtime"]["Source"], name)
            self.assertTrue(group["Volumes"]["runtime"]["ReadOnly"])
            self.assertFalse(group["Networks"] or group["Services"])
            task, = group["Tasks"]
            self.assertEqual(task["User"], "65532:65532")
            cfg = task["Config"]
            self.assertTrue(cfg["readonly_rootfs"])
            # One internal network each, nothing published on the host.
            self.assertFalse({"ports", "port_map", "privileged", "networks", "extra_hosts", "links"} & cfg.keys())
            self.assertEqual(cfg["network_mode"], "octoport-" + name.split("-")[0])
            addresses.setdefault(cfg["network_mode"], []).append(ipaddress.ip_address(cfg["ipv4_address"]))
            self.assertEqual(task["Env"] or {} if name.endswith(("api", "worker")) else {},
                             SWITCHES if name == "platform-api" else {})
        # No subnet serves two networks, so no group reaches another one's.
        subnets = {net: {ipaddress.ip_network(f"{ip}/24", strict=False) for ip in ips} for net, ips in addresses.items()}
        self.assertTrue(all(len(found) == 1 for found in subnets.values()))
        self.assertEqual(len(set.union(*subnets.values())), len(sites) + 1)
        self.assertEqual(len({ip for ips in addresses.values() for ip in ips}), len(groups))
        self.assertEqual(groups["worker"]["Tasks"][0]["Config"]["args"], ["--action", "worker"])
        for site in sites:
            web = groups[site + "-site"]["Tasks"][0]
            api = groups[site + "-api"]["Tasks"][0]["Config"]
            self.assertEqual(api["args"][:3:2], ["--action", "--" + site])
            self.assertEqual(api["args"][1], site)
            self.assertEqual(api["args"][3].split(":")[0], api["ipv4_address"])
            self.assertEqual(api["args"][-1], web["Config"]["ipv4_address"])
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
