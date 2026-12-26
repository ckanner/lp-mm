"""Self-consistency of the shared KYC field matrix. Says nothing about legal sufficiency."""
from copy import deepcopy
import hashlib
import json
from pathlib import Path
import re
import unittest

CONTRACTS = Path(__file__).resolve().parents[1] / "contracts"
KYC = json.loads((CONTRACTS / "kyc-fields.json").read_text(encoding="utf-8"))
ISO = set(json.loads((CONTRACTS / "countries.json").read_text(encoding="utf-8"))["codes"])
# 50 states, DC and the five inhabited territories.
US = set("""AL AK AZ AR CA CO CT DE FL GA HI ID IL IN IA KS KY LA ME MD MA MI MN MS MO MT NE NV NH
NJ NM NY NC ND OH OK OR PA RI SC SD TN TX UT VT VA WA WV WI WY DC PR GU VI AS MP""".split())
# Checks a pattern cannot express; both ends must implement these names (OC05).
ALGORITHMS = {"iso3166-1-alpha2", "usStates", "calendarDate", "gb11643Mod11_2", "ssnAssignedRange"}
TYPED = ("date", "phone", "cnId", "ssn", "usState", "country", "percent")
# The C0 and C1 controls, the two separators, and the characters that show a text in another
# order. Joiners, marks, selectors and direction marks belong to names in many scripts.
TEXTS = ("text", "longText", "documentNumber", "hanName")
UNSAFE = [chr(c) for c in (*range(0x20), *range(0x7F, 0xA0), *range(0x2028, 0x202F), *range(0x2066, 0x206A))]
NAMED = [chr(c) for c in (0x20, 0x41, 0x301, 0x61C, 0x645, 0x651, *range(0x200C, 0x2010), 0x3000, 0x845B, 0xFE0F, 0xE0100)]
RULE_PARTS = {"each", "atLeastOne", "none"}
# A stored draft or application names the version it was checked against. A change
# of the matrix takes the next number, and the old text moves to kyc-archive/.
PUBLISHED = {
    2: "26b75221aa915762540e0dea3f0443939b362a81fb72b54837dec51ca1a56819",
    3: "c8bba3145c2b0e7432da4923dd780bc9abb5e56335bbd7c88ebef95c37175db7",
}


def frozen(version, raw, archive):
    """The versions whose text differs from what was published, or is missing."""
    texts = {**archive, version: raw}
    return sorted(v for v in PUBLISHED.keys() | texts.keys()
                  if hashlib.sha256(texts.get(v, b"")).hexdigest() != PUBLISHED.get(v))


def problems(kyc):
    found = []

    def unique(label, values):
        repeated = sorted({v for v in values if values.count(v) > 1})
        if repeated:
            found.append(f"{label} 重复 {repeated}")

    def condition(label, rule, fields):
        if "any" in rule:
            for part in rule["any"]:
                condition(label, part, fields)
            return
        target = fields.get(rule["field"])
        if target is None:
            found.append(f"{label} 引用不存在的字段 {rule['field']}")
            return
        kind = target["type"]
        allowed = {"country": ISO, "boolean": {"true", "false"}}.get(kind) or set(
            kyc["types"].get(kind, {}).get("values", []))
        if not rule["in"] or not set(rule["in"]) <= allowed:
            found.append(f"{label} 条件取值不属于 {kind}: {rule['in']}")

    def section(label, body):
        fields = {f["id"]: f for f in body["fields"]}
        unique(f"{label} 字段", [f["id"] for f in body["fields"]])
        for field in body["fields"]:
            name = f"{label}.{field['id']}"
            types = [field["type"], *(row["type"] for row in field.get("typeWhen", []))]
            found.extend(f"{name} 类型不存在 {t}" for t in types if t not in kyc["types"])
            if field["tier"] not in {"BASIC", "PII", "SENSITIVE"}:
                found.append(f"{name} 分级无效")
            rules = [row["when"] for row in field.get("typeWhen", [])]
            if not isinstance(field["required"], bool):
                rules.append(field["required"])
            elif "otherwise" in field:
                found.append(f"{name} 没有条件却写了 otherwise")
            if field.get("otherwise", "optional") != "optional":
                found.append(f"{name} otherwise 未知")
            for rule in rules:
                condition(name, rule, fields)
        for row in body["attachments"]:
            if not isinstance(row["required"], bool):
                condition(f"{label}.{row['slot']}", row["required"], fields)

    def predicate(label, rule, fields):
        if "any" in rule:
            for part in rule["any"]:
                predicate(label, part, fields)
        elif "atLeast" in rule:
            if fields.get(rule["field"], {}).get("type") != "percent" or rule["atLeast"] not in kyc:
                found.append(f"{label} 阈值引用无效 {rule}")
        else:
            condition(label, rule, fields)

    def ownership_rules(owners):
        fields = {f["id"]: f for f in owners["fields"]}
        business = {f["id"]: f for f in kyc["business"]["fields"]}
        unique("受益人规则", [rule["id"] for rule in owners["rules"]])
        for rule in owners["rules"]:
            label = f"owners.rules.{rule['id']}"
            parts = RULE_PARTS & rule.keys()
            if len(parts) != 1 or rule.keys() - parts - {"id", "when", "reports"}:
                found.append(f"{label} 结构无效")
                continue
            if "when" in rule:
                condition(label, rule["when"], business)
            if rule.get("reports") not in (fields if "each" in parts else business.keys() | {"owners"}):
                found.append(f"{label} 答复的字段不存在")
            predicate(label, rule[parts.pop()], fields)

    for name, kind in kyc["types"].items():
        if "pattern" in kind:
            try:
                re.compile(kind["pattern"])
            except re.error:
                found.append(f"{name} 正则无法编译")
        if "algorithm" in kind and kind["algorithm"] not in ALGORITHMS:
            found.append(f"{name} 算法名未知")
        if kind.get("notAfter", "today") != "today":
            found.append(f"{name} 日期上限未知")
    found.extend(f"{name} 缺少共享校验" for name in TYPED
                 if not {"pattern", "algorithm"} & kyc["types"][name].keys())
    found.extend(f"{name} 没有任何校验" for name, kind in kyc["types"].items()
                 if not {"pattern", "algorithm", "values"} & kind.keys())
    for name in TEXTS:
        kept = set("\t\n\r") if name == "longText" else set()
        accepts = lambda c: re.fullmatch(kyc["types"][name].get("pattern", ""), f"a{c}b")  # noqa: B023, E731
        if {c for c in UNSAFE if accepts(c)} != kept:
            found.append(f"{name} 控制字符范围不符")
        if not all(accepts(c) for c in NAMED):
            found.append(f"{name} 误拒姓名用字")
    # A value that only hides a refused character is an answer, and a wrong one.
    blank = re.compile(kyc["blank"].replace(r"\p{Zs}", " "))
    if {c for c in UNSAFE if blank.fullmatch(c)} != set("\t\n\r"):
        found.append("控制字符被当作没有填写")
    if not all(blank.fullmatch(chr(c)) for c in (0x61C, 0x200B, 0x200E, 0x200F, 0xFEFF, 0x2060, 0x3164)) or blank.fullmatch("a"):
        found.append("空白的定义不符")

    if kyc["types"]["date"].get("notAfter") != "today":
        found.append("日期须不晚于当天")

    owners = kyc["business"]["owners"]
    if not re.fullmatch(owners["idPattern"], "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f") or re.fullmatch(
            owners["idPattern"], "X12345678"):
        found.append("受益人编号只收 UUID")
    ownership_rules(owners)
    # An owner by shares declares at least the threshold; anyone else declares no percentage.
    share = {"id": "ownershipPercent", "reports": "percent", "each": {"any": [
        {"field": "ownership", "in": ["false"]}, {"field": "percent", "atLeast": "ownershipThreshold"}]}}
    percent = next((f for f in owners["fields"] if f["id"] == "percent"), {})
    if share not in owners["rules"]:
        found.append("持股比例下限规则缺失")
    if percent.get("required") != {"field": "ownership", "in": ["true"]}:
        found.append("持股比例须仅在持股时填写")
    ceiling = kyc["types"]["percent"].get("pattern", "")
    try:
        if not re.fullmatch(ceiling, "100") or any(re.fullmatch(ceiling, v) for v in ("100.01", "101", "-1")):
            found.append("持股比例上限无效")
    except re.error:
        pass  # Reported above as an uncompilable pattern.
    unique("恢复附件槽", [a["slot"] for a in kyc["recovery"]["attachments"]])
    opening = {a["slot"] for body in (kyc["individual"], kyc["business"], owners) for a in body["attachments"]}
    if opening & {a["slot"] for a in kyc["recovery"]["attachments"]}:
        found.append("恢复附件槽与开户附件槽混用")
    section("individual", kyc["individual"])
    section("business", kyc["business"])
    section("owner", owners)
    unique("个人附件槽", [a["slot"] for a in kyc["individual"]["attachments"]])
    unique("企业附件槽", [a["slot"] for a in kyc["business"]["attachments"] + owners["attachments"]])
    unique("受限国家", kyc["restrictedCountries"])
    unique("美国州", kyc["usStates"])
    if not set(kyc["restrictedCountries"]) <= ISO:
        found.append("受限国家含未分配代码")
    if set(kyc["usStates"]) != US:
        found.append("美国州清单不完整或含未知代码")
    if not 0 < owners["min"] <= owners["max"]:
        found.append("受益人数量范围无效")
    if not re.fullmatch(r"\d{1,2}\.\d{2}", kyc["ownershipThreshold"]):
        found.append("持股阈值格式无效")
    return found


class KycFields(unittest.TestCase):
    def test_repository_matrix(self):
        self.assertEqual(problems(KYC), [])

    def test_each_defect_is_reported(self):
        first = lambda k: k["individual"]["fields"][0]  # noqa: E731
        owners = lambda k: k["business"]["owners"]  # noqa: E731
        rule = lambda k, name: next(r for r in owners(k)["rules"] if r["id"] == name)  # noqa: E731
        defects = {
            "引用不存在的字段": lambda k: first(k).update(required={"field": "ghost", "in": ["a"]}),
            "条件取值": lambda k: first(k).update(required={"field": "nationality", "in": ["XX"]}),
            "类型不存在": lambda k: first(k).update(type="ghost"),
            "分级无效": lambda k: first(k).update(tier="PUBLIC"),
            "字段 重复": lambda k: k["individual"]["fields"].append(first(k)),
            "个人附件槽 重复": lambda k: k["individual"]["attachments"].append({"slot": "passport", "required": True}),
            "企业附件槽 重复": lambda k: owners(k)["attachments"].append({"slot": "governance", "required": True}),
            "受限国家 重复": lambda k: k["restrictedCountries"].append("CU"),
            "未分配代码": lambda k: k["restrictedCountries"].append("XX"),
            "美国州 重复": lambda k: k["usStates"].append("NY"),
            "美国州清单": lambda k: k["usStates"].remove("NY"),
            "数量范围": lambda k: owners(k).update(min=21),
            "阈值格式": lambda k: k.update(ownershipThreshold="25"),
            "control 类型不存在": lambda k: owners(k)["fields"][
                [f["id"] for f in owners(k)["fields"]].index("control")].update(type="flag"),
            "正则无法编译": lambda k: k["types"]["ssn"].update(pattern="("),
            "算法名未知": lambda k: k["types"]["cnId"].update(algorithm="mod10"),
            "缺少共享校验": lambda k: k["types"]["phone"].pop("pattern"),
            "持股比例下限规则缺失": lambda k: owners(k)["rules"].pop(
                [r["id"] for r in owners(k)["rules"]].index("ownershipPercent")),
            "仅在持股时填写": lambda k: owners(k)["fields"][
                [f["id"] for f in owners(k)["fields"]].index("percent")].update(required=True),
            "持股比例上限无效": lambda k: k["types"]["percent"].update(pattern=r"[0-9]+(\.[0-9]+)?"),
            "受益人规则 重复": lambda k: owners(k)["rules"].append(owners(k)["rules"][0]),
            "结构无效": lambda k: owners(k)["rules"][0].update(none={"field": "control", "in": ["true"]}),
            "引用不存在的字段 role": lambda k: owners(k)["rules"][1]["atLeastOne"].update(field="role"),
            "引用不存在的字段 ghost": lambda k: rule(k, "thresholdDeclared")["when"].update(field="ghost"),
            "条件取值不属于 boolean": lambda k: rule(k, "thresholdDenied")["when"].update({"in": ["yes"]}),
            "阈值引用无效": lambda k: rule(k, "thresholdDeclared")["atLeastOne"]["any"][0].update(atLeast="ghost"),
            "恢复附件槽 重复": lambda k: k["recovery"]["attachments"].append(k["recovery"]["attachments"][0]),
            "没有条件却写了 otherwise": lambda k: first(k).update(otherwise="optional"),
            "otherwise 未知": lambda k: first(k).update(otherwise="hidden"),
            "gender 没有任何校验": lambda k: k["types"]["gender"].pop("values"),
            "text 控制字符范围不符": lambda k: k["types"]["text"].update(pattern="^[^\n]*$"),
            "longText 控制字符范围不符": lambda k: k["types"]["longText"].update(k["types"]["text"]),
            "hanName 误拒姓名用字": lambda k: k["types"]["hanName"].update(pattern="^[a-z]*$"),
            "控制字符被当作没有填写": lambda k: k.update(blank=k["blank"].replace(r"\n", r"\n\x07")),
            "空白的定义不符": lambda k: k.update(blank=r"^[\p{Zs}\t\n\r]*$"),
            "日期上限未知": lambda k: k["types"]["date"].update(notAfter="birthday"),
            "日期须不晚于当天": lambda k: k["types"]["date"].pop("notAfter"),
            "受益人编号只收 UUID": lambda k: owners(k).update(idPattern="^[A-Za-z0-9-]+$"),
            "答复的字段不存在": lambda k: rule(k, "principalPresent").update(reports="principal"),
            "混用": lambda k: k["recovery"]["attachments"].append({"slot": "passport", "required": True}),
        }
        for message, break_it in defects.items():
            with self.subTest(message):
                broken = deepcopy(KYC)
                break_it(broken)
                self.assertIn(message, "\n".join(problems(broken)))

    def test_a_published_version_never_changes(self):
        raw = (CONTRACTS / "kyc-fields.json").read_bytes()
        archive = {int(p.name.split(".")[1][1:]): p.read_bytes() for p in (CONTRACTS / "kyc-archive").iterdir()}
        self.assertEqual({v: json.loads(text)["version"] for v, text in archive.items()}, {v: v for v in archive})
        self.assertEqual(max(PUBLISHED), KYC["version"])
        self.assertEqual(frozen(KYC["version"], raw, archive), [])
        self.assertEqual(frozen(KYC["version"], raw + b" ", archive), [KYC["version"]])
        self.assertEqual(frozen(KYC["version"], raw, {}), [2])
        self.assertEqual(frozen(4, raw, archive), [3, 4])

    def test_the_database_has_the_same_floor(self):
        sql = (CONTRACTS.parent / "backend/db/migrations/00039_wallet_kyc.sql").read_text(encoding="utf-8")
        floors = re.findall(r"ownership_percent BETWEEN (\d+) AND 100", sql)
        self.assertEqual([f"{floor}.00" for floor in floors], [KYC["ownershipThreshold"]])

    def test_the_staff_page_names_everything_a_customer_can_submit(self):
        text = (CONTRACTS.parent / "web/apps/ops/src/live/walletLabels.ts").read_text(encoding="utf-8")

        def names(table):
            block = text.split(f"const {table}: Record<string, string> = {{\n", 1)[1].split("\n};", 1)[0]
            return set(re.findall(r"^  (\w+): \"[^\"]+\",$", block, re.M))

        kinds = [KYC["individual"], KYC["business"], KYC["business"]["owners"]]
        fields = {item["id"] for kind in kinds for item in kind["fields"]}
        slots = {item["slot"] for kind in (*kinds, KYC["recovery"]) for item in kind.get("attachments", ())}
        self.assertTrue(fields and slots)
        self.assertEqual(fields - names("fields"), set())
        self.assertEqual(slots - names("slots"), set())
        review = json.loads((CONTRACTS / "kyc-review.json").read_text(encoding="utf-8"))
        groups = {part["id"] for kind in ("individual", "business") for part in review[kind]["sections"]}
        self.assertEqual(groups - names("sections"), set())

    def test_customer_and_staff_are_told_the_same_number_of_pages(self):
        root = CONTRACTS.parent
        limit = re.search(r'IntVar\(&j\.pages, "pages", (\d+),', (root / "backend/internal/adapters/pageimage/render/render.go").read_text(encoding="utf-8"))[1]
        staff = " ".join((root / "web/apps/ops/src/live/WalletCase.tsx").read_text(encoding="utf-8").split())
        self.assertIn(f"PDF 每份不超过 {limit} 页，此上限待业务确认", staff)
        for lang, text in (("zh-CN", f"PDF 不超过 {limit} 页"), ("en-US", f"no more than {limit} pages for a PDF")):
            self.assertIn(text, json.loads((CONTRACTS / f"i18n/{lang}.json").read_text(encoding="utf-8"))["kyc.papers.hint"])


if __name__ == "__main__":
    unittest.main()
