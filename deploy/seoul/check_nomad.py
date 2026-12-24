"""Offline validation with disposable test certificates and synthetic image references."""

import json
import pathlib
import subprocess
import tempfile
import unittest

SOURCE = pathlib.Path(__file__).resolve().parent / "nomad"


class TestSeoul(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = pathlib.Path(temp.name)
        self.images = {k: "registry.example.test/" + k + "@sha256:" + "1" * 64
                       for k in ("platform", "ops", "backend")}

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
        for target, origin in [("ca", "nomad-agent-ca"), ("server", "global-server-nomad"),
                               ("server-key", "global-server-nomad-key")]:
            config = config.replace(f"/etc/nomad.d/tls/{target}.pem", str(self.root / f"{origin}.pem"))
        (self.root / "agent.hcl").write_text(config)
        output = self.nomad("config", "validate", "agent.hcl")
        self.assertNotIn("Error when parsing TLS", output)
        self.assertIn("Configuration is valid", output)

    def job(self, success=True, override=""):
        (self.root / "images.vars").write_text("images = " + json.dumps(self.images) +
                                               "\nops_backend = " + json.dumps(override))
        return self.nomad("job", "run", "-output", "-var-file=images.vars",
                          SOURCE / "lpmm.nomad.hcl", success=success)

    def test_reject_tags(self):
        self.images["backend"] = "registry.example.test/backend:latest"
        self.assertIn("by digest", self.job(success=False))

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

    def test_topology(self):
        job = json.loads(self.job())["Job"]
        groups = {g["Name"]: g for g in job["TaskGroups"]}
        self.assertEqual(set(groups), {"platform-api", "platform-site", "ops-api", "ops-site", "worker"})
        for name, group in groups.items():
            self.assertEqual(group["Count"], 1)
            self.assertEqual(group["Update"]["Canary"], 0)
            self.assertEqual(group["Volumes"]["runtime"]["Source"], name)
            self.assertTrue(group["Volumes"]["runtime"]["ReadOnly"])
            task, = group["Tasks"]
            self.assertEqual(task["User"], "65532:65532")
            cfg = task["Config"]
            self.assertTrue(cfg["readonly_rootfs"])
            self.assertFalse({"ports", "port_map", "privileged"} & cfg.keys())
            self.assertEqual(cfg["network_mode"], "octoport-" + name.split("-")[0])
        self.assertEqual(groups["worker"]["Tasks"][0]["Config"]["args"], ["--action", "worker"])
        for site in ("platform", "ops"):
            web = groups[site + "-site"]["Tasks"][0]
            api = groups[site + "-api"]["Tasks"][0]["Config"]
            self.assertEqual(api["args"][-1], web["Config"]["ipv4_address"])
            self.assertEqual(web["Env"]["LPMM_SITE_API"], "https://" + api["args"][3])
            self.assertEqual(web["Env"]["LPMM_SITE_ORIGIN"], api["args"][5])
            switches = groups[site + "-api"]["Tasks"][0]["Env"] or {}
            self.assertEqual(switches, dict.fromkeys(("LPMM_ENABLE_OTC_DESK", "LPMM_ENABLE_INSTITUTION_CREDIT"), "true")
                             if site == "platform" else {})


if __name__ == "__main__":
    unittest.main()
