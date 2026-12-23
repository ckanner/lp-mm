"""Assemble the two verified static distributions for the Seoul login gateway."""
import hashlib
import io
import json
from pathlib import Path
import sys
import tarfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]


def add(archive, name, content, mode=0o644):
    entry = tarfile.TarInfo(name)
    entry.size = len(content)
    entry.mode = mode
    archive.addfile(entry, io.BytesIO(content))


def package(binary, output):
    with tarfile.open(output, "x:gz") as archive:
        add(archive, "octo-login", binary.read_bytes(), 0o755)
        for item in ("install.sql", "octo-login.service", "socket.conf",
                     "../edge/Caddyfile", "../edge/octo-edge.service"):
            path = HERE / item
            add(archive, path.name, path.read_bytes())
        for app in ("platform", "ops"):
            source = ROOT / "web/artifacts/sites" / app
            manifest = json.loads((source / "site.json").read_bytes())
            if manifest["entry"] != app:
                raise ValueError("site mismatch")
            for name, digest in manifest["files"].items():
                if (Path(name).is_absolute() or ".." in Path(name).parts or
                        not (source / name).resolve().is_relative_to(source)):
                    raise ValueError("unexpected path")
                body = (source / name).read_bytes()
                if hashlib.sha256(body).hexdigest() != digest:
                    raise ValueError("asset changed")
                if name == "index.html":
                    if body.count(b"<head>") != 1:
                        raise ValueError("missing head")
                    body = body.replace(b"<head>", b'<head><meta name="lpmm-test-access" content="seoul">')
                    manifest["files"][name] = hashlib.sha256(body).hexdigest()
                add(archive, app + "/" + name, body)
            add(archive, app + "/site.json", json.dumps(manifest).encode())
            add(archive, app + "/site.mjs", (source / "site.mjs").read_bytes())
    print(hashlib.sha256(output.read_bytes()).hexdigest())


if __name__ == "__main__":
    package(Path(sys.argv[1]), Path(sys.argv[2]))
