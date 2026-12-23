"""Self-consistency of the shared KYC field matrix. Says nothing about legal sufficiency."""
from copy import deepcopy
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
RULE_PARTS = {"each", "atLeastOne", "none"}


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
            if len(parts) != 1 or rule.keys() - parts - {"id", "when"}:
                found.append(f"{label} 结构无效")
                continue
            if "when" in rule:
                condition(label, rule["when"], business)
            predicate(label, rule[parts.pop()], fields)

    for name, kind in kyc["types"].items():
        if "pattern" in kind:
            try:
                re.compile(kind["pattern"])
            except re.error:
                found.append(f"{name} 正则无法编译")
        if "algorithm" in kind and kind["algorithm"] not in ALGORITHMS:
            found.append(f"{name} 算法名未知")
    found.extend(f"{name} 缺少共享校验" for name in TYPED
                 if not {"pattern", "algorithm"} & kyc["types"][name].keys())

    owners = kyc["business"]["owners"]
    ownership_rules(owners)
    # An owner by shares declares at least the threshold; anyone else declares no percentage.
    share = {"id": "ownershipPercent", "each": {"any": [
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
            "混用": lambda k: k["recovery"]["attachments"].append({"slot": "passport", "required": True}),
        }
        for message, break_it in defects.items():
            with self.subTest(message):
                broken = deepcopy(KYC)
                break_it(broken)
                self.assertIn(message, "\n".join(problems(broken)))


if __name__ == "__main__":
    unittest.main()
