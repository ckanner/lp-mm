"""Build lpmm as a release does, then as each mistake would, and let deploy/release.py judge the programs.

The source tree is never modified. An added file exists only in a build overlay.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
BACKEND = ROOT / "backend"
sys.path[:0] = [str(ROOT / "deploy"), str(ROOT / "scripts")]
import local_demo  # noqa: E402
import release  # noqa: E402

VENUE = release.MODULE + "/internal/adapters/simvenue"
# One use that ends up in the program, and one that the linker drops again.
USED = f'package bootstrap\n\nimport "{VENUE}"\n\nvar rehearsal any = simvenue.New\n\nfunc init() {{ println(rehearsal != nil) }}\n'
IDLE = f'package bootstrap\n\nimport _ "{VENUE}"\n'


def go(*args):
    env = {**os.environ, "GOWORK": "off", "GOFLAGS": ""}
    return subprocess.run(["go", *map(str, args)], cwd=BACKEND, env=env, check=True, stdout=subprocess.PIPE, text=True).stdout


def build(work, *flags, added=None):
    """The program and its dependency graph."""
    if added is not None:
        (work / "added.go").write_text(added)
        (work / "overlay.json").write_text(json.dumps(
            {"Replace": {str(BACKEND / "internal/bootstrap/added.go"): str(work / "added.go")}}))
        flags += ("-overlay", work / "overlay.json")
    go("build", "-mod=readonly", "-buildvcs=false", "-trimpath", *flags, "-o", work / "lpmm", "./cmd/lpmm")
    printed = [line.strip() for line in go("version", "-m", work / "lpmm").splitlines()]
    data = (work / "lpmm").read_bytes()
    path, lines = release.settings(data)
    release.require(["path\t" + path, *("build\t" + line for line in lines)]
                    == [line for line in printed if line.startswith(("path\t", "build\t"))], "构建信息与 go version -m 不符")
    return data, go("list", "-mod=readonly", "-deps", *flags, "./cmd/lpmm")


def page(work, *flags):
    """The program that draws the pages of documents."""
    go("build", "-mod=readonly", "-buildvcs=false", "-trimpath", *flags, "-o", work / release.PAGE, "./cmd/" + release.PAGE)
    return (work / release.PAGE).read_bytes()


def refused(check, value, reason):
    try:
        check(value)
    except ValueError as error:
        release.require(reason in str(error), f"拒绝的原因不符 {error}")
        print("blocked:", error)
        return
    raise ValueError("没有拒绝：" + reason)


def main():
    linked = ("-ldflags", local_demo.FIXTURE_FLAGS)
    with tempfile.TemporaryDirectory() as directory:
        work = Path(directory)
        data, packages = build(work)
        release.program(data)
        release.graph(packages)
        # Without the tag the linker finds nothing to set.
        release.program(build(work, *linked)[0])
        for flags in ((), linked):
            data, packages = build(work, "-tags", "simulation", *flags)
            refused(release.program, data, "构建标签")
            refused(release.graph, packages, "adapters/simvenue")
            # Each reason holds on its own, should another one ever be renamed.
            data = data.replace(b"build\t-tags=simulation\n", b"")
            refused(release.program, data, "adapters/simvenue")
            data = data.replace(b"/simvenue", b"/somewhat")
            if flags:
                refused(release.program, data, "合成盘口")
            else:
                release.program(data)
        data, packages = build(work, added=USED)
        refused(release.program, data, "adapters/simvenue")
        refused(release.graph, packages, "adapters/simvenue")
        refused(release.graph, build(work, added=IDLE)[1], "adapters/simvenue")
        data = page(work)
        release.page_program(data)
        refused(release.program, data, "发布方式")
        refused(release.page_program, build(work)[0], "发布方式")
        refused(release.page_program, page(work, "-tags", "simulation"), "构建标签")
        # One byte of the PDFium that it contains.
        at = max(data.rfind(b"FPDF_LoadMemDocument"), 0)
        refused(release.page_program, data[:at] + b"X" + data[at + 1:], "PDFium")
        terms = release.licenses(BACKEND, {**os.environ, "GOWORK": "off", "GOFLAGS": ""}).decode()
        for name in ("Go: LICENSE", "github.com/klippa-app/go-pdfium", "github.com/tetratelabs/wazero v1.12.0: NOTICE", "PDFium: pdfium", "PDFium: icu"):
            release.require(f"==== {name}" in terms, "许可文本缺少 " + name)
    print("release program verified")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
