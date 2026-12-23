"""Offline checks of the contract generator. Needs neither hz nor protoc."""
import json
from pathlib import Path
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import contracts  # noqa: E402


def rpc(name, verb, path, note=""):
    return f'{note}  rpc {name}(Nothing) returns (Nothing) {{ option (api.{verb}) = "{path}"; }}\n'


class DeclaredRoutes(unittest.TestCase):
    def rejected(self, text, wallet, message):
        with self.subTest(text=text), self.assertRaisesRegex(SystemExit, message):
            contracts.declared_routes(text, wallet)

    def test_four_verbs_and_upload(self):
        text = (rpc("Read", "get", "/wallet/v1/a") + rpc("Add", "post", "/wallet/v1/a")
                + rpc("Put", "put", "/wallet/v1/a/:id", "  // @upload raw file\n\n")
                + rpc("Drop", "delete", "/wallet/v1/a/:id") + rpc("Hook", "post", "/webhooks/v1/kyc"))
        routes, uploads = contracts.declared_routes(text, True)
        self.assertEqual(routes["Put"], ("PUT", "/wallet/v1/a/:id"))
        self.assertEqual({verb for verb, _ in routes.values()}, {"GET", "POST", "PUT", "DELETE"})
        self.assertEqual(uploads, {"Put"})

    def test_fails_closed(self):
        a = rpc("A", "get", "/wallet/v1/a/:x")
        self.rejected(a + rpc("B", "get", "/wallet/v1/a/:y"), True, "重复")
        self.rejected(a + rpc("A", "post", "/wallet/v1/b"), True, "重复")
        self.rejected(rpc("A", "patch", "/wallet/v1/a"), True, "动词")
        self.rejected(rpc("A", "get", "/v1/a"), True, "钱包路由")
        for path in ("/wallet/v2/a", "/webhooks/v2/a", "/wallet/a"):
            self.rejected(rpc("A", "get", path), True, "钱包路由")
        for path in ("/wallet/v1/a", "/webhooks/v1/a", "/wallet"):
            self.rejected(rpc("A", "get", path), False, "机构路由")
        for path in ("wallet/v1/a", "/wallet/v1//a", "/wallet/v1/a/", "/wallet/v1/../a"):
            self.rejected(rpc("A", "get", path), True, "路径")
        self.rejected(rpc("A", "post", "/wallet/v1/a", "// @upload\n"), True, "@upload 只允许")
        self.rejected(rpc("A", "put", "/webhooks/v1/a", "// @upload\n"), True, "@upload 只允许")
        self.rejected(rpc("A", "put", "/v1/a", "// @upload\n"), False, "@upload 只允许")
        self.rejected("// @upload\nmessage X {}\n" + a, True, "紧邻")
        self.rejected(a + "// @upload\n", True, "没有对应")
        self.rejected("  rpc A(Nothing) returns (Nothing);\n", True, "单行")
        self.rejected("  rpc A(Nothing)\n returns (Nothing);\n", True, "单行")
        self.rejected("/* rpc */\n" + a, True, "块注释")
        self.rejected("service Empty {}\n", True, "为空")
        self.rejected("// " + a, True, "为空")

    def test_repository_contracts(self):
        for _, _, service, wallet in contracts.GROUPS:
            routes, uploads = contracts.declared_routes((contracts.IDL / service).read_text(), wallet)
            self.assertEqual(uploads, {"UploadAttachment"} if wallet else set())
            self.assertTrue(routes)


class Router(unittest.TestCase):
    SOURCE = """
    _wallet := r.Group("/wallet", _walletMw()...)
    _v1 := _wallet.Group("/v1", _v1Mw()...)
    _v1.PUT("/password", append(_changepasswordMw(), walletroutes.ChangePassword)...)
    _v1.DELETE("/item/:id", append(_dropMw(), walletroutes.Drop)...)
    """

    def test_groups_and_verbs(self):
        routes = contracts.router_routes(self.SOURCE)
        self.assertEqual(routes, {"ChangePassword": ("PUT", "/wallet/v1/password"),
                                  "Drop": ("DELETE", "/wallet/v1/item/:id")})
        source = contracts.route_source("walletroutes", routes, routes, {"ChangePassword"}, 5)
        self.assertIn('DropMethod = "DELETE"', source)
        self.assertIn("const UploadLimit = 5\n", source)
        self.assertIn("var UploadPaths = []string{ChangePasswordPath}", source)
        self.assertNotIn("Upload", contracts.route_source("routes", routes, routes))

    def test_mismatch_and_double_registration(self):
        routes = contracts.router_routes(self.SOURCE)
        for declared in ({}, {**routes, "Extra": ("GET", "/x")}):
            with self.assertRaisesRegex(SystemExit, "does not match"):
                contracts.route_source("routes", routes, declared)
        with self.assertRaisesRegex(SystemExit, "twice"):
            contracts.router_routes(self.SOURCE + self.SOURCE)


class SharedSpec(unittest.TestCase):
    def test_bytes_are_embedded_unchanged(self):
        go, ts = contracts.spec_sources(contracts.IDL)
        for symbol, file in contracts.SPECS:
            text = (contracts.IDL / file).read_text(encoding="utf-8")
            line = next(row for row in go.splitlines() if row.startswith(symbol + " = "))
            self.assertEqual(json.loads(line.split(" = ", 1)[1]), text)
            self.assertIn(text.strip() + " as const;", ts)

    def test_duplicate_shared_key_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "i18n").mkdir()
            for _, file in contracts.SPECS:
                (root / file).write_text('{"a":1,"a":2}')
            with self.assertRaisesRegex(SystemExit, "重复键"):
                contracts.spec_sources(root)


if __name__ == "__main__":
    unittest.main()
