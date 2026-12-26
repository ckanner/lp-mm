"""Verify a release before building four local runtime images. Never push."""
import argparse
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import tomllib

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
import release


def unpack(archive, context, role, arch):
    """Re-create allowlisted ordinary files only. Ignore all tar ownership metadata."""
    context.mkdir()
    backend = role == "backend"
    seen = set()
    with tarfile.open(archive, "r:") as source:
        for item in source:
            name = item.name
            allowed = name == "lpmm" or name.startswith("page/") and release.PAGE_NAME.fullmatch(name[5:]) if backend else (
                name in {"index.html", "site.mjs", "site.json"} or
                re.fullmatch(r"assets/[\w-]+\.(css|js)", name, re.ASCII))
            runs = name in {"lpmm", f"page/{release.PAGE}"}
            release.require(allowed and name not in seen and item.type == tarfile.REGTYPE
                            and item.mode == (0o755 if runs else 0o644),
                            "制品路径、类型或权限不符合发布约定")
            seen.add(name)
            data = source.extractfile(item).read()
            release.require(data and not release.PRIVATE_KEY.search(data), "制品为空或含私钥")
            if runs:
                machine = {"amd64": 62, "arm64": 183}[arch]
                release.require(data.startswith(b"\x7fELF\x02\x01")
                                and int.from_bytes(data[18:20], "little") == machine,
                                "Go 程序与目标 Linux 架构不匹配")
            if name == "lpmm":
                release.program(data)
            path = context / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as target:
                target.write(data)
            path.chmod(0o755 if runs else 0o644)
    if backend:
        release.require("lpmm" in seen, "缺少 Go 程序")
        page = context / "page"
        page.mkdir(exist_ok=True)  # Empty where nothing can show documents.
        release.page_files({name[5:]: release.regular(context / name) for name in seen - {"lpmm"}}, arch)
    else:
        release.require(seen == set(release.site_files(context, role)), "包含未列入清单的资源")
        (context / "assets").chmod(0o755)


def build(directory, digest, commit, arch, prefix):
    release.require(re.fullmatch(r"[a-z][a-z0-9-]{0,62}", prefix), "请使用本地镜像名前缀")
    release.require(arch in release.ARCHES and not directory.is_symlink(), "制品目录或目标架构无效")
    packages = {"backend": f"lpmm-linux-{arch}.tar", **{site: f"{site}.tar" for site in release.SITES}}
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        bundle = root / "release"
        bundle.mkdir()
        # Verify and consume the very same private copy, even if the source changes.
        names = {"SHA256SUMS", "release.json", *packages.values()}
        release.require({p.name for p in directory.iterdir()} == names, "制品列表与目标架构不匹配")
        for name in names:
            (bundle / name).write_bytes(release.regular(directory / name))
        meta = release.verify(bundle, digest)
        release.require(meta["commit"] == commit and meta["arch"] == arch, "目标提交或架构不匹配")
        tools = tomllib.loads((release.ROOT / "mise.toml").read_text())["tools"]
        release.require(meta["tools"] == tools, "发布工具版本与仓库不符")
        site = HERE / "site.Dockerfile"
        release.require(site.read_text().startswith(f'FROM node:{tools["node"]}-'), "Node 镜像与工具版本不符")
        for role, archive in packages.items():
            unpack(bundle / archive, root / role, role, arch)
        images = {}
        for role in packages:
            tag = f"{prefix}-{role}:{commit}-{arch}"
            recipe = ["-f", HERE / "backend.Dockerfile"] if role == "backend" else ["-f", site, "--target", role]
            subprocess.run(["docker", "buildx", "build", "--network=none", "--load",
                            "--platform", f"linux/{arch}", "--provenance=false",
                            "--label", f"org.opencontainers.image.revision={commit}",
                            "--label", f"org.lpmm.release.sha256={digest}",
                            "--tag", tag, *recipe, root / role], check=True)
            images[role] = tag
        return images


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--digest", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--arch", required=True, choices=release.ARCHES)
    parser.add_argument("--prefix", required=True)
    parser.add_argument("--smoke", action="store_true", help="隔离验证本机架构镜像")
    args = vars(parser.parse_args())
    exercise = args.pop("smoke")
    tags = build(**args)
    if exercise:
        import smoke
        version = tomllib.loads((release.ROOT / "mise.toml").read_text())["tools"]["node"]
        smoke.check(tags, version, args["commit"], args["arch"], args["digest"])
    for role, tag in tags.items():
        print(role, tag)


if __name__ == "__main__":
    main()
