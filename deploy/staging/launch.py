"""Entrypoint for the six isolated staging AMIs. Never runs migration or seed."""
import base64
from ipaddress import IPv4Address
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time
import uuid

APP = Path("/opt/lpmm")
RUN = Path("/run/lpmm")
DATA = Path("/srv/lpmm")
PORT = {"platform": 8080, "ops": 8081}
TLS = {"ca", "crt", "key"}
# Off by default in the binary. This environment hosts the institution desk.
SWITCHES = {"LPMM_ENABLE_OTC_DESK": "true", "LPMM_ENABLE_INSTITUTION_CREDIT": "true"}
CLIENT = {"ca", "client.crt", "client.key", "keys.json"}


def require(condition):
    if not condition:
        raise ValueError("staging configuration rejected")


def private(value):
    ip = IPv4Address(value)
    require(ip.is_private and not ip.is_loopback and not ip.is_link_local and not ip.is_unspecified)
    return str(ip)


def prepare(manifest, secret, digest):
    role = manifest["role"]
    site = manifest["site"]
    address = private(manifest["address"])
    db = private(manifest["database"])
    require(manifest["release"] == digest)
    if role == "database":
        require(site is None and db == address and digest is None)
        clients = [private(value) for value in manifest["db_clients"]]
        require(len(set(clients + [db])) == 4 and len(clients) == 3)
        files = decode(secret, TLS)
        files["hba"] = "".join(f"hostssl postgres lpmm_app {ip}/32 cert\n" for ip in clients).encode()
        args = ["/opt/pgsql/bin/postgres", "-D", str(DATA / "data")]
        for setting in (f"listen_addresses={db}", "port=59871", "ssl=on", "ssl_min_protocol_version=TLSv1.3",
                        "unix_socket_directories=", f"hba_file={RUN}/hba", f"ssl_cert_file={RUN}/crt",
                        f"ssl_key_file={RUN}/key", f"ssl_ca_file={RUN}/ca", f"lpmm.runtime={DATA}",
                        "log_error_verbosity=terse"):
            args.extend(["-c", setting])
        return files, args, {}

    require(re.fullmatch("[a-f0-9]{64}", digest) and db != address)
    env = {}
    if role != "worker":
        name, kind = role.split("-")
        require(name in PORT and kind in ("api", "web"))
        origin = f"https://{site['host']}:8443"
        api, port = site["api"].split(":")
        web = private(site["web"])
        require(port == str(PORT[name]) and len({private(api), web, db}) == 3)
        if kind == "web":
            require(address == web)
            return decode(secret, TLS), ["/usr/bin/node", str(APP / "site.mjs"), name], {
                "LPMM_SITE_LISTEN": web, "LPMM_SITE_PORT": "8443", "LPMM_SITE_ORIGIN": origin,
                "LPMM_SITE_API": f"https://{api}:{port}", "LPMM_SITE_CERT": str(RUN / "crt"),
                "LPMM_SITE_KEY": str(RUN / "key"), "LPMM_SITE_CA": str(RUN / "ca")}
        require(address == api)
        files = decode(secret, CLIENT | TLS)
        flags = [name, f"--{name}", site["api"], f"--{name}-proxy", web, f"--{name}-origin", origin]
        if name == "platform":
            env = dict(SWITCHES)
    else:
        require(site is None)
        files = decode(secret, CLIENT)
        # The three public venues. The process has no default source.
        flags = ["worker", "--market", "multi"]
    files["db"] = (f"postgresql://lpmm_app@{db}:59871/postgres?sslmode=verify-full&sslrootcert={RUN}/ca"
                   f"&sslcert={RUN}/client.crt&sslkey={RUN}/client.key").encode()
    return files, [str(APP / "lpmm"), "--runtime", str(RUN), "--database-file", str(RUN / "db"), "--action", *flags], env


def decode(secret, allowed):
    require(set(secret) == allowed)
    content = {name: base64.b64decode(value, validate=True) for name, value in secret.items()}
    require(all(content.values()))
    return content


def start():
    manifest = json.loads((Path(os.environ["CREDENTIALS_DIRECTORY"]) / "manifest").read_bytes())
    if manifest["role"] == "database":
        require(DATA.is_mount() and (DATA / "data/PG_VERSION").read_text().strip() == "19")
        digest = None
    else:
        digest = (APP / "release.sha256").read_text().strip()

    def aws(*args):
        return subprocess.check_output(["/usr/local/bin/aws", "--no-cli-pager", "--region", manifest["region"],
                                        "--output", "json", *args], timeout=20, stderr=subprocess.DEVNULL,
                                       env={"PATH": "/usr/local/bin:/usr/bin", "AWS_CONFIG_FILE": "/dev/null",
                                            "AWS_SHARED_CREDENTIALS_FILE": "/dev/null", "AWS_DEFAULT_OUTPUT": "json"})

    response = aws("secretsmanager", "get-secret-value", "--secret-id", manifest["secret"])
    files, args, env = prepare(manifest, json.loads(json.loads(response)["SecretString"]), digest)
    for name, data in files.items():
        with (RUN / name).open("xb") as destination:
            destination.write(data)
    stream = ["--log-group-name", manifest["log_group"], "--log-stream-name", uuid.uuid4().hex]
    aws("logs", "create-log-stream", *stream)
    event = {"timestamp": int(time.time() * 1000), "message": "staging configuration prepared"}
    aws("logs", "put-log-events", *stream, "--log-events", json.dumps([event]))
    os.execve(args[0], args, env)


if __name__ == "__main__":
    os.umask(0o077)
    try:
        start()
    except Exception:
        sys.exit("staging startup failed")
