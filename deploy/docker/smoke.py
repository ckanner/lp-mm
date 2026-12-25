"""Exercise local Linux images with no network, host ports or service credentials."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import release

RUN = ["docker", "run", "--pull=never", "--network=none", "--read-only",
       "--cap-drop=ALL", "--security-opt=no-new-privileges"]

PROBE = r"""
import {get} from "node:https";
import {readFileSync} from "node:fs";
import assert from "node:assert/strict";
const [role, version] = process.argv.slice(1);
assert.equal(process.getuid(), 65532);
assert.equal(process.version, "v" + version);
const {entry, files} = JSON.parse(readFileSync("site.json"));
assert.equal(entry, role);
const servername = role + ".example.test";
const host = servername + ":8443";
const ca = readFileSync("/srv/lpmm/crt");
function request(path, authority = host) {
  return new Promise((resolve, reject) => {
    get({hostname:"127.0.0.1", port:8443, servername, ca, path, headers:{host:authority}}, res => {
      const parts = [];
      res.on("data", p => parts.push(p));
      res.on("end", () => resolve([res.statusCode, Buffer.concat(parts)]));
    }).on("error", reject);
  });
}
for (const name of Object.keys(files)) {
  const path = name === "index.html" ? "/app" : "/" + name;
  assert.deepEqual(await request(path), [200, readFileSync(name)]);
}
assert.equal((await request("/site.mjs"))[0], 404);
assert.equal((await request("/app", "other.example.test"))[0], 403);
const api = {platform: "/v1/test", ops: "/ops/v1/test", wallet: "/wallet/v1/session"};
assert.equal((await request(api[role]))[0], 502);
// The wallet forwards only contract routes, and no site another site's calls.
if (role === "wallet") assert.equal((await request("/wallet/v1/test"))[0], 404);
for (const other of Object.keys(api).filter(name => name !== role))
  assert.equal((await request(api[other]))[0], 404);
"""


def refuse_start(command, reason):
    result = subprocess.run(command, capture_output=True, text=True, timeout=20)
    if result.returncode != 1 or reason not in result.stderr:
        raise ValueError(f"{command[-1]} 缺少私有配置时应拒绝启动")


def site(image, role, version, run):
    # Without certificates there is nothing to serve, not even over HTTP.
    refuse_start([*run, "--rm", image], "at configuration (file:///app/site.mjs")
    with tempfile.TemporaryDirectory() as tmp:
        # Only the test subdirectory is visible to the non-root container.
        config = Path(tmp) / "tls"
        config.mkdir()
        domain = f"{role}.example.test"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
                        "-nodes", "-days", "1", "-subj", f"/CN={domain}", "-addext",
                        f"subjectAltName=DNS:{domain}", "-addext", "basicConstraints=critical,CA:TRUE",
                        "-keyout", config / "key", "-out", config / "crt"], check=True)
        config.chmod(0o755)
        for path in config.iterdir():
            path.chmod(0o444)
        origin = f"https://{domain}:8443"
        container = subprocess.check_output(
            [*run, "-d", "--mount", f"type=bind,src={config},dst=/srv/lpmm,readonly",
             "-e", "LPMM_SITE_CERT=/srv/lpmm/crt", "-e", "LPMM_SITE_CA=/srv/lpmm/crt",
             "-e", "LPMM_SITE_KEY=/srv/lpmm/key", "-e", f"LPMM_SITE_ORIGIN={origin}",
             "-e", "LPMM_SITE_API=https://127.0.0.1:9443", "-e", "LPMM_SITE_PORT=8443", image],
            text=True).strip()
        try:
            for _ in range(50):
                if not json.loads(subprocess.check_output(["docker", "inspect", container]))[0]["State"]["Running"]:
                    subprocess.run(["docker", "logs", container], check=True)
                    raise ValueError(f"{role} 启动失败")
                logs = subprocess.check_output(["docker", "logs", container], text=True, stderr=subprocess.STDOUT)
                if f"{role} {origin}/app" in logs:
                    break
                time.sleep(0.1)
            else:
                raise TimeoutError(f"{role} 启动超时")
            subprocess.run(["docker", "exec", container, "/usr/local/bin/node", "--input-type=module",
                            "-e", PROBE, role, version], timeout=20, check=True)
        finally:
            subprocess.run(["docker", "rm", "--force", container], stdout=subprocess.DEVNULL, check=True)


def check(tags, version, commit, arch, digest):
    run = [*RUN, "--platform", f"linux/{arch}"]
    for role, tag in tags.items():
        image = json.loads(subprocess.check_output(["docker", "image", "inspect", tag]))[0]
        labels = image["Config"]["Labels"]
        if (image["Os"] != "linux" or image["Architecture"] != arch or
                labels.get("org.lpmm.release.sha256") != digest or
                labels.get("org.opencontainers.image.revision") != commit):
            raise ValueError("镜像架构、版本或制品摘要不符")
        if image["Config"]["User"] != "65532:65532":
            raise ValueError("镜像用户不符")
        if role == "backend":
            # What was packed was checked before. This is what really runs.
            release.image(image["Id"])
            subprocess.run([*run, "--rm", image["Id"], "--help"], check=True, stderr=subprocess.PIPE, timeout=10)
            for action in ("worker", "platform", "ops", "wallet"):
                refuse_start([*run, "--rm", image["Id"], "--action", action], "常驻配置无效")
        else:
            site(image["Id"], role, version, run)
        print(f"{role} isolated smoke OK")
