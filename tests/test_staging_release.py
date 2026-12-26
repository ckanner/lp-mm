"""T43 package boundaries. The plan job needs no compiler, cloud or runtime keys."""
import ast
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "deploy"), str(ROOT / "scripts")]
import go_quality as quality  # noqa: E402
import local_demo as demo  # noqa: E402
import release  # noqa: E402

BUILD = "build\t-buildmode=exe\nbuild\t-compiler=gc\nbuild\t-trimpath=true\n"


def lpmm(text="", *, path=release.MODULE + "/cmd/lpmm", build=BUILD, name=release.MODULE + "/internal/bootstrap.Run"):
    """What the check of a program reads in a real one. scripts/probe_release.py builds those."""
    info = f"path\t{path}\nmod\t{release.MODULE}\t(devel)\t\ndep\texample.test/a\tv1.0.0\th1:x=\n{build}build\tGOOS=linux\n"
    return f"ELF {name}\0{info}\n{text}".encode()


PDFIUM = b"\0asm\1\0\0\0drawing"
CODE = "code/wazero-v1.12.0-amd64-linux/" + "a" * 64


def drawer(text=PDFIUM.decode(), **changes):
    """What the check of the other program reads in a real one, with a short stand-in for PDFium."""
    return lpmm(**{"path": release.MODULE + "/cmd/lpmm-page", "name": release.MODULE + "/internal/adapters/pageimage/render.Main", **changes}) + text.encode()


def shown(**changes):
    files = {"lpmm-page": drawer(), CODE: b"compiled", "LICENSES.txt": b"terms", **changes}
    return {**files, "SHA256SUMS": release.page_sums(files)}


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.site = self.base / "platform"
        (self.site / "assets").mkdir(parents=True)
        self.assets = {"index.html": b"live", "assets/app-a.js": b"app"}
        for key, data in self.assets.items():
            (self.site / key).write_bytes(data)
        (self.site / "site.mjs").write_bytes(b"launch")
        self.write_site()
        for name, value in (("MODULE_SIZE", len(PDFIUM)), ("MODULE_DIGEST", release.digest(PDFIUM))):
            change = patch.object(release, name, value)
            change.start()
            self.addCleanup(change.stop)

    def write_site(self):
        files = {key: release.digest(data) for key, data in self.assets.items()}
        (self.site / "site.json").write_text(json.dumps({"entry": "platform", "files": files}))

    def test_site_boundary(self):
        (self.site / "users.json").write_bytes(b"local")
        (self.site / "assets/test.map").write_bytes(b"sample")
        files = release.site_files(self.site, "platform")
        self.assertEqual(set(files), {"site.json", "site.mjs", *self.assets})
        with self.assertRaises(ValueError):
            release.site_files(self.site, "ops")
        for key in ("../outside", "assets/key.pem", "assets/other/app.js", "/etc/test"):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, "资源路径"):
                self.assets[key] = b"other"
                self.write_site()
                release.site_files(self.site, "platform")
            del self.assets[key]

    def test_wallet_keeps_its_route_limits(self):
        def manifest(entry, **extra):
            files = {key: release.digest(data) for key, data in self.assets.items()}
            (self.site / "site.json").write_text(json.dumps({"entry": entry, "files": files, **extra}))
            return json.loads(release.site_files(self.site, entry)["site.json"])

        limits = {"PUT /wallet/v1/recovery/attachments/:attachmentId": 5 << 20, "GET /wallet/v1/session": 65536}
        self.assertEqual(manifest("wallet", limits=limits)["limits"], limits)
        for entry, extra in (("wallet", {}), ("wallet", {"limits": None}), ("platform", {"limits": limits})):
            with self.subTest(entry=entry, extra=extra), self.assertRaisesRegex(ValueError, "只有钱包站点"):
                manifest(entry, **extra)
        for bad in ({}, {"POST /v1/orders": 1}, {"PATCH /wallet/v1/session": 1}, {"GET /wallet/v1/../v1": 1},
                    {"GET /wallet/v1/session": 0}, {"GET /wallet/v1/session": True}, {"GET /wallet/v1/session": "1"}):
            with self.subTest(limits=bad), self.assertRaisesRegex(ValueError, "上限无效"):
                manifest("wallet", limits=bad)

    def test_tampered_and_linked_asset(self):
        target = self.site / "index.html"
        target.write_bytes(b"changed")
        with self.assertRaisesRegex(ValueError, "构建清单"):
            release.site_files(self.site, "platform")
        original = self.base / "original"
        original.write_bytes(b"live")
        target.unlink()
        target.symlink_to(original)
        with self.assertRaisesRegex(ValueError, "普通文件"):
            release.site_files(self.site, "platform")

    def test_reproducible_tar_and_private_path_guard(self):
        first, second = self.base / "one", self.base / "two"
        contents = {"lpmm": b"ELF", "assets/x.css": b"css"}
        release.pack(first, contents, [])
        release.pack(second, dict(reversed(contents.items())), [])
        self.assertEqual(first.read_bytes(), second.read_bytes())
        with tarfile.open(first) as tar:
            self.assertEqual([(m.name, m.mode, m.uid, m.gid, m.mtime) for m in tar],
                             [("assets/x.css", 0o644, 0, 0, 0), ("lpmm", 0o755, 0, 0, 0)])
        with self.assertRaisesRegex(ValueError, "本机路径"):
            release.pack(self.base / "bad", {"lpmm": b"/home/build/source"}, [b"/home/build"])

    def test_private_key_headers(self):
        for n, kind in enumerate((b"", b"RSA ", b"EC ", b"OPENSSH ", b"ENCRYPTED ", b"ec ")):
            with self.subTest(kind=kind), self.assertRaisesRegex(ValueError, "私钥"):
                marker = b"-----BEGIN " + kind + b"PRIVATE KEY-----"
                release.pack(self.base / f"bad-{n}", {"lpmm": b"ELF" + marker}, [])

    def test_fixed_book_is_never_released(self):
        # Exactly what the harness links in, and each marker on its own.
        flags = demo.FIXTURE_FLAGS.encode()
        self.assertEqual(release.SYNTHETIC, (demo.FIXTURE_KEY, demo.FIXTURE_ORIGIN.encode(),
                                             demo.FIXTURE_VENUE.encode(), demo.FIXTURE_WALLET.encode()))
        for marker in release.SYNTHETIC:
            self.assertIn(marker, flags)
        for n, data in enumerate((flags, *release.SYNTHETIC)):
            with self.subTest(data=data), self.assertRaisesRegex(ValueError, "合成盘口"):
                release.pack(self.base / f"synthetic-{n}", {"lpmm": b"ELF" + data}, [])
        # The field name alone is program code.
        release.pack(self.base / "clean", {"lpmm": b"ELF SyntheticBids"}, [])
        tracked = subprocess.run(["git", "grep", "-lF", "-e", demo.FIXTURE_ORIGIN, "--", "backend", "web"],
                                 cwd=ROOT, capture_output=True, text=True).stdout.split()
        self.assertEqual([path for path in tracked if "/test/" not in path], [])

    def test_only_a_plain_build_is_released(self):
        release.program(lpmm())
        # The linker writes the same information twice.
        release.program(lpmm() + lpmm())
        other = release.MODULE + "/cmd/other"
        for reason, data in (
            ("构建标签.* -tags", lpmm(build=BUILD + "build\t-tags=simulation\n")), ("构建标签.* -tags", lpmm(build=BUILD + "build\t-tags=renamed\n")),
            ("非发布参数 -ldflags", lpmm(build=BUILD + 'build\t-ldflags="-X a=b"\n')), ("非发布参数 -race", lpmm(build=BUILD + "build\t-race=true\n")),
            ("发布方式", lpmm(build=BUILD.replace("true", "false"))), ("发布方式", lpmm(path=other)),
            ("唯一", lpmm() + lpmm(path=other)), ("唯一", b"ELF"), ("函数名", lpmm(name="")),
        ):
            with self.subTest(reason=reason, data=data), self.assertRaisesRegex(ValueError, reason):
                release.program(data)
        for marker in release.SYNTHETIC:
            with self.subTest(marker=marker), self.assertRaisesRegex(ValueError, "合成盘口"):
                release.program(lpmm() + marker)

    def test_only_the_reviewed_pdfium_is_released(self):
        release.page_program(drawer())
        # Its signature alone also appears elsewhere in the program.
        release.page_program(drawer("\0asm\1\0\0\0other" + PDFIUM.decode()))
        for reason, data in (("PDFium", drawer("")), ("PDFium", drawer(PDFIUM.decode().replace("drawing", "drawinG"))), ("发布方式", lpmm(PDFIUM.decode())),
                             ("构建标签", drawer(build=BUILD + "build\t-tags=simulation\n")), ("函数名", drawer(name=""))):
            with self.subTest(reason=reason, data=data), self.assertRaisesRegex(ValueError, reason):
                release.page_program(data)

    def test_the_page_program_is_complete_or_absent(self):
        release.page_files(shown(), "amd64")
        release.page_files({}, "arm64")
        without = lambda name: {key: data for key, data in shown().items() if key != name}  # noqa: E731
        for reason, files, arch in (
            ("只有 amd64", shown(), "arm64"), ("不全", {}, "amd64"), *(("不全", without(name), "amd64") for name in shown()),
            ("不全", shown(**{CODE[:-1] + "b": b"other"}), "amd64"), ("不全", shown(readme=b"x"), "amd64"),
            ("清单不符", {**shown(), "LICENSES.txt": b"other"}, "amd64"), ("清单不符", shown(**{"LICENSES.txt": b""}), "amd64"),
            ("PDFium", shown(**{"lpmm-page": drawer("")}), "amd64"),
        ):
            with self.subTest(reason=reason, files=sorted(files), arch=arch), self.assertRaisesRegex(ValueError, reason):
                release.page_files(files, arch)

    def test_amd64_is_built_where_its_code_can_be_compiled(self):
        with patch.object(release, "native", return_value=False), patch.object(release, "snapshot") as snapshot:
            with self.assertRaisesRegex(ValueError, "须在 linux/amd64 上构建"):
                release.compile_packages(self.base, self.base, "amd64")
            snapshot.assert_not_called()
        for system, machine, here in (("Linux", "x86_64", True), ("Linux", "aarch64", False), ("Darwin", "x86_64", False)):
            with patch.object(release.os, "uname", return_value=os.uname_result((system, "", "", "", machine))):
                self.assertIs(release.native(), here)

    def test_the_page_program_is_packed_with_its_code_and_terms(self):
        def run(cmd, *, cwd, env, check, timeout=0):
            self.assertTrue(check)
            if cmd[0] == "go":
                self.assertEqual((cmd[1:5], cmd[-1], env), (["build", "-mod=readonly", "-buildvcs=false", "-trimpath"], "./cmd/lpmm-page", {"GOARCH": "amd64"}))
                cmd[-2].write_bytes(drawer())
                return
            self.assertEqual((cmd[1:3], env, timeout > 0), (["-compile", "-code"], {}, True))
            target = cmd[3].parent / CODE
            target.parent.mkdir(parents=True)
            target.write_bytes(b"compiled")

        with patch.object(release.subprocess, "run", run), patch.object(release, "licenses", return_value=b"terms"):
            files = release.compile_page(self.base, self.base, {"GOARCH": "amd64"})
        self.assertEqual(files, {"page/" + name: data for name, data in shown().items()})

    def test_every_part_has_its_terms(self):
        backend, places = self.base / "backend", {}
        parts = backend / "cmd/lpmm-page/licenses"
        parts.mkdir(parents=True)
        for name, files in {"example.test/a v1.0.0": ("LICENSE", "NOTICE", "go.mod"), "goroot": ("LICENSE", "PATENTS")}.items():
            places[name] = self.base / name.replace("/", "-")
            places[name].mkdir()
            for file in files:
                (places[name] / file).write_text(f"{file} of {name}\n")

        def printed(cmd, *, cwd, env, text):
            self.assertEqual((cwd, env, text), (backend, {"GOARCH": "amd64"}, True))
            if cmd[1] == "env":
                return f"{places['goroot']}\n"
            self.assertEqual(cmd[-1], "./cmd/lpmm-page")
            return f"\nexample.test/a v1.0.0\t{places['example.test/a v1.0.0']}\n" * 2

        def terms():
            with patch.object(release.subprocess, "check_output", printed):
                return release.licenses(backend, {"GOARCH": "amd64"}).decode()

        with self.assertRaisesRegex(ValueError, "PDFium 的许可"):
            terms()
        for name in ("pdfium", "freetype"):
            (parts / (name + ".txt")).write_text(name)
        found = terms()
        self.assertEqual(re.findall("==== (.*) ====", found), ["Go: LICENSE", "Go: PATENTS", "example.test/a v1.0.0: LICENSE", "example.test/a v1.0.0: NOTICE",
                                                               "PDFium: freetype", "PDFium: pdfium"])
        self.assertIn("NOTICE of example.test/a", found)
        (places["example.test/a v1.0.0"] / "LICENSE").unlink()
        with self.assertRaisesRegex(ValueError, "example.test/a v1.0.0 没有许可文本"):
            terms()
        # What the upstream package of the same PDFium lists, and what its module adds.
        listed = {path.stem for path in (ROOT / "backend/cmd/lpmm-page/licenses").iterdir()}
        self.assertGreaterEqual(listed, {"abseil", "agg23", "brotli", "emscripten", "freetype", "harfbuzz", "icu", "lcms", "libjpeg_turbo", "libopenjpeg", "libpng", "musl", "pdfium", "zlib",
                                         # The C++ library and the helpers of the compiler are linked into the module.
                                         "libcxx", "libcxxabi", "compiler-rt"})

    def test_the_program_is_read_from_the_finished_image(self):
        good = lpmm()

        def files(*items):
            raw = io.BytesIO()
            with tarfile.open(fileobj=raw, mode="w") as archive:
                for name, kind, data in items:
                    info = tarfile.TarInfo(name)
                    info.type, info.size = kind, len(data)
                    archive.addfile(info, io.BytesIO(data))
            return raw.getvalue()

        place = ("page", tarfile.DIRTYPE, b"")
        pages = files(place, *(("page/" + name, tarfile.REGTYPE, data) for name, data in shown().items()))

        def check(copied, entry=b'["/lpmm","--runtime","/srv/lpmm"]', broken="", slow="", page=pages, arch=b'"amd64"'):
            asked = []

            def docker(cmd, *, capture_output, timeout):
                asked.append(cmd[1:])
                self.assertTrue(cmd[0] == "docker" and capture_output and 0 < timeout <= 30)
                if cmd[1] == slow:
                    raise subprocess.TimeoutExpired(cmd, timeout)
                reply = {"image": b"[" + entry + b"," + arch + b"]", "create": b"c0ffee\n", "cp": page if cmd[2] == "c0ffee:/page" else copied, "rm": b""}[cmd[1]]
                return subprocess.CompletedProcess(cmd, int(cmd[1] == broken), reply, b"daemon says no")

            with patch.object(release.subprocess, "run", docker):
                try:
                    return release.image("local/backend@sha256:1"), asked
                finally:
                    # Created and read, never started, and removed whatever was found.
                    self.assertFalse({"run", "start", "exec"} & {cmd[0] for cmd in asked})
                    self.assertEqual(["rm", "--force", "c0ffee"] in asked, "cp" in {cmd[0] for cmd in asked})

        plain = files(("lpmm", tarfile.REGTYPE, good))
        found, asked = check(plain)
        self.assertEqual(found, release.digest(good))
        self.assertEqual(asked[1:4], [["create", "--pull=never", "--network=none", "local/backend@sha256:1"], ["cp", "c0ffee:/lpmm", "-"], ["cp", "c0ffee:/page", "-"]])
        self.assertEqual(check(plain, page=files(place), arch=b'"arm64"')[0], release.digest(good))
        for reason, copied, options in (
            ("构建标签", files(("lpmm", tarfile.REGTYPE, lpmm(build=BUILD + "build\t-tags=simulation\n"))), {}),
            ("只供测试的包 adapters/simvenue", files(("lpmm", tarfile.REGTYPE, lpmm(release.MODULE + "/internal/adapters/simvenue.New"))), {}),
            ("普通文件", files(("lpmm", tarfile.SYMTYPE, b"")), {}), ("普通文件", files(("lpmm", tarfile.DIRTYPE, b""), ("lpmm/lpmm", tarfile.REGTYPE, good)), {}),
            ("不全", plain, {"page": files(place)}), ("只有 amd64", plain, {"arch": b'"arm64"'}), ("普通文件以外", plain, {"page": files(place, ("page/lpmm-page", tarfile.SYMTYPE, b""))}),
            ("清单不符", plain, {"page": files(*(("page/" + name, tarfile.REGTYPE, b"x" if name == CODE else data) for name, data in shown().items()))}),
            ("入口", plain, {"entry": b'["/other","/lpmm"]'}), ("入口", plain, {"entry": b"null"}),
            ("docker cp 失败 daemon says no", plain, {"broken": "cp"}), ("docker create 失败", plain, {"broken": "create"}), ("docker image 失败", plain, {"broken": "image"}),
        ):
            with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                check(copied, **options)
        with self.assertRaises(subprocess.TimeoutExpired):
            check(plain, slow="cp")

    def test_a_node_checks_images_without_newer_modules(self):
        # The Python of the node is older than the one that builds. Nothing it needs may come from there.
        code = ast.parse(Path(release.__file__).read_text(encoding="utf-8"), feature_version=(3, 9))
        needed = {name.name for line in code.body if isinstance(line, ast.Import) for name in line.names} | {line.module for line in code.body if isinstance(line, ast.ImportFrom)}
        self.assertEqual(needed, {"argparse", "hashlib", "io", "json", "os", "pathlib", "re", "shutil", "subprocess", "tarfile", "tempfile"})
        with patch.object(sys, "argv", ["release.py", "image", "x"]), patch.object(release, "image", side_effect=ValueError("构建标签")):
            with self.assertRaisesRegex(SystemExit, "镜像内程序核对失败 构建标签"):
                release.main()

    def test_stand_ins_are_neither_linked_nor_imported(self):
        # The same packages that the layer gate keeps out of everything that ships.
        kept = {"adapters/" + name for name in quality.LOCAL_VENUE | quality.SIMULATED}
        kits = {name for name in release.STAND_INS if quality.TEST_KIT.match(name)}
        self.assertEqual(set(release.STAND_INS), kept | kits | {"ports/simkit"})
        self.assertEqual(len(kits), quality.TEST_KIT.pattern.partition(")")[0].count("|") + 1)
        clean = release.MODULE + "/internal/bootstrap\n" + release.MODULE + "/internal/adapters/cex\n"
        release.graph(clean)
        for name in release.STAND_INS:
            package = release.MODULE + "/internal/" + name
            with self.subTest(name=name):
                for symbol in (package + ".New", package + "/file.go", package + ".(*Sim).Send"):
                    with self.assertRaisesRegex(ValueError, "只供测试的包 " + name):
                        release.program(lpmm(symbol))
                with self.assertRaisesRegex(ValueError, "只供测试的包 .*" + name):
                    release.graph(clean + package)
        release.program(lpmm(release.MODULE + "/internal/adapters/simvenuex.New"))
        for package in (release.MODULE + "/internal/adapters/pageimage/render", "github.com/klippa-app/go-pdfium/webassembly", "github.com/tetratelabs/wazero"):
            with self.subTest(package=package), self.assertRaisesRegex(ValueError, "解析客户文件"):
                release.graph(clean + package)
        release.graph(clean + release.MODULE + "/internal/adapters/pageimage")
        with self.assertRaisesRegex(ValueError, "不是 lpmm"):
            release.graph("fmt\nnet/http\n")

    def test_materials_stay_out_of_the_program(self):
        # The harness and its unit tests use one book. No value of it that a
        # reader could take for a real price, balance, proof or address may be
        # written into the program. Limits and quantities are configuration.
        book = json.loads(demo.FIXTURE_BOOK)
        unit = (ROOT / "backend/internal/bootstrap/synthetic_test.go").read_text()
        self.assertEqual("".join(re.findall("`([^`]*)`", unit.partition("const testBook = ")[2].partition("func ")[0])),
                         demo.FIXTURE_BOOK)
        deal = book["SyntheticDeal"]
        values = [book["SyntheticVenue"], book["SyntheticWallet"], deal["Amount"], deal["Price"], deal["Free"][1],
                  *(level.partition(":")[0] for level in book["SyntheticBids"] + book["SyntheticAsks"])]
        self.assertEqual(len(values), 9)
        # The simulator's example book has callers in tests only, so the linker
        # leaves it out of the program.
        simulator = "backend/internal/adapters/simvenue/simulator.go"
        callers = subprocess.run(["git", "grep", "-lF", "simvenue.Fixture(", "--", "backend"],
                                 cwd=ROOT, capture_output=True, text=True).stdout.split()
        self.assertTrue(callers)
        self.assertEqual([path for path in callers if not path.endswith("_test.go")], [])
        for value in values:
            with self.subTest(value=value):
                found = subprocess.run(["git", "grep", "-lF", "-e", f'"{value}"', "--", "backend/cmd", "backend/internal", "backend/db"],
                                       cwd=ROOT, capture_output=True, text=True).stdout.split()
                self.assertEqual([path for path in found if not path.endswith("_test.go") and path != simulator], [])
        # The search itself has to be able to find one.
        self.assertTrue(subprocess.run(["git", "grep", "-lF", "-e", '"70070"', "--", "backend/internal"],
                                       cwd=ROOT, capture_output=True).stdout)

    def test_lock_mismatch(self):
        store = self.base / "installed/node_modules/.pnpm"
        store.mkdir(parents=True)
        (self.site / "pnpm-lock.yaml").write_bytes(b"tools\n---\nworkspace")
        lock = store / "lock.yaml"
        lock.write_bytes(b"old")
        with self.assertRaisesRegex(ValueError, "锁文件"):
            release.dependencies(self.site, self.base / "installed")
        lock.write_bytes(b"workspace")
        release.dependencies(self.site, self.base / "installed")
        self.assertEqual((self.site / "node_modules/.pnpm/lock.yaml").read_bytes(), b"workspace")

    def test_dependency_links_stay_in_snapshot(self):
        installed = self.base / "installed"
        store = installed / "node_modules/.pnpm"
        store.mkdir(parents=True)
        (store / "lock.yaml").write_bytes(b"workspace")
        (installed / "node_modules/app").symlink_to("../packages/app")
        (self.base / "outside").mkdir()
        for index, target in enumerate((None, "../../outside", "missing", "loop")):
            with self.subTest(target=target):
                web = self.base / f"snapshot-{index}"
                (web / "packages/app").mkdir(parents=True)
                (web / "pnpm-lock.yaml").write_bytes(b"workspace")
                link = installed / "node_modules/loop"
                # Even an absolute link into this copy would tie it to one host.
                link.symlink_to(target or web / "packages/app")
                with self.assertRaisesRegex(ValueError, "依赖链接"):
                    release.dependencies(web, installed)
                link.unlink()
        (self.site / "packages/app").mkdir(parents=True)
        (self.site / "pnpm-lock.yaml").write_bytes(b"workspace")
        release.dependencies(self.site, installed)
        self.assertTrue((self.site / "node_modules/app").samefile(self.site / "packages/app"))

    def test_linked_installation_root(self):
        installed = self.base / "installed"
        (installed / "node_modules").mkdir(parents=True)
        store = self.base / "store"
        store.mkdir()
        (store / "lock.yaml").write_bytes(b"workspace")
        (self.site / "pnpm-lock.yaml").write_bytes(b"workspace")
        (installed / "node_modules/.pnpm").symlink_to(store)
        with self.assertRaisesRegex(ValueError, "依赖根目录"):
            release.dependencies(self.site, installed)
        (installed / "node_modules/.pnpm").unlink()
        store.rename(installed / "node_modules/.pnpm")
        (self.site / "apps/ops").mkdir(parents=True)
        (installed / "apps/ops").mkdir(parents=True)
        (installed / "apps/ops/node_modules").symlink_to(installed / "node_modules")
        with self.assertRaisesRegex(ValueError, "工作区目录"):
            release.dependencies(self.site, installed)

    @staticmethod
    def compile(_, out, arch):
        (out / "release.json").write_text(json.dumps({"arch": arch, "commit": "a" * 40}))
        for name in (f"lpmm-linux-{arch}", "ops", "platform", "wallet"):
            (out / (name + ".tar")).write_text(name)

    def test_publish_and_verify(self):
        destination = self.base / "bundle"
        with patch.object(release, "compile_packages", side_effect=self.compile):
            meta, expected = release.build(destination, "arm64")
        self.assertEqual(release.verify(destination, expected), meta)
        with self.assertRaisesRegex(ValueError, "输出目录"):
            release.build(destination, "arm64")
        extra = destination / "extra"
        extra.write_text("ignore?")
        with self.assertRaisesRegex(ValueError, "列表"):
            release.verify(destination, expected)
        extra.unlink()
        (destination / "wallet.tar").write_bytes((destination / "platform.tar").read_bytes())
        with self.assertRaisesRegex(ValueError, "内容"):
            release.verify(destination, expected)
        (destination / "SHA256SUMS").write_bytes(release.checksums(destination))
        with self.assertRaisesRegex(ValueError, "摘要"):
            release.verify(destination, expected)

    def test_failed_build_is_not_published(self):
        destination = self.base / "incomplete"
        with patch.object(release, "compile_packages", side_effect=ValueError), self.assertRaises(ValueError):
            release.build(destination, "amd64")
        self.assertFalse(destination.exists())

    def test_toolchain_environment(self):
        (self.base / "mise.toml").write_text('[tools]\ngo="1.2.3"\nnode="4.5.6"\npnpm="7.8.9"')
        versions = ["cache\nmodules", "go1.2.3", "v4.5.6", "7.8.9", release.MODULE + "/internal/bootstrap"]
        injected = dict(VITE_VALUE="fixture", LPMM_TESTNET_FILE="fixture", NODE_OPTIONS="fixture",
                        GOFLAGS="fixture", AWS_PROFILE="fixture")
        with patch.dict(os.environ, injected), patch.object(release, "snapshot"), \
                patch.object(release, "dependencies"), \
                patch.object(release.subprocess, "check_output", side_effect=versions), \
                patch.object(release.subprocess, "run") as run, self.assertRaisesRegex(ValueError, "普通文件"):
            # No binary will be produced by the mocked compiler.
            release.compile_packages(self.base, self.base, "arm64")
        self.assertEqual(len(run.call_args_list), 4)
        self.assertEqual(run.call_args_list[-1].args[0],
                         ["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", self.base / "lpmm", "./cmd/lpmm"])
        # The product scan covers exactly the packed sites, before packing.
        self.assertEqual(run.call_args_list[1].args[0][-4:], [release.SCAN, *release.SITES])
        for call in run.call_args_list:
            env = call.kwargs["env"]
            self.assertTrue(injected.keys().isdisjoint(env))
            self.assertEqual(env["HOME"], str(self.base / "home"))
            self.assertEqual((env["GOOS"], env["GOARCH"], env["CGO_ENABLED"]), ("linux", "arm64", "0"))
            self.assertEqual(env["GOPROXY"], "off")
        self.assertIn("-trimpath", run.call_args.args[0])
        self.assertIn("-mod=readonly", run.call_args.args[0])
