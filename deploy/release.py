"""Build offline from one Git commit. Verify copies without Git or build tools."""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
SITES = ("platform", "ops", "wallet")
ARCHES = ("amd64", "arm64")
WALLET_ROUTE = re.compile(r"(?:GET|POST|PUT|DELETE) /wallet/v1(?:/:?[\w-]+)+", re.ASCII)
# The build refuses foreign modules. Scan the text of each product as well, and
# prove with the other real products that the scan can tell them apart.
SCAN = """
import assert from "node:assert/strict";
import { features, marks, verifyProduct } from "./scripts/product.mjs";
const sites = Object.keys(features);
assert.deepEqual(process.argv.slice(1).sort(), sites.toSorted());
for (const site of sites) {
  const found = marks(".", site);
  verifyProduct(`apps/${site}/dist`, site, found);
  for (const other of sites.filter((name) => name !== site))
    assert.throws(() => verifyProduct(`apps/${other}/dist`, site, found), /混入|其他站点的接口/);
}
"""
# A test installation links its fixed book, balances, recipient and payment
# proofs into the binary. These strings come with them (scripts/local_demo.py)
# and appear nowhere in the source.
SYNTHETIC = (b'"SyntheticBids"', b"lpmm-fixture", "合成盘口".encode(),
             b"bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3")
# Neither the simulated venue nor any other stand-in of the tests is part of a release.
MODULE = "github.com/ckanner/lp-mm/backend"
STAND_INS = ("adapters/simvenue", "adapters/localdocstore", "adapters/simcobo", "adapters/simkyc", "adapters/simmail",
             "adapters/simva", "app/inbox/inboxmem", "app/inbox/inboxtest", "netguard", "ports/porttest", "ports/simkit")
STAND_IN = re.compile(re.escape(MODULE) + "/internal/(?:" + "|".join(STAND_INS) + r")(?![\w-])")
# Only lpmm-page opens the files of customers. The services never link that code.
DOCUMENTS = re.compile(r"github\.com/(?:klippa-app|tetratelabs)/|" + re.escape(MODULE) + "/internal/adapters/pageimage/render")
# What "go version -m" prints. The linker writes it into every program.
BUILD_INFO = re.compile(rb"path\t([^\n]*)\n(?:mod\t[^\n]*\n)?(?:(?:dep|=>)\t[^\n]*\n)*((?:build\t[^\n]*\n)+)")
PLAIN = {"-buildmode=exe", "-compiler=gc", "-trimpath=true"}
PRIVATE_KEY = re.compile(rb"-----BEGIN (?:RSA |EC |OPENSSH |ENCRYPTED )?PRIVATE KEY-----", re.I)


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def regular(path):
    require(not path.is_symlink() and path.is_file(), "制品必须是普通文件")
    return path.read_bytes()


def site_files(directory, name):
    """Take only the selected live site's assets, never the parent directory."""
    require(not directory.is_symlink() and not (directory / "assets").is_symlink(), "站点目录不能是链接")
    manifest = json.loads(regular(directory / "site.json"))
    files = manifest["files"]
    require(manifest["entry"] == name and name in SITES and "index.html" in files
            and any(key.endswith(".js") for key in files), "站点不匹配或入口不完整")
    result = {"site.mjs": regular(directory / "site.mjs")}
    for key, expected in files.items():
        require(key == "index.html" or re.fullmatch(r"assets/[\w-]+\.(css|js)", key, re.ASCII),
                "非法站点资源路径")
        result[key] = regular(directory / key)
        require(digest(result[key]) == expected, "站点资源不符合构建清单")
    meta = {"entry": name, "files": files}
    # The wallet site forwards only the contract routes listed here, each with
    # its own body limit. Without them it refuses to start.
    limits = manifest.get("limits")
    require((limits is not None) == (name == "wallet"), "只有钱包站点携带路由上限")
    if limits is not None:
        require(limits and all(WALLET_ROUTE.fullmatch(route) and type(size) is int and size > 0
                               for route, size in limits.items()), "钱包路由上限无效")
        meta["limits"] = limits
    result["site.json"] = json.dumps(meta, sort_keys=True).encode()
    return result


def pack(path, files, denied):
    # TarInfo defaults to epoch, uid/gid zero and no user/group names.
    with tarfile.open(path, "x", format=tarfile.USTAR_FORMAT) as archive:
        for name, data in sorted(files.items()):
            require(data and not PRIVATE_KEY.search(data) and not any(marker in data for marker in denied),
                    "制品为空或含本机路径或私钥")
            require(not any(marker in data for marker in SYNTHETIC), "制品包含合成盘口或合成材料")
            info = tarfile.TarInfo(name)
            info.mode = 0o755 if name == "lpmm" else 0o644
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))


def settings(data):
    """The path and the build settings of a Go program."""
    found = set(BUILD_INFO.findall(data))
    require(len(found) == 1, "程序没有唯一的 Go 构建信息")
    path, lines = found.pop()
    return path.decode(), [line.removeprefix("build\t") for line in lines.decode().splitlines()]


def program(data):
    """Three independent reasons to refuse a test program: how it was built, what it contains, what was linked in."""
    path, lines = settings(data)
    require(path == MODULE + "/cmd/lpmm" and PLAIN <= {*lines}, "程序不是按发布方式构建的 lpmm")
    extra = [line.split("=")[0] for line in lines if line.startswith("-") and line not in PLAIN]
    require(not extra, "程序带有构建标签或其他非发布参数 " + " ".join(extra))
    text = data.decode("latin-1")
    # Function names survive stripping. Without them the search below would prove nothing.
    require(MODULE + "/internal/bootstrap.Run" in text, "程序缺少函数名，无法核对所含的包")
    found = sorted({match.group().removeprefix(MODULE + "/internal/") for match in STAND_IN.finditer(text)})
    require(not found, "程序含有只供测试的包 " + " ".join(found))
    require(not any(marker in data for marker in SYNTHETIC), "程序包含合成盘口或合成材料")


def image(name):
    """The same checks for the program inside a finished image, which nothing before its build can vouch for.

    The container is created to read the file and is never started. The first
    argument of the image has to be this file, so nothing else runs instead.
    """
    def docker(*args, limit=15):
        done = subprocess.run(["docker", *args], capture_output=True, timeout=limit)
        require(done.returncode == 0, f"docker {args[0]} 失败 " + done.stderr.decode(errors="replace").strip()[-300:])
        return done.stdout

    entry = json.loads(docker("image", "inspect", "--format", "{{json .Config.Entrypoint}}", name))
    require(entry and entry[0] == "/lpmm", "镜像的入口不是 /lpmm")
    container = docker("create", "--pull=never", "--network=none", name).decode().strip()
    try:
        with tarfile.open(fileobj=io.BytesIO(docker("cp", container + ":/lpmm", "-", limit=30))) as archive:
            items = archive.getmembers()
            require([(item.name, item.type) for item in items] == [("lpmm", tarfile.REGTYPE)], "镜像的 /lpmm 不是普通文件")
            data = archive.extractfile(items[0]).read()
    finally:
        docker("rm", "--force", container)
    program(data)
    return digest(data)


def graph(packages):
    """The packages of "go list -deps" for the released program, also those the linker drops."""
    names = packages.split()
    require(MODULE + "/internal/bootstrap" in names, "依赖图不是 lpmm 的")
    found = [name for name in names if STAND_IN.match(name)]
    require(not found, "发布程序依赖只供测试的包 " + " ".join(found))
    found = [name for name in names if DOCUMENTS.match(name)]
    require(not found, "发布程序含有解析客户文件的代码 " + " ".join(found))


def checksums(directory):
    paths = sorted(p for p in directory.iterdir() if p.name != "SHA256SUMS")
    return "".join(f"{digest(regular(p))}  {p.name}\n" for p in paths).encode()


def verify(directory, expected):
    # Compare against an independently retained digest before parsing metadata.
    sums = regular(directory / "SHA256SUMS")
    require(digest(sums) == expected, "清单与指定摘要不符")
    meta = json.loads(regular(directory / "release.json"))
    arch = meta["arch"]
    require(arch in ARCHES and re.fullmatch("[0-9a-f]{40}", meta["commit"]), "版本或架构不符")
    names = {"SHA256SUMS", "release.json", f"lpmm-linux-{arch}.tar", *(f"{site}.tar" for site in SITES)}
    require({p.name for p in directory.iterdir()} == names and sums == checksums(directory),
            "制品列表或内容已变化")
    return meta


def dependencies(web, installed):
    # pnpm 12 puts the package-manager lock first, the workspace lock last.
    installed = installed.resolve(strict=True)
    require(not (installed / "node_modules").is_symlink() and
            not (installed / "node_modules/.pnpm").is_symlink(), "依赖链接不能替换依赖根目录")
    lock = regular(web / "pnpm-lock.yaml").rsplit(b"\n---\n", 1)[-1]
    require(lock == regular(installed / "node_modules/.pnpm/lock.yaml"),
            "工作区依赖与锁文件不一致，请先执行冻结安装")
    for package in [web, *web.glob("apps/*"), *web.glob("packages/*")]:
        src = installed / package.relative_to(web) / "node_modules"
        require(src.resolve() == src, "依赖链接不能替换工作区目录")
        if src.is_dir():
            shutil.copytree(src, package / "node_modules", symlinks=True,
                            ignore=shutil.ignore_patterns(".vite", ".vite-temp", ".vitest-cache"))

    # Only after all workspace dependencies exist can we resolve pnpm's links.
    root = web.resolve(strict=True)
    for directory, dirs, files in os.walk(root):
        for name in dirs + files:
            path = Path(directory) / name
            if path.is_symlink():
                try:
                    require(not path.readlink().is_absolute() and path.resolve(strict=True).is_relative_to(root),
                            "依赖链接必须相对且留在源码快照内")
                except (OSError, RuntimeError) as error:
                    raise ValueError("依赖链接失效或循环") from error


def snapshot(work):
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    tar = work / "source.tar"
    subprocess.run(["git", "archive", "--output", tar, commit, "backend", "web", "mise.toml"],
                   cwd=ROOT, check=True)
    with tarfile.open(tar) as source:
        for item in source:
            require((item.isfile() or item.isdir()) and not Path(item.name).name.startswith(".env"),
                    "源码快照包含链接、特殊文件或环境文件")
            source.extract(item, work, filter="data")
    return commit


def compile_packages(work, out, arch):
    import tomllib  # Not in the Python of a node, which only checks images.
    commit = snapshot(work)
    tools = tomllib.loads((work / "mise.toml").read_text())["tools"]
    web, backend = work / "web", work / "backend"
    env = {k: os.environ[k] for k in ("PATH", "HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "GOMAXPROCS")
           if k in os.environ}
    env.update(GOENV="off", GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off", GOVCS="*:off",
               GOTELEMETRY="off", CGO_ENABLED="0", GOOS="linux", GOARCH=arch)

    def output(*cmd):
        return subprocess.check_output(cmd, cwd=work, env=env, text=True).strip()

    cache, modules = output("go", "env", "GOCACHE", "GOMODCACHE").splitlines()
    home = work / "home"
    home.mkdir()
    env.update(GOCACHE=cache, GOMODCACHE=modules, HOME=str(home), CI="1")
    require(output("go", "env", "GOVERSION") == "go" + tools["go"] and
            output("node", "--version") == "v" + tools["node"] and
            output("sh", "-ec", "pnpm --version") == tools["pnpm"], "构建工具版本与 mise.toml 不一致")
    dependencies(web, ROOT / "web")
    subprocess.run(["node", "scripts/build.mjs"], cwd=web, env=env, check=True)
    subprocess.run(["node", "--input-type=module", "-e", SCAN, *SITES], cwd=web, env=env, check=True)
    subprocess.run(["go", "mod", "verify"], cwd=backend, env=env, check=True)
    graph(subprocess.check_output(["go", "list", "-mod=readonly", "-deps", "./cmd/lpmm"], cwd=backend, env=env, text=True))
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath",
                    "-o", work / "lpmm", "./cmd/lpmm"], cwd=backend, env=env, check=True)
    program(regular(work / "lpmm"))
    denied = [os.fsencode(path) for path in (work, ROOT, Path.home(), cache, modules)]
    pack(out / f"lpmm-linux-{arch}.tar", {"lpmm": regular(work / "lpmm")}, denied)
    for site in SITES:
        files = site_files(web / "artifacts/sites" / site, site)
        pack(out / f"{site}.tar", files, denied)
    metadata = {"commit": commit, "arch": arch, "tools": tools}
    (out / "release.json").write_text(json.dumps(metadata, sort_keys=True) + "\n")


def build(destination, arch):
    require(not destination.exists() and not destination.is_symlink(), "请指定尚不存在的输出目录")
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=destination.parent) as directory:
        work = Path(directory).resolve()
        out = work / "out"
        out.mkdir()
        compile_packages(work, out, arch)
        sums = checksums(out)
        (out / "SHA256SUMS").write_bytes(sums)
        expected = digest(sums)
        meta = verify(out, expected)
        out.rename(destination)
        return meta, expected


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    create = commands.add_parser("build")
    create.add_argument("directory", type=Path)
    create.add_argument("--arch", choices=ARCHES, required=True)
    check = commands.add_parser("verify")
    check.add_argument("directory", type=Path)
    check.add_argument("--digest", required=True)
    single = commands.add_parser("program", help="核对单个 lpmm 程序是否可以发布")
    single.add_argument("file", type=Path)
    final = commands.add_parser("image", help="核对镜像里的 /lpmm 是否可以发布，只创建容器，不启动")
    final.add_argument("name")
    args = parser.parse_args()
    if args.action == "image":
        try:
            print(f"镜像内发布程序核对通过 sha256={image(args.name)}")
        except (ValueError, OSError, subprocess.TimeoutExpired) as error:
            raise SystemExit(f"镜像内程序核对失败 {error}") from None
        return
    if args.action == "program":
        program(regular(args.file))
        print("发布程序核对通过")
        return
    if args.action == "build":
        meta, checksum = build(args.directory, args.arch)
    else:
        checksum = args.digest
        meta = verify(args.directory, checksum)
    print(f"{meta['commit']} linux/{meta['arch']} SHA256SUMS={checksum}")


if __name__ == "__main__":
    main()
