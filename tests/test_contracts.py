"""Offline checks of the contract generator. Needs neither hz nor protoc."""
import json
from pathlib import Path
import re
import shutil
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

    def test_four_verbs_and_annotations(self):
        text = (rpc("Read", "get", "/wallet/v1/a", "  // @csv\n") + rpc("Add", "post", "/wallet/v1/a")
                + rpc("Put", "put", "/wallet/v1/a/:id", "  // @upload raw file\n  // @scope recovery\n\n")
                + rpc("Drop", "delete", "/wallet/v1/a/:id") + rpc("Hook", "post", "/webhooks/v1/kyc"))
        routes, requests, marks = contracts.declared_routes(text, True)
        self.assertEqual(routes["Put"], ("PUT", "/wallet/v1/a/:id"))
        self.assertEqual({verb for verb, _ in routes.values()}, {"GET", "POST", "PUT", "DELETE"})
        self.assertEqual(marks, {"upload": {"Put"}, "recovery": {"Put"}, "csv": {"Read"}})
        self.assertEqual(requests["Put"], "Nothing")

    def test_fails_closed(self):
        a = rpc("A", "get", "/wallet/v1/a/:x")
        self.rejected(a + rpc("B", "get", "/wallet/v1/a/:y"), True, "重复")
        self.rejected(a + rpc("A", "post", "/wallet/v1/b"), True, "重复")
        self.rejected(rpc("A", "patch", "/wallet/v1/a"), True, "动词")
        for path in ("/v1/a", "/wallet/v2/a", "/webhooks/v2/a", "/wallet/a"):
            self.rejected(rpc("A", "get", path), True, "钱包路由")
        for path in ("/wallet/v1/a", "/webhooks/v1/a", "/wallet"):
            self.rejected(rpc("A", "get", path), False, "机构路由")
        for path in ("wallet/v1/a", "/wallet/v1//a", "/wallet/v1/a/", "/wallet/v1/../a"):
            self.rejected(rpc("A", "get", path), True, "路径")
        self.rejected(rpc("A", "post", "/wallet/v1/a", "// @upload\n"), True, "只允许")
        self.rejected(rpc("A", "put", "/webhooks/v1/a", "// @upload\n"), True, "只允许")
        self.rejected(rpc("A", "put", "/v1/a", "// @upload\n"), False, "只允许")
        self.rejected(rpc("A", "post", "/wallet/v1/a", "// @csv\n"), True, "只允许")
        self.rejected(rpc("A", "get", "/v1/a", "// @scope recovery\n"), False, "只允许")
        for note in ("// @scope admin\n", "// @public\n", "// @scope\n"):
            self.rejected(rpc("A", "get", "/wallet/v1/a", note), True, "未知的路由标注")
        self.rejected("// @upload\nmessage X {}\n" + a, True, "紧邻")
        self.rejected(a + "// @csv\n", True, "没有对应")
        self.rejected("  rpc A(Nothing) returns (Nothing);\n", True, "单行")
        self.rejected("  rpc A(Nothing)\n returns (Nothing);\n", True, "单行")
        self.rejected("/* rpc */\n" + a, True, "块注释")
        self.rejected("service Empty {}\n", True, "为空")
        self.rejected("// " + a, True, "为空")

    def test_repository_contracts(self):
        for _, messages, service, wallet in contracts.GROUPS:
            routes, requests, marks = contracts.declared_routes((contracts.IDL / service).read_text(), wallet)
            contracts.check_params(routes, requests,
                                   contracts.proto_messages((contracts.IDL / messages).read_text()))
            self.assertEqual(marks["upload"],
                             {"UploadAttachment", "UploadRecoveryAttachment"} if wallet else set())
            self.assertEqual(marks["recovery"], {"ReadSession", "SignOut", "SendRecoveryMail", "StartRecovery",
                                                 "ReadRecovery", "UploadRecoveryAttachment"} if wallet else set())
            self.assertEqual(marks["csv"], {"ExportTransactions"} if wallet else set())


class PathParameters(unittest.TestCase):
    MESSAGES = contracts.proto_messages("""
message Lookup { string order_id = 1; optional uint32 limit = 2; }
message Deep {
  repeated string tags = 1;
  oneof size {
    string from_amount = 2;
  }
  map<string, string> fields = 3;
  Lookup inner = 4;
}
""")

    def check(self, request, verb, path):
        contracts.check_params({"A": (verb, path)}, {"A": request}, self.MESSAGES)

    def test_fields(self):
        self.assertEqual(self.MESSAGES["Lookup"], {"orderId": True, "limit": True})
        self.assertEqual(self.MESSAGES["Deep"],
                         {"tags": False, "fromAmount": True, "fields": False, "inner": False})
        self.check("Lookup", "GET", "/wallet/v1/a/:orderId")
        self.check("Deep", "PUT", "/wallet/v1/a/:fromAmount")

    def test_fails_closed(self):
        for request, verb, path, message in (
                ("Lookup", "GET", "/wallet/v1/a/:order_id", "路径参数"),
                ("Lookup", "GET", "/wallet/v1/a/:id", "路径参数"),
                ("Lookup", "PUT", "/wallet/v1/a/:orderId/:orderId", "路径参数"),
                ("Deep", "PUT", "/wallet/v1/a/:tags", "路径参数"),
                ("Deep", "GET", "/wallet/v1/a", "查询串"),
                ("Deep", "DELETE", "/wallet/v1/a", "查询串"),
                ("Ghost", "GET", "/wallet/v1/a", "未定义")):
            with self.subTest(path=path, request=request), self.assertRaisesRegex(SystemExit, message):
                self.check(request, verb, path)


class Router(unittest.TestCase):
    SOURCE = """
    _wallet := r.Group("/wallet", _walletMw()...)
    _v1 := _wallet.Group("/v1", _v1Mw()...)
    _v1.PUT("/password", append(_changepasswordMw(), walletroutes.ChangePassword)...)
    _v1.DELETE("/item/:id", append(_dropMw(), walletroutes.Drop)...)
    """

    def test_limits_follow_method_and_path(self):
        routes = contracts.router_routes(self.SOURCE)
        self.assertEqual(routes, {"ChangePassword": ("PUT", "/wallet/v1/password"),
                                  "Drop": ("DELETE", "/wallet/v1/item/:id")})
        marks = {"upload": {"ChangePassword"}, "recovery": {"Drop"}, "csv": set()}
        requests, shapes = {"ChangePassword": "A", "Drop": "Big"}, {"A": {"slot": True, "ownerId": True}, "Big": {"id": True}}
        queries = contracts.query_names(routes, requests, shapes, marks)
        self.assertEqual(queries, {"ChangePassword": ["slot", "ownerId"]})
        # A JSON body says all of it, and a callback is not of the wallet.
        self.assertEqual(contracts.query_names(routes, requests, shapes, {"upload": set()}), {})
        self.assertEqual(contracts.query_names({"Hook": ("GET", "/webhooks/v1/a")}, {"Hook": "A"}, shapes, marks), {})
        wallet = (requests, marks, {"default": 64, "upload": 5, "Big": 256}, queries)
        source = contracts.route_source("walletroutes", routes, routes, wallet)
        self.assertIn('DropMethod = "DELETE"', source)
        self.assertIn('ChangePasswordMethod + " " + ChangePasswordPath: 5,', source)
        self.assertIn('DropMethod + " " + DropPath: 256,', source)
        self.assertIn('var UploadRoutes = []string{\nChangePasswordMethod + " " + ChangePasswordPath,\n}', source)
        self.assertIn('var Queries = map[string][]string{\nChangePasswordMethod + " " + ChangePasswordPath: {"slot", "ownerId"},\n}', source)
        self.assertNotIn("BodyLimits", contracts.route_source("routes", routes, routes))
        # The site reads the same rows. Provider callbacks never reach it.
        table = contracts.limit_table({**routes, "Hook": ("POST", "/webhooks/v1/kyc")}, wallet)
        bodies, asked = table.removeprefix("export const bodyLimits = ").removesuffix(" as const;\n").split(" as const;\nexport const queries = ")
        self.assertEqual(json.loads(bodies), {"PUT /wallet/v1/password": 5, "DELETE /wallet/v1/item/:id": 256})
        self.assertEqual(json.loads(asked), {"PUT /wallet/v1/password": ["slot", "ownerId"]})

    def test_upload_limit_never_reaches_delete(self):
        source = (ROOT / "backend/internal/gen/walletroutes/wallet.go").read_text()
        rows = dict(re.findall(r'(\w+)Method \+ " " \+ \w+Path: +(\d+),', source))
        self.assertEqual({k: v for k, v in rows.items() if v != "65536"},
                         {"SaveKycDraft": "262144", "UploadAttachment": "5242880",
                          "UploadRecoveryAttachment": "5242880"})
        self.assertEqual(rows["DeleteAttachment"], "65536")
        paths = {name: f"{verb} {path}" for name, verb, path in re.findall(
            r'(\w+)Method += "(\w+)"\n\t\w+Path += "([^"]+)"', source)}
        site = (ROOT / "web/packages/contracts/gen/wallet_spec.ts").read_text(encoding="utf-8")
        table = json.loads(site.split("export const bodyLimits = ", 1)[1].split(" as const;", 1)[0])
        self.assertEqual(table, {paths[name]: int(size) for name, size in rows.items()
                                 if " /wallet/v1/" in paths[name]})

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

    def test_review_list_is_only_for_the_staff(self):
        go, ts = contracts.spec_sources(contracts.IDL)
        text = (contracts.IDL / "kyc-review.json").read_text(encoding="utf-8")
        self.assertIn("const KycReview = " + json.dumps(text, ensure_ascii=False), go)
        self.assertNotIn("nameMatches", ts)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "idl"
            shutil.copytree(contracts.IDL, root)
            (root / "kyc-review.json").write_text('{"version":1,"version":2}', encoding="utf-8")
            with self.assertRaisesRegex(SystemExit, "重复键"):
                contracts.spec_sources(root)

    def test_every_field_table_is_kept_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "idl"
            shutil.copytree(contracts.IDL, root)
            current = json.loads((root / "kyc-fields.json").read_text(encoding="utf-8"))["version"]
            old = root / "kyc-archive" / f"kyc-fields.v{current - 1}.json"
            text = old.read_text(encoding="utf-8")
            go, _ = contracts.spec_sources(root)
            self.assertIn(json.dumps(text, ensure_ascii=False), go.split("var KycArchive", 1)[1])
            for version in (current, current - 2, current + 1):
                with self.subTest(version=version):
                    old.write_text(json.dumps({**json.loads(text), "version": version}), encoding="utf-8")
                    with self.assertRaisesRegex(SystemExit, "字段表版本缺失或重复"):
                        contracts.spec_sources(root)


if __name__ == "__main__":
    unittest.main()
