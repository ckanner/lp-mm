#!/usr/bin/env python3
"""Keep 实施状态、实施人、证据索引 of the Octoport融合 sheet in step with MASTER §7.1.

The default only reports drift (exit 1). --update rewrites just those cells of that one
worksheet part; signer, date and OW conclusion cells are never written automatically.
"""
import argparse
import os
import posixpath
import re
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path
from xml.sax.saxutils import escape
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tests"))
import check_tracker as tracker  # noqa: E402  the reader and MASTER parser are shared with the checker

SHEET = "Octoport融合"
COLUMNS = (("I", "实施状态"), ("J", "实施人"), ("K", "证据索引"))


def drift(path, progress):
    """Return (cell reference, stored value, MASTER value) for every cell that differs."""
    sheet = tracker.read_book(path).get(SHEET)
    tracker.check(sheet is not None, "执行表缺少 Octoport融合 工作表")
    found = [(str(value).strip(), ref[1:]) for ref, value in sheet.items()
             if re.fullmatch(r"B\d+", ref) and re.match(r"OC\d", str(value).strip())]
    rows = dict(found)
    tracker.check(len(found) == len(rows) and set(rows) == set(progress), "执行表与 MASTER 的 OC 编号不一致")
    stale = [key for key, record in progress.items() if stale_signature(sheet, rows[key], record)]
    tracker.check(not stale, "、".join(stale) + " 的验收人或日期与执行表中的状态、实施人不对应。"
                  "若是返工前的旧签名，请人工清除；若是新签名，请先同步状态再签字。工具不会自动清除")
    changes = []
    for key, record in progress.items():
        for column, name in COLUMNS:
            wanted = "" if record[name] == "—" else record[name]
            ref = column + rows[key]
            stored = sheet.get(ref, "")  # a blank cell may be omitted when the workbook is saved
            if stored != wanted or isinstance(stored, tracker.Formula):
                changes.append((ref, stored, wanted))
    return changes


def stale_signature(sheet, row, record):
    """A signature only belongs to a slice that is 已验收, on both sides, with the same implementer."""
    if sheet.get("L" + row, "") == "" and sheet.get("M" + row, "") == "":
        return False
    return not (sheet.get("I" + row) == record["实施状态"] == "已验收" and sheet.get("J" + row) == record["实施人"])


def sheet_part(archive):
    paths = {item.get("Id"): item.get("Target") for item in ET.fromstring(archive.read("xl/_rels/workbook.xml.rels"))}
    for item in ET.fromstring(archive.read("xl/workbook.xml")).iter(tracker.NS + "sheet"):
        if item.get("name") == SHEET:
            return posixpath.normpath(posixpath.join("xl", paths[item.get(tracker.RID)])).lstrip("/")
    raise ValueError("执行表缺少 Octoport融合 工作表")


def replace_cell(xml, ref, value):
    pattern = re.compile(rf'<(?P<p>(?:\w+:)?)c r="{ref}"(?P<attrs>[^>]*?)(?:/>|>.*?</(?P=p)c>)', re.DOTALL)

    def cell(match):
        prefix = match["p"]
        style = re.search(r'\ss="\d+"', match["attrs"])
        head = f'<{prefix}c r="{ref}"{style[0] if style else ""}'
        if not value:
            return head + " />"
        return f'{head} t="inlineStr"><{prefix}is><{prefix}t>{escape(value)}</{prefix}t></{prefix}is></{prefix}c>'

    result, count = pattern.subn(cell, xml)
    if count == 0:
        return insert_cell(xml, ref, value)
    tracker.check(count == 1, "工作表中找不到唯一的单元格 " + ref)
    return result


def insert_cell(xml, ref, value):
    """Office may drop an empty cell on save. Put it back in column order inside its own row."""
    column, number = ref[0], ref[1:]
    rows = list(re.finditer(rf'<(?P<p>(?:\w+:)?)row\b(?=[^>]*\sr="{number}")[^>]*(?<!/)>(?P<cells>.*?)</(?P=p)row>', xml, re.DOTALL))
    tracker.check(len(rows) == 1, f"工作表中找不到唯一的单元格 {ref}，第 {number} 行缺失或重复")
    row = rows[0]
    prefix = row["p"]
    # Another spelling of the same reference means an unsupported layout, never a second cell.
    tracker.check(not re.search(rf'\br=["\']{ref}["\']', row["cells"]), "工作表中找不到唯一的单元格 " + ref)
    if not value:
        return xml
    later = [cell.start() for cell in re.finditer(rf'<{prefix}c\b[^>]*?\sr="([A-Z]+)\d+"', row["cells"])
             if (len(cell[1]), cell[1]) > (1, column)]
    at = row.start("cells") + (later[0] if later else len(row["cells"]))
    text = f'<{prefix}c r="{ref}" t="inlineStr"><{prefix}is><{prefix}t>{escape(value)}</{prefix}t></{prefix}is></{prefix}c>'
    return xml[:at] + text + xml[at:]


def write_changes(path, changes):
    """Copy every other part unchanged and swap the file only once it is complete."""
    handle, temporary = tempfile.mkstemp(suffix=".xlsx", dir=path.parent)
    os.close(handle)
    try:
        with ZipFile(path) as source, ZipFile(temporary, "w") as target:
            part = sheet_part(source)
            for info in source.infolist():
                data = source.read(info.filename)
                if info.filename == part:
                    xml = data.decode("utf-8")
                    for ref, _, value in changes:
                        xml = replace_cell(xml, ref, value)
                    ET.fromstring(xml.encode("utf-8"))
                    data = xml.encode("utf-8")
                target.writestr(info, data)
        os.chmod(temporary, path.stat().st_mode)
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("book", nargs="?", type=Path, help="执行表路径，默认仓库内的执行表")
    parser.add_argument("--update", action="store_true", help="按 MASTER §7.1 改写状态、实施人和证据索引")
    args = parser.parse_args(argv)
    try:
        path = args.book
        if path is None:
            path, = tracker.ROOT.glob("outputs/*/LP-MM-研发与验收.xlsx")
        path = path.resolve()  # rewrite the target of a symlink, never the link itself
        changes = drift(path, tracker.octoport_progress())
        for ref, stored, wanted in changes:
            print(f"{ref}: 执行表 {str(stored)!r} → MASTER {wanted!r}")
        if changes and args.update:
            write_changes(path, changes)
            print(f"已同步 {len(changes)} 个单元格。")
        elif changes:
            print("发现漂移，确认后执行 python3 scripts/octoport_sheet.py --update。")
            return 1
        else:
            print("执行表与 MASTER §7.1 一致。")
        return 0
    except Exception as error:  # exit 1 means drift only; every failure is 2
        print(f"{type(error).__name__}: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
