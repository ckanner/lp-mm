"""Compare the saved XLSX with the tested MASTER view, without installing an Office library.

This checks the task crosswalk and formula wiring. It deliberately neither evaluates
formulas nor inspects credentials, real evidence or approval contents.
"""
import json
import posixpath
import re
import sys
import xml.etree.ElementTree as ET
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
                value = cell.findtext(NS + "v", "")
                formula = cell.find(NS + "f")
                check(kind != "e", f"{part} {ref} 存在计算错误")
                if formula is not None:
                    value = (formula.text or "").replace("$", "").replace("'", "")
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
    print("通过　67 个主任务、21 个后台子项、16 例后台验收、两种批次及签收公式与计划一致。")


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
            check(identity(author) and identity(reviewer) and identity(author) != identity(reviewer)
                  and isinstance(date, float) and date > 0 and identity(ops.get("N"+row)),
                  code + " 缺独立验收记录")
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


def identity(name):
    return " ".join(name.split()).casefold() if isinstance(name, str) else ""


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
            check(identity(signer) and identity(signer) != identity(owner) and isinstance(date, float) and date > 0,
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
