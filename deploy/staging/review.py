"""Create or compare the exact metadata-only S3 review artifact, offline."""
import argparse
from io import BytesIO
import json
from pathlib import Path
import re
import sys
import tomllib
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import release


def packet(bundle, commit, digest, plan):
    info = release.verify(bundle, digest)
    tools = tomllib.loads((release.ROOT / "mise.toml").read_text())["tools"]
    release.require(info["commit"] == commit and info["arch"] == "amd64" and info["tools"] == tools,
                    "目标提交、工具或架构不一致")
    release.require(re.fullmatch("[a-f0-9]{64}", plan), "请提供二进制计划的 SHA256")
    data = dict(commit=commit, digest=digest, plan=plan, environment="staging", arch="amd64")
    output = BytesIO()
    with zipfile.ZipFile(output, "w") as archive:
        entry = zipfile.ZipInfo("review.json")
        entry.create_system = 3
        entry.external_attr = 0o600 << 16
        archive.writestr(entry, json.dumps(data, sort_keys=True).encode())
    return output.getvalue()


def run(action, bundle, artifact, commit, digest, plan):
    body = packet(bundle, commit, digest, plan)
    if action == "create":
        with artifact.open("xb") as destination:
            destination.write(body)
    else:
        release.require(release.regular(artifact) == body, "审批归档与候选制品或计划不一致")
    return release.digest(body)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("create", "compare"))
    parser.add_argument("bundle", type=Path)
    parser.add_argument("artifact", type=Path)
    for key in ("commit", "digest", "plan"):
        parser.add_argument("--" + key, required=True)
    print("ZIP_SHA256=" + run(**vars(parser.parse_args())))
