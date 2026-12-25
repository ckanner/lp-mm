"""T43 Docker build boundaries. No daemon, credentials or downloads needed."""
import io
import json
from pathlib import Path
import sys
import tarfile
import tempfile
import tomllib
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "deploy/docker"))
import images  # noqa: E402
import smoke  # noqa: E402

release = images.release


class DockerReleaseTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.commit = "4" * 40
        self.tools = tomllib.loads((release.ROOT / "mise.toml").read_text())["tools"]
        self.meta = {"commit": self.commit, "arch": "arm64", "tools": self.tools}
        # Only what the checks read: the header, the build settings and one function name.
        self.binary = (b"\x7fELF\x02\x01" + bytes(12) + b"\xb7\x00" + f"{release.MODULE}/internal/bootstrap.Run\0"
                       f"path\t{release.MODULE}/cmd/lpmm\nbuild\t-buildmode=exe\nbuild\t-compiler=gc\nbuild\t-trimpath=true\n".encode())
        self.pack("lpmm-linux-arm64", {"lpmm": self.binary})
        for role in release.SITES:
            self.pack(role, self.site(role))
        self.digest = self.seal()

    def site(self, role):
        assets = {"index.html": role.encode(), "assets/live.js": b"live"}
        files = {key: release.digest(data) for key, data in assets.items()}
        manifest = {"entry": role, "files": files}
        if role == "wallet":
            manifest["limits"] = {"POST /wallet/v1/session/login": 65536}
        return {**assets, "site.mjs": b"server", "site.json": json.dumps(manifest).encode()}

    def pack(self, name, files):
        path = self.root / (name + ".tar")
        path.unlink(missing_ok=True)
        release.pack(path, files, [])

    def seal(self):
        (self.root / "release.json").write_text(json.dumps(self.meta))
        sums = release.checksums(self.root)
        (self.root / "SHA256SUMS").write_bytes(sums)
        return release.digest(sums)

    def build(self, **kwargs):
        args = dict(directory=self.root, digest=self.digest, commit=self.commit, arch="arm64", prefix="local")
        return images.build(**{**args, **kwargs})

    def reject(self, reason, **kwargs):
        with patch.object(images.subprocess, "run") as run:
            with self.assertRaisesRegex(ValueError, reason):
                self.build(**kwargs)
            run.assert_not_called()

    def test_isolated_build_inputs(self):
        def inspect(cmd, check):
            context = cmd[-1]
            role = context.name
            actual = {str(p.relative_to(context)): p.read_bytes()
                      for p in context.rglob("*") if p.is_file()}
            self.assertTrue(check)
            self.assertIn("--network=none", cmd)
            self.assertIn("--load", cmd)
            self.assertNotIn("--push", cmd)
            self.assertIn("linux/arm64", cmd)
            self.assertIn(f"org.opencontainers.image.revision={self.commit}", cmd)
            self.assertIn(f"org.lpmm.release.sha256={self.digest}", cmd)
            recipe = cmd[cmd.index("-f") + 1].read_text()
            self.assertRegex(recipe, r"^FROM [^ ]+@sha256:[0-9a-f]{64}(?: |\n)")
            self.assertIn("USER 65532:65532", recipe)
            if role == "backend":
                self.assertEqual(actual, {"lpmm": self.binary})
                self.assertIn('"/srv/lpmm/db"', recipe)
            else:
                self.assertEqual(actual, self.site(role))
                self.assertEqual(cmd[cmd.index("--target") + 1], role)
                self.assertEqual((context / "assets").stat().st_mode & 0o777, 0o755)
                self.assertIn(f'"/app/site.mjs", "{role}"', recipe)
                self.assertIn("FROM scratch", recipe)
        with patch.object(images.subprocess, "run", side_effect=inspect) as run:
            tags = self.build()
            self.assertEqual(tags, {r: f"local-{r}:{self.commit}-arm64" for r in ("backend", "platform", "ops", "wallet")})
            self.assertEqual(run.call_count, 4)
            self.assertTrue(all(not call.args[0][-1].exists() for call in run.call_args_list))

    def test_the_page_program_reaches_its_image(self):
        """The rules of its content are in test_staging_release.py."""
        head = b"\x7fELF\x02\x01" + bytes(12) + b"\x3e\x00"
        code = "code/wazero-v1.12.0-amd64-linux/" + "a" * 64
        page = {"lpmm-page": head + b"page", code: b"compiled", "LICENSES.txt": b"terms", "SHA256SUMS": b"sums"}
        archive, count = self.root / "backend.tar", 0

        def unpack(files, arch="amd64"):
            nonlocal count
            count += 1
            archive.unlink(missing_ok=True)
            release.pack(archive, files, [])
            images.unpack(archive, self.root / f"context-{count}", "backend", arch)
            return self.root / f"context-{count}"

        whole = {"lpmm": head + self.binary[20:], **{"page/" + name: data for name, data in page.items()}}
        with patch.object(release, "page_files") as check:
            place = unpack(whole)
            check.assert_called_once_with(page, "amd64")
            self.assertEqual({path.relative_to(place).as_posix(): path.stat().st_mode & 0o777 for path in place.rglob("*") if path.is_file()},
                             {name: 0o755 if name in {"lpmm", "page/lpmm-page"} else 0o644 for name in whole})
            check.reset_mock()
            place = unpack({"lpmm": self.binary}, "arm64")
            check.assert_called_once_with({}, "arm64")
            self.assertTrue((place / "page").is_dir())
            check.side_effect = ValueError("不全")
            with self.assertRaisesRegex(ValueError, "不全"):
                unpack(whole)
            check.side_effect = None
            for name in ("page/readme", "page/code/a", "page/../lpmm-page", "page/lpmm-page/x"):
                with self.subTest(name=name), self.assertRaisesRegex(ValueError, "发布约定"):
                    unpack({**whole, name: b"x"})
            with self.assertRaisesRegex(ValueError, "架构不匹配"):
                unpack({**whole, "page/lpmm-page": self.binary})
            with self.assertRaisesRegex(ValueError, "缺少 Go 程序"):
                unpack({name: data for name, data in whole.items() if name != "lpmm"})
        with self.assertRaisesRegex(ValueError, "清单不符|不全|附件转换程序"):
            unpack(whole)

    def test_release_identity_and_trust(self):
        self.reject("前缀", prefix="registry.example/test")
        self.reject("清单与指定摘要", digest="a" * 64)
        self.reject("目标提交", commit="f" * 40)
        self.reject("目标架构", arch="amd64")
        self.meta["tools"]["node"] = "0.0.1"
        self.digest = self.seal()
        self.reject("工具版本")
        (self.root / "ops.tar").write_bytes(b"changed")
        self.reject("内容已变化")
        (self.root / "users.json").touch()
        self.reject("制品列表")

    def test_wrong_arch_binary(self):
        self.pack("lpmm-linux-arm64", {"lpmm": self.binary[:18] + b"\x3e\x00" + self.binary[20:]})
        self.reject("Linux 架构", digest=self.seal())

    def test_test_program_never_becomes_an_image(self):
        for data, reason in ((self.binary + b"build\t-tags=simulation\n", "构建标签"), (self.binary[:20] + b"stripped", "构建信息"),
                             (self.binary + release.MODULE.encode() + b"/internal/adapters/simvenue.New", "adapters/simvenue")):
            with self.subTest(reason=reason):
                self.pack("lpmm-linux-arm64", {"lpmm": data})
                self.reject(reason, digest=self.seal())

    def test_last_site_invalid_prevents_all_builds(self):
        for files, reason in [
            (self.site("platform"), "站点不匹配"),
            ({**self.site("wallet"), "assets/live.js": b"changed"}, "构建清单"),
            ({**self.site("wallet"), "assets/extra.css": b"other"}, "未列入清单"),
            ({**self.site("wallet"), "../db": b"local"}, "制品路径"),
            ({**self.site("wallet"), "users.json": b"sample"}, "制品路径"),
            ({**self.site("wallet"), "site.json": self.site("wallet")["site.json"].replace(b"65536", b"0")}, "上限无效"),
        ]:
            with self.subTest(reason=reason):
                self.pack("wallet", files)
                self.reject(reason, digest=self.seal())
        (self.root / "wallet.tar").unlink()
        self.reject("制品列表", digest=self.seal())

    def test_nonregular_duplicate_and_key(self):
        for kind, data, reason in [
            (tarfile.SYMTYPE, b"", "制品路径"),
            (tarfile.REGTYPE, b"duplicate", "制品路径"),
            (tarfile.REGTYPE, b"-----BEGIN PRIVATE KEY-----", "含私钥"),
        ]:
            with self.subTest(reason=reason):
                with tarfile.open(self.root / "ops.tar", "w") as archive:
                    info = tarfile.TarInfo("site.mjs")
                    info.type, info.size = kind, len(data)
                    for _ in range(2):
                        archive.addfile(info, io.BytesIO(data))
                self.reject(reason, digest=self.seal())

    @patch("builtins.print")
    def test_smoke_starts_every_role_without_configuration(self, output):
        image = {"Os": "linux", "Architecture": "arm64", "Id": "sha256:local", "Config": {
            "User": "65532:65532", "Labels": {"org.lpmm.release.sha256": self.digest,
                                              "org.opencontainers.image.revision": self.commit}}}
        refusal = Mock(returncode=1, stderr="lpmm: 常驻配置无效")
        with patch.object(smoke.subprocess, "check_output", return_value=json.dumps([image])), \
                patch.object(smoke.release, "image") as program, patch.object(smoke.subprocess, "run", return_value=refusal) as run:
            # The program of the loaded image is checked before anything of it runs.
            program.side_effect = ValueError("构建标签")
            with self.assertRaisesRegex(ValueError, "构建标签"):
                smoke.check({"backend": "test"}, self.tools["node"], self.commit, "arm64", self.digest)
            program.assert_called_once_with("sha256:local")
            run.assert_not_called()
            program.side_effect = None
            smoke.check({"backend": "test"}, self.tools["node"], self.commit, "arm64", self.digest)
            started = [call.args[0][-1] for call in run.call_args_list if "--action" in call.args[0]]
            self.assertEqual(started, ["worker", "platform", "ops", "wallet"])
            for wrong in (Mock(returncode=0, stderr=refusal.stderr), Mock(returncode=1, stderr="other")):
                run.return_value = wrong
                with self.assertRaisesRegex(ValueError, "worker 缺少私有配置"):
                    smoke.check({"backend": "test"}, self.tools["node"], self.commit, "arm64", self.digest)
                with self.assertRaisesRegex(ValueError, "local 缺少私有配置"):
                    smoke.site("local", "wallet", self.tools["node"], ["docker", "run"])
        output.assert_called_once_with("backend isolated smoke OK")

    def test_smoke_draws_in_the_image_for_amd64_only(self):
        self.assertEqual(smoke.picture(8, 2)[:33], b"\x89PNG\r\n\x1a\n\0\0\0\rIHDR\0\0\0\x08\0\0\0\x02\x08\x02\0\0\0" + smoke.zlib.crc32(b"IHDR\0\0\0\x08\0\0\0\x02\x08\x02\0\0\0").to_bytes(4))
        half = bytes(800 * 3) + b"\xff" * (800 * 3)

        def drawn(cmd, **options):
            self.assertEqual(cmd[:2] + cmd[-5:], ["docker", "run", "local", "-code", "/page/code", "-type", cmd[-1]])
            self.assertIn("/page/lpmm-page", cmd)
            height = {"application/pdf": 800, "image/png": 1000}[cmd[-1]]
            self.assertTrue(options["input"].startswith(b"%PDF" if height == 800 else b"\x89PNG"))
            head = json.dumps({"Width": 1600, "Height": height, "Pages": 1, "Refused": "", **change.pop("head", {})}).encode()
            answer = {"returncode": 0, "stdout": head + b"\n" + half * height, "stderr": b"", **change}
            return Mock(**answer)

        for change in ({}, {"returncode": 1}, {"head": {"Refused": "TOO_LARGE"}}, {"stdout": b'{"Width":1600,"Height":800,"Pages":1,"Refused":""}\n'},
                       {"stdout": b'{"Width":1600,"Height":800,"Pages":1,"Refused":""}\n' + b"\xff" * (4800 * 800)}):
            wrong = bool(change)
            with self.subTest(change=str(change)[:60]), patch.object(smoke.subprocess, "run", side_effect=drawn) as run, \
                    patch.object(smoke, "picture", return_value=b"\x89PNG"):
                if wrong:
                    with self.assertRaisesRegex(ValueError, "没有画出 application/pdf"):
                        smoke.pages("local", ["docker", "run"])
                else:
                    smoke.pages("local", ["docker", "run"])
                    self.assertEqual(run.call_count, 2)
        for arch in ("amd64", "arm64"):
            image = {"Os": "linux", "Architecture": arch, "Id": "sha256:local", "Config": {
                "User": "65532:65532", "Labels": {"org.lpmm.release.sha256": self.digest, "org.opencontainers.image.revision": self.commit}}}
            with patch.object(smoke.subprocess, "check_output", return_value=json.dumps([image])), patch.object(smoke.release, "image"), \
                    patch.object(smoke.subprocess, "run"), patch.object(smoke, "refuse_start"), patch.object(smoke, "pages") as pages, patch("builtins.print"):
                smoke.check({"backend": "test"}, self.tools["node"], self.commit, arch, self.digest)
            self.assertEqual(pages.call_count, arch == "amd64")

    @patch("builtins.print")
    def test_smoke_checks_loaded_image_before_use(self, output):
        labels = {"org.lpmm.release.sha256": self.digest, "org.opencontainers.image.revision": self.commit}
        config = {"User": "65532:65532", "Labels": labels}
        image = {"Os": "linux", "Architecture": "arm64", "Config": config, "Id": "sha256:local"}
        with patch.object(smoke.subprocess, "check_output") as inspect, patch.object(smoke, "site") as site:
            def run():
                inspect.return_value = json.dumps([image])
                smoke.check({"ops": "test"}, self.tools["node"], self.commit, "arm64", self.digest)
            labels["org.lpmm.release.sha256"] = "0" * 64
            with self.assertRaisesRegex(ValueError, "制品摘要"):
                run()
            labels["org.lpmm.release.sha256"] = self.digest
            config["User"] = "root"
            with self.assertRaisesRegex(ValueError, "镜像用户"):
                run()
            site.assert_not_called()
            config["User"] = "65532:65532"
            run()
            output.assert_called_once_with("ops isolated smoke OK")
            args = site.call_args.args
            self.assertEqual(args[0], image["Id"])
            for flag in ("--read-only", "--network=none", "--pull=never", "--cap-drop=ALL", "linux/arm64"):
                self.assertIn(flag, args[-1])
