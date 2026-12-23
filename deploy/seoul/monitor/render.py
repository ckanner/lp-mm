"""Render one isolated Nomad job from the repository monitoring stack."""
import json
from pathlib import Path
import re

import yaml

SOURCE = Path(__file__).resolve().parents[2] / "monitoring"
ROLES = {"collector": (10, 256), "prometheus": (11, 384),
         "alertmanager": (12, 128), "grafana": (13, 448)}


def build():
    services = yaml.safe_load((SOURCE / "compose.yml").read_text())["services"]
    groups = []
    for name, (host, memory) in ROLES.items():
        service = services[name]
        if not re.fullmatch(r"[a-z0-9./:-]+@sha256:[a-f0-9]{64}", service["image"]):
            raise ValueError("Expected an immutable image")
        env = dict(service.get("environment", {}), TMPDIR="/local")
        if name == "collector":
            env["LPMM_METRICS"] = "172.28.23.1:9464"
        if name == "grafana":
            env.update(GF_PATHS_DATA="/local", GF_PATHS_PLUGINS="/local/plugins",
                       GF_PATHS_PROVISIONING="/local/grafana", GF_PATHS_LOGS="/local",
                       GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH="/local/boards/lpmm.json")
        templates = []
        for volume in service["volumes"]:
            if not volume.startswith("./"):
                continue
            path = SOURCE / volume.split(":")[0]
            if path.is_dir():
                path = path / "local.yml"
            text = path.read_text().replace("collector:8889", "172.28.23.10:8889")
            text = text.replace("alertmanager:9093", "172.28.23.12:9093")
            text = text.replace("prometheus:9090", "172.28.23.11:9090")
            text = text.replace("path: /dashboards", "path: /local/boards")
            dest = path.parent.name + ".yml" if path.name == "local.yml" else path.name
            templates.append(dict(EmbeddedTmpl=text, DestPath="local/" + dest, Perms="0644",
                                  LeftDelim="<<[", RightDelim="]>>"))
        args = [re.sub(r"=/etc/(?:[^/]+/)?", "=/local/", arg)
                .replace("=/prometheus", "=/local").replace("=/alertmanager", "=/local")
                for arg in service.get("command", [])]
        config = dict(image=service["image"], network_mode="octoport-monitor",
                      ipv4_address=f"172.28.23.{host}", readonly_rootfs=True, args=args,
                      cap_drop=["ALL"], security_opt=["no-new-privileges"])
        if name == "grafana":
            # Nomad uses the agent umask for nested template directories.
            # Provision from flat templates as the image's unprivileged user.
            config["mount"] = [{"type": "tmpfs", "target": "/tmp"}]
            config.update(entrypoint=["/bin/sh", "-ec"], args=["""
cd /local
mkdir -p boards grafana/dashboards grafana/datasources grafana/plugins grafana/alerting
cp lpmm.json boards/
cp dashboards.yml grafana/dashboards/
cp datasources.yml grafana/datasources/
cd /usr/share/grafana
exec /run.sh
"""])
        task = dict(Name=name, Driver="docker", Config=config, Env=env, Templates=templates,
                    Resources=dict(CPU=100, MemoryMB=memory))
        groups.append(dict(Name=name, Count=1, Tasks=[task], EphemeralDisk=dict(SizeMB=512)))
    return dict(Job=dict(ID="octoport-monitor", Name="octoport-monitor", Type="service",
                         Datacenters=["seoul-test"], TaskGroups=groups))


if __name__ == "__main__":
    print(json.dumps(build(), ensure_ascii=False))
