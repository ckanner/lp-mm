"""Compare the saved XLSX with the tested MASTER view, without installing an Office library.

This checks the task crosswalk and formula wiring. It deliberately neither evaluates
formulas nor inspects credentials, real evidence or approval contents.
"""
import json
import posixpath
import re
import subprocess
import sys
import unicodedata
import xml.etree.ElementTree as ET
from datetime import date, datetime, timedelta, timezone
from pathlib import Path
from zipfile import ZipFile

ROOT = Path(__file__).resolve().parents[1] / "docs"
NS = "{http://schemas.openxmlformats.org/spreadsheetml/2006/main}"
RID = "{http://schemas.openxmlformats.org/officeDocument/2006/relationships}id"
BRANCH = {"T47": "F", "T48": "G", "T66": "H"}
ROLES = {
    "A": "交易研发", "B": "执行研发", "F": "前端", "A+B": "交易及执行",
    "B+A": "执行及交易", "F+A": "前端及交易", "F+B": "前端及执行",
    "A+F": "交易及前端", "F+A+B": "前端、交易及执行",
}


def check(condition, message):
    if not condition:
        raise ValueError(message)


class Formula(str):
    """Stored formula text. It is never a name, a date or a piece of evidence."""


def dependency_check(ref):
    return (f'IF(COUNTIFS(B8:B74,{ref})=1,INDEX(N8:N74,'
            f'MATCH({ref},B8:B74,0))="记录齐全",FALSE)')


def read_book(path):
    """Read the reference cells and stored formula text from the OOXML package."""
    def strings(node):
        return "".join(t.text or "" for t in node.iter(NS + "t"))

    sheets = {}
    with ZipFile(path) as archive:
        def xml(name):
            return ET.fromstring(archive.read(name))

        paths = {item.get("Id"): item.get("Target")
                 for item in xml("xl/_rels/workbook.xml.rels")}
        shared = [strings(node) for node in xml("xl/sharedStrings.xml")] if "xl/sharedStrings.xml" in archive.namelist() else []
        for item in xml("xl/workbook.xml").iter(NS + "sheet"):
            part = posixpath.normpath(posixpath.join("xl", paths[item.get(RID)])).lstrip("/")
            cells = sheets[item.get("name")] = {}
            for cell in xml(part).iter(NS + "c"):
                ref, kind = cell.get("r"), cell.get("t")
                # A repeated reference would silently hide one of the two values.
                check(ref not in cells, f"{part} {ref} 单元格引用重复")
                value = cell.findtext(NS + "v", "")
                formula = cell.find(NS + "f")
                check(kind != "e", f"{part} {ref} 存在计算错误")
                if formula is not None:
                    value = Formula((formula.text or "").replace("$", "").replace("'", ""))
                elif kind == "s":
                    value = shared[int(value)]
                elif kind == "inlineStr":
                    value = strings(cell)
                elif kind in (None, "n") and value:
                    value = float(value)
                cells[ref] = value
    return sheets


def verify(path):
    view = (ROOT / "engineering/ui/plan.html").read_text(encoding="utf-8")
    tasks = json.loads(view.split('<script id="plan-data" type="application/json">')[1].split("</script>")[0])
    book = read_book(path)
    rows = book["研发任务"]
    summary = book["项目总览"]
    keys = {rows.get(f"B{i}"): str(i) for i in range(8, 75)}
    check(len(tasks) == len(keys) == 67 and set(keys) == {t["id"] for t in tasks}, "任务数量或编号异常")
    check([summary[f"C{i}"] for i in (57, 58, 59)] == ["C43", "分批", "同批"]
          and "MATCH(C57,C58:C59,0)" in summary["D57"], "总览批次选择未关联 C43 或选项错位")
    for col in "EFGH":
        check(summary[col + "57"] == f"CHOOSE(D57,{col}58,{col}59)", f"批次联动公式 {col}57 不一致")
    for item in tasks:
        key = item["id"]
        row = keys[key]
        message = f"{key} 第 {row} 行"
        check(rows["D" + row] == item["name"] and rows["E" + row] == ROLES[item["lead"]], message + " 名称或分工不一致")
        check(rows["P" + row] == item["refs"], message + " 需求与用例不一致")
        details = rows["O" + row]
        for field in ("deliverable", "evidence", "preview"):
            check(item[field] in details, message + " 缺交付、测试或先行条件")
        if item["early"]:
            check("（" + "、".join(item["early"]) + "）" in details, message + " 先行任务不一致")
        limits = [float(x) for x in item["effort"].split("～")] if item["effort"] else [""]
        check([rows.get(col + row, "") for col in "GH"] == [limits[0], limits[-1]], message + " 工量不一致")
        gate = rows["N" + row]
        signatures = [f'B{row}<>"{key}"', f'I{row}<>"已验收"', f"TRIM(J{row})<>TRIM(L{row})",
                      f"COUNT(M{row})=1", f"M{row}>0", *(f"LEN(TRIM({c}{row}))>0" for c in "JKL")]
        check(all(test in gate for test in signatures),
              message + " 缺独立复核、证据或日期检查")
        fixed = re.findall(r'MATCH\("(T\d\d)"', gate)
        for parent in fixed:
            check(dependency_check(f'"{parent}"') in gate, message + f" 前置 {parent} 未核签收列")
        label = rows["F" + row]
        for i, case in enumerate(item["scenarios"]):
            needs = fixed.copy()
            if key in BRANCH:
                col = BRANCH[key]
                ref = f"项目总览!{col}57"
                branch = f'IF({ref}="—",TRUE,{dependency_check(ref)})'
                check(ref in label and branch in gate, message + " 批次公式不一致")
                extra = summary[f"{col}{58+i}"]
                if extra != "—":
                    needs.append(extra)
                check('"' + "、".join(fixed) + '"' in label, message + " 基础前置不一致")
            else:
                check(label == ("、".join(fixed) or "—"), message + " 前置显示与公式不一致")
            check(case["needs"] == needs, message + " 签收依赖与 MASTER 不一致")
            stage = rows["C" + row]
            if key in {"T65", "T66"}:
                check(stage == "项目总览!E57", message + " 批次阶段未联动")
                stage = summary[f"E{58+i}"]
            check(stage == case["stage"], message + " 阶段不一致")
    approvals = {
        "T58": ["B13"], "T64": ["C1"], "T43": ["C3"], "T44": ["C4"],
        "T46": ["D1", "D2"], "T47": ["D3"], "T48": ["A2", "D3", "D4"],
        "T49": ["D5"], "T66": ["A2", "D1", "D2", "D3", "D4"],
    }
    for key, codes in approvals.items():
        for code in codes:
            condition = f'COUNTIFS(甲方确认!B8:B35,"{code}",甲方确认!K8:K35,"记录齐全")=1'
            check(condition in rows["N" + keys[key]], f"{key} 缺 {code} 确认检查")
    required = {
        "T42": ["I22=12", "I26=17"], "T66": ["I28=12"],
        "T48": ['I29=IF(项目总览!C43="同批",109,97)', "I30=12", "E49=13", "I31=10"],
    }
    for key, parts in required.items():
        check(all(f"IF(项目总览!{x}," in rows["N" + keys[key]] for x in parts), key + " 缺少验收条件")
    verify_progress(rows, keys, tasks, summary["C43"])
    verify_operations(book, tasks, keys)
    verify_octoport(book, keys)
    print("通过　67 个主任务、21 个后台子项、16 例后台验收、两种批次及签收公式与计划一致。")
    print("通过　Octoport 融合 28 个切片、22 组 OW 验收与融合任务拆解、MASTER §7.1 一致。")


def verify_operations(book, tasks, parents):
    ops, summary, main = book["后台验收"], book["项目总览"], book["研发任务"]
    items = sorted((b for t in tasks for b in t.get("operations", [])), key=lambda b: b["id"])
    check(len(items) == 21, "后台子项数量")
    ids = {b["id"]: str(i) for i, b in enumerate(items, 8)}
    children = {}
    for key, col in (("J", "G"), ("K", "H")):
        span = f"{col}8:{col}22"
        check(all(part in ops[col + "5"] for part in [f"COUNT({span})=ROWS({span})",
              f"MIN({span})>0", f"SUM({span})"]), "后台工量缺失不得按零处理")
        check(f"SUM({key}40:{key}41)+后台验收!{col}5/C42" in summary[key+"42"], "总览后台预算错误")
    source = (ROOT / "engineering/05-验收用例.md").read_text(encoding="utf-8")
    cases = [list(map(str.strip, line.split("|")[1:-1]))
             for line in source.splitlines() if line.startswith("| OB")]
    check(len(cases) == 16, "后台验收数量")
    case_ids = {}

    def signed(row, code, state):
        formula = ops["Q"+row]
        required = [f'B{row}="{code}"', f'E{row}="{state}"', f'COUNT(P{row})=1', f'P{row}>0',
                    f'TRIM(M{row})<>TRIM(O{row})', *(f"LEN(TRIM({c}{row}))>0" for c in "MNO")]
        check(all(part in formula for part in required), code + " 后台复核人或凭据校验缺失")
        if ops.get("E"+row) == state:
            author, reviewer, date = (ops.get(c+row) for c in "MOP")
            check(independent(reviewer, author) and isinstance(date, float) and date > 0
                  and filled(ops.get("N"+row)), code + " 缺独立验收记录")
        return formula

    for n, (code, host, proof) in enumerate(cases, 33):
        row = case_ids[code] = str(n)
        check([ops[c+row] for c in "BCDF"] == [code, host, ops["D"+ids[host]], proof],
              code + " 后台验收说明错位")
        signed(row, code, "通过")
    for item in items:
        key = item["id"]
        row = ids[key]
        children.setdefault(item["parent"], []).append(row)
        fields = [item[k] for k in ("id", "parent", "stage", "state", "name")]
        fields += ["、".join(item["needs"]) or "—", item["owner"], item["refs"], item["evidence"]]
        check([ops[c+row] for c in "BCDEFIJKL"] == fields, key + " 与后台任务表不一致")
        days = [float(k) for k in item["days"].split("～")] if item["stage"] == "G2" else ["", ""]
        check([ops.get(c+row, "") for c in "GH"] == days, key + " 增量人日错误")
        needed = [ids[p] for p in item["needs"]] + [case_ids[p] for p in item["keys"] if p.startswith("OB")]
        formula = signed(row, key, "已复核")
        check(re.findall(r'Q(\d+)="记录齐全"', formula) == needed, key + " 后台前置或验收条件错位")
        if item["state"] == "已复核":
            check(all(ops["E"+i] in ("已复核", "通过") for i in needed), key + " 前置尚未复核")
    for parent, expected in children.items():
        row = parents[parent]
        check(re.findall(r'后台验收!Q(\d+)="记录齐全"', main["N"+row]) == expected, parent + " 缺后台签收")
        if main["I"+row] in ("待验收", "已验收"):
            check(all(ops["E"+r] == "已复核" for r in expected), parent + " 后台子项未核齐")


PLACEHOLDERS = {"未定", "暂无", "无", "同上", "tbd", "todo", "na", "n/a", "none", "null"}  # plus anything starting 待
NOT_ONE_NAME = re.compile(r"[()+/&,;·・•|\\\t\r\n]|\band\b", re.IGNORECASE)
# 和 and 与 also occur inside names (王和平), so only an evident conjunction is reported.
CONJOINED = re.compile(r"\s[和与]|[和与]\s|[A-Za-z][和与]|[和与][A-Za-z]|^[^和与]{2,}[和与][^和与]{2,}$")
# A table row led by an OC or OW number, with or without the optional leading pipe.
PLAN_ROW = re.compile(r"[\s>]*(?:\|[\s*`_~\[]*OC\d|[*`_~\[]*OC\d+(?:\.\d+)?(?:\]\([^)]*\))?[\s*`_~\]]*\|)")
FIRST_SIGNOFF = date(2026, 12, 1)
EXCEL_EPOCH = date(1899, 12, 30)


def normalized(value):
    if not isinstance(value, str) or isinstance(value, Formula):
        return ""
    return " ".join(unicodedata.normalize("NFKC", value).split()).casefold()


def filled(value):
    """Real text: not a formula, a placeholder or bare punctuation such as a dash."""
    text = normalized(value)
    return text not in PLACEHOLDERS and not text.startswith("待") and any(char.isalnum() for char in text)


def identity(name):
    """Whole names of a signature cell, several joined only by 「、」; empty when any is missing."""
    if not filled(name):
        return frozenset()
    names = [part.strip() for part in unicodedata.normalize("NFKC", name).strip().split("、")]
    if not all(map(filled, names)):
        return frozenset()
    for part in names:
        check(not NOT_ONE_NAME.search(part) and not CONJOINED.search(part),
              f"姓名格式错误 {name!r}：每个姓名单独填写，多人只用「、」分隔")
    return frozenset(" ".join(part.split()).casefold() for part in names)


def independent(reviewer, author):
    first, second = identity(reviewer), identity(author)
    return bool(first and second and not first & second)


def today_serial():
    # UTC+9 so that a sign-off dated today in Seoul or China is not treated as a future date.
    return (datetime.now(timezone(timedelta(hours=9))).date() - EXCEL_EPOCH).days


def signoff_date(value):
    """An Excel date serial from 2026-12-01 up to the end of today; a time of day is allowed."""
    return isinstance(value, float) and (FIRST_SIGNOFF - EXCEL_EPOCH).days <= value < today_serial() + 1


def octoport_plan():
    """scripts/octoport.mjs parses and validates docs/engineering/09 before exporting it."""
    script = ROOT.parent / "scripts/octoport.mjs"
    result = subprocess.run(["node", str(script), "--json"], capture_output=True, encoding="utf-8")
    check(result.returncode == 0, "融合任务拆解校验失败\n" + result.stderr)
    return json.loads(result.stdout)


def octoport_progress():
    source = (ROOT / "MASTER.md").read_text(encoding="utf-8")
    parts = source.split("### 7.1 Octoport 融合切片进度")
    check(len(parts) == 2, "MASTER 缺少唯一的 OC 进度表")
    lines = [line for line in re.split(r"\n#{1,3} ", parts[1])[0].splitlines() if line.startswith("|")]
    table = [[cell.strip() for cell in line.split("|")[1:-1]] for line in lines]
    header = ["编号", "里程碑", "本地开发", "独立评审", "合并", "首尔部署", "实施状态", "实施人", "证据索引", "说明"]
    check(table and table[0] == header, "OC 进度表表头不一致")
    rows = {}
    for fields in table[2:]:
        check(len(fields) == len(header) and all(fields) and fields[0] not in rows, "OC 进度记录不完整或重复")
        rows[fields[0]] = dict(zip(header, fields))
    # Indented, emphasised or detached rows must not slip past the table parser.
    listed = [line for line in source.splitlines() if PLAN_ROW.match(line)]
    check(len(listed) == len(rows), "OC 进度表之外或格式异常的 OC 行")
    return rows


def verify_octoport(book, parents):
    check("Octoport融合" in book, "执行表缺少 Octoport融合 工作表")
    sheet, main = book["Octoport融合"], book["研发任务"]
    check(not any(isinstance(value, Formula) for value in sheet.values()), "Octoport融合 页不接受公式单元格")
    plan, progress = octoport_plan(), octoport_progress()

    def index(prefix, items):
        found = [(value, ref[1:]) for ref, value in sheet.items()
                 if re.fullmatch(r"B\d+", ref) and re.match(prefix + r"\d", str(value).strip())]
        rows = dict(found)
        check(len(found) == len(rows) == len(items) and set(rows) == {item["id"] for item in items},
              prefix + " 编号缺失、多余或重复")
        return rows

    check([sheet.get(c + "5") for c in "BCDEFGHIJKLM"] == ["编号", "里程碑", "任务名", "主责", "人日下限",
          "人日上限", "前置", "状态", "实施人", "证据索引", "独立验收人", "验收日期"], "OC 工作表列错位")
    check([sheet.get(c + "36") for c in "BCDIJLM"] ==
          ["编号", "归属任务", "验收说明", "结论", "凭据", "复核人", "日期"], "OW 工作表列错位")
    slices = index("OC", plan["tasks"])
    cases = index("OW", plan["acceptance"])
    results = {key: sheet.get("I" + row) for key, row in cases.items()}
    check(set(progress) == set(slices), "MASTER OC 进度表编号缺失或多余")
    choices = {
        "本地开发": ("未开始", "开发中", "已完成"), "独立评审": ("未开始", "评审中", "已通过"),
        "合并": ("未合并", "已合并"), "首尔部署": ("未部署", "已部署"),
        "实施状态": ("待实施", "开发中", "待评审", "待验收", "已验收", "受阻"),
    }
    implementers = {}
    for task in plan["tasks"]:
        key = task["id"]
        row, record = slices[key], progress[key]
        check([sheet.get(c + row) for c in "CDE"] == [task["milestone"], task["name"], task["lead"]],
              key + " 里程碑、名称或主责与融合任务拆解不一致")
        check([sheet.get("F" + row), sheet.get("G" + row)] == task["days"], key + " 人日与融合任务拆解不一致")
        check(sheet.get("H" + row) == task["prerequisiteText"], key + " 前置与融合任务拆解不一致")
        check(record["里程碑"] == task["milestone"], key + " MASTER 里程碑不一致")
        for column, allowed in choices.items():
            check(record[column] in allowed, f"{key} 的{column}取值无效")
        state = record["实施状态"]
        owner, evidence = ("" if record[c] == "—" else record[c] for c in ("实施人", "证据索引"))
        # Office may omit blank cells on save. A missing cell is an empty one.
        check([sheet.get(c + row, "") for c in "IJK"] == [state, owner, evidence],
              key + " 状态、实施人或证据索引与 MASTER 不符")
        implementers[key] = identity(owner)
        signer, signed_on = sheet.get("L" + row, ""), sheet.get("M" + row, "")
        if state == "待实施":
            check([record[c] for c in ("本地开发", "独立评审", "合并", "首尔部署")] ==
                  ["未开始", "未开始", "未合并", "未部署"], key + " 已有进度却仍记待实施")
        else:
            check(identity(owner) and filled(evidence), key + " 缺实施人或证据索引")
        if record["独立评审"] == "已通过":
            check(record["本地开发"] == "已完成", key + " 评审通过但本地开发未完成")
        if record["合并"] == "已合并":
            check(record["独立评审"] == "已通过", key + " 未通过评审不得记已合并")
        if record["首尔部署"] == "已部署":
            check(record["合并"] == "已合并", key + " 未合并不得记已部署")
        if state in ("待评审", "待验收", "已验收"):
            check(record["本地开发"] == "已完成", key + " 本地开发未完成")
        if state in ("待验收", "已验收"):
            check(record["独立评审"] == "已通过", key + " 尚未通过独立评审")
            for parent in task["needs"]:
                check(progress.get(parent, {}).get("实施状态") == "已验收", f"{key} 的前置 {parent} 未验收")
            for parent in task["external"]:
                # P, C and D conditions have no signed state readable here, so acceptance stays blocked.
                check(parent in parents, f"{key} 的外部条件 {parent} 尚无可核验的签收登记")
                check(main.get("I" + parents[parent]) == "已验收", f"{key} 的前置 {parent} 未验收")
        if state != "已验收":
            # A signature left over from an earlier acceptance would otherwise cover the rework.
            check(signer == "" and signed_on == "", key + " 未验收状态不得保留验收人或日期，请人工清除")
        else:
            check(record["合并"] == "已合并", key + " 尚未合并不得验收")
            check(independent(signer, owner) and signoff_date(signed_on), key + " 缺独立验收人与日期")
            for item in plan["acceptance"]:
                if key in item["owners"]:
                    check(results[item["id"]] not in ("失败", "受阻"), f"{key} 归属的 {item['id']} 失败或受阻")
            if key in ("OC21", "OC22"):
                check(all(result == "通过" for result in results.values()), key + " 验收前 22 组 OW 须全部通过")

    milestones = {task["id"]: task["milestone"] for task in plan["tasks"]}
    for item in plan["acceptance"]:
        key = item["id"]
        row = cases[key]
        check([sheet.get("C" + row), sheet.get("D" + row)] == ["、".join(item["owners"]), item["description"]],
              key + " 归属任务或验收说明与融合任务拆解不一致")
        result = results[key]
        check(result in ("待验收", "通过", "受阻", "失败"), key + " 结论取值无效")
        if result == "待验收":
            check(sheet.get("L" + row, "") == "" and sheet.get("M" + row, "") == "",
                  key + " 结论待验收时不得保留复核人或日期，请人工清除")
        if result == "通过":
            # M5 owners (OC24 on OW22) follow later and do not hold back the M0～M4 conclusion.
            local = [owner for owner in item["owners"] if milestones[owner] != "M5"]
            for owner in local:
                check([progress[owner][c] for c in ("本地开发", "独立评审")] == ["已完成", "已通过"],
                      f"{key} 通过前 {owner} 须完成本地开发和独立评审")
            reviewer = identity(sheet.get("L" + row))
            authors = frozenset().union(*(implementers[owner] for owner in item["owners"]))
            check(filled(sheet.get("J" + row)) and reviewer and not reviewer & authors
                  and signoff_date(sheet.get("M" + row)), key + " 缺凭据、独立复核人或日期")


def verify_progress(rows, keys, tasks, batch):
    source = (ROOT / "MASTER.md").read_text(encoding="utf-8").split("## 7. 当前执行记录")[1]
    check(batch in ("同批", "分批"), "C43 必须选有效批次")
    deps = {task["id"]: task["scenarios"][int(batch == "同批")]["needs"] for task in tasks}
    states = ("待实施", "开发中", "待评审", "待验收", "已验收", "受阻")
    found = set()
    for line in source.splitlines():
        if not line.startswith("| T"):
            continue
        key, local, state, owner, evidence, detail = [s.strip() for s in line.split("|")[1:-1]]
        check(local in ("开发中", "待复核", "已复核", "受阻"), key + " 缺本地复核状态")
        check(key in keys and key not in found and state in states and owner and evidence and detail,
              key + " 进度记录不完整或重复")
        found.add(key)
        row = keys[key]
        check([rows.get(col + row) for col in "IJK"] == [state, owner, evidence],
              key + " 实施状态、负责人或证据索引与 MASTER 不符")
        if state in ("待验收", "已验收"):
            check(local == "已复核", key + " 尚未通过本地复核")
            for parent in deps[key]:
                check(rows["I" + keys[parent]] == "已验收", f"{key} 的前置 {parent} 未验收")
        if state == "已验收":
            signer, date = rows.get("L" + row), rows.get("M" + row)
            check(independent(signer, rows.get("J" + row)) and isinstance(date, float) and date > 0,
                  key + " 缺独立验收人与日期")
    for key in keys.keys() - found:
        check(rows.get("I" + keys[key]) == "待实施", key + " 实际进度未登记到 MASTER")


if __name__ == "__main__":
    if len(sys.argv) > 1:
        verify(Path(sys.argv[1]))
    else:
        files = list(ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx"))
        check(len(files) == 1, "请指定需要检查的执行表路径")
        verify(files[0])
