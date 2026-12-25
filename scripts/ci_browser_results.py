"""Verify a complete T42 engine run and emit only a fixed set of aggregate fields."""
import hashlib
import json
import os
from pathlib import Path

REPORT = Path(__file__).resolve().parents[1] / "web/artifacts/browser/results.json"
# Update these together after reviewing additions, renames or removals.
EXPECTED = 365
# Firefox may lose the press of a click, see web/test/e2e/press.ts. More than this is news.
LOST_PRESSES = {"firefox": 5, "webkit": 0}
INVENTORY = "694faa70a18ae017a7272f7daee06fb9297fc6730ede6d9423846b0ad4f74b9c"


def require(row, **fields):
    for key, expected in fields.items():
        if type(row.get(key)) is not type(expected) or row[key] != expected:
            raise ValueError("browser report failed " + key)


def specs(suites):
    for suite in suites:
        yield from suite["specs"]
        yield from specs(suite.get("suites", []))


def inventory(cases):
    # Project IDs, paths to the checkout and line numbers differ across runs.
    names = sorted((case["file"], case["title"]) for case in cases)
    rows = json.dumps(names, ensure_ascii=False, separators=(",", ":"))
    return hashlib.sha256(rows.encode("utf-8")).hexdigest()


def summary(report, engine):
    if engine not in ("firefox", "webkit"):
        raise ValueError("expected a named browser project")
    require(report, errors=[])
    require(report["stats"], expected=EXPECTED, unexpected=0, skipped=0, flaky=0)
    require(report["config"], version="1.66.0", workers=1, forbidOnly=True)
    project, = report["config"]["projects"]
    require(project, name=engine, id=engine, retries=0, repeatEach=1)
    # The display name alone says nothing about which engine was selected.
    runtime, = report["config"]["filteredProjects"]
    require(runtime, name=engine, __projectId=engine)
    require(runtime["use"], browserName=engine)
    if "channel" in runtime["use"]:
        raise ValueError("named browser must use its pinned engine")
    cases = list(specs(report["suites"]))
    if len(cases) != EXPECTED or len({case["id"] for case in cases}) != EXPECTED:
        raise ValueError("wrong number of distinct browser cases")
    if inventory(cases) != INVENTORY:
        raise ValueError("browser case inventory changed")
    lost = 0
    for case in cases:
        require(case, ok=True)
        test, = case["tests"]
        require(test, projectId=engine, projectName=engine, expectedStatus="passed", status="expected")
        result, = test["results"]
        require(result, status="passed", retry=0, errors=[])
        if result.get("error") is not None:
            raise ValueError("browser case reported an error")
        lost += sum(note["type"] == "lost press" for note in test["annotations"])
    if lost > LOST_PRESSES[engine]:
        raise ValueError("too many lost presses")
    return {"engine": engine, "passed": EXPECTED, "failed": 0, "skipped": 0, "retries": 0,
            "lostPresses": lost, "workers": 1, "inventorySha256": INVENTORY}


def main():
    try:
        report = json.loads(REPORT.read_text(encoding="utf-8"))
        verified = summary(report, os.environ.get("LPMM_E2E_BROWSER"))
    except (OSError, ValueError, TypeError, KeyError, AttributeError):
        raise SystemExit("Invalid or incomplete Playwright report") from None
    print(json.dumps(verified, sort_keys=True))


if __name__ == "__main__":
    main()
