"""The engine gate checks every test before emitting a sanitized artifact."""
from contextlib import redirect_stdout
import hashlib
from io import StringIO
import json
import os
from pathlib import Path
from unittest import TestCase, mock

from scripts import ci_browser_results as gate


def report(engine):
    def case(name, title):
        result = {"status": "passed", "retry": 0, "errors": [], "stdout": ["local-only"]}
        test = {"projectId": engine, "projectName": engine, "expectedStatus": "passed",
                "status": "expected", "annotations": [], "results": [result]}
        return {"id": engine + name, "file": name, "title": title, "ok": True, "tests": [test]}

    project = {"name": engine, "id": engine, "retries": 0, "repeatEach": 1}
    runtime = {"name": engine, "__projectId": engine, "use": {"browserName": engine}}
    return {
        "errors": [],
        "stats": {"expected": 2, "unexpected": 0, "skipped": 0, "flaky": 0},
        "config": {"version": "1.66.0", "workers": 1, "forbidOnly": True,
                   "projects": [project], "filteredProjects": [runtime]},
        "suites": [{"specs": [case("b.spec.ts", "复查")],
                    "suites": [{"specs": [case("a.spec.ts", "提交")]}]}],
    }


class BrowserResults(TestCase):
    def setUp(self):
        rows = '[["a.spec.ts","提交"],["b.spec.ts","复查"]]'
        self.digest = hashlib.sha256(rows.encode()).hexdigest()
        patch = mock.patch.multiple(gate, EXPECTED=2, INVENTORY=self.digest)
        patch.start()
        self.addCleanup(patch.stop)

    def test_only_aggregates_leave_the_runner(self):
        for engine in ("firefox", "webkit"):
            with self.subTest(engine=engine), mock.patch.dict(os.environ, LPMM_E2E_BROWSER=engine):
                output = StringIO()
                with mock.patch.object(Path, "read_text", return_value=json.dumps(report(engine))), \
                        redirect_stdout(output):
                    gate.main()
                self.assertEqual(json.loads(output.getvalue()), {
                    "engine": engine, "passed": 2, "failed": 0, "skipped": 0, "retries": 0,
                    "lostPresses": 0, "workers": 1, "inventorySha256": self.digest,
                })

    def test_rejects_wrong_project_and_incomplete_or_malformed_reports_without_output(self):
        with mock.patch.dict(os.environ, LPMM_E2E_BROWSER="webkit"):
            for raw in ("local-only", "{}", "null", json.dumps(report("firefox"))):
                output = StringIO()
                with mock.patch.object(Path, "read_text", return_value=raw), redirect_stdout(output):
                    with self.assertRaisesRegex(SystemExit, "^Invalid or incomplete Playwright report$"):
                        gate.main()
                self.assertEqual(output.getvalue(), "")
        for engine in (None, "", "chromium"):
            with self.assertRaises(ValueError):
                gate.summary(report(engine or ""), engine)

    def test_counts_lost_presses_and_rejects_too_many(self):
        for engine, most in (("firefox", 5), ("webkit", 0)):
            data = report(engine)
            notes = [case["tests"][0]["annotations"] for case in gate.specs(data["suites"])]
            notes[0].append({"type": "issue"})
            for count in range(most + 1):
                self.assertEqual(gate.summary(data, engine)["lostPresses"], count)
                notes[count % 2].append({"type": "lost press"})
            with self.assertRaises(ValueError):
                gate.summary(data, engine)

    def test_rejects_mutations_even_when_aggregate_counts_still_pass(self):
        data = report("firefox")
        config = data["config"]
        project, = config["projects"]
        runtime, = config["filteredProjects"]
        case, other = gate.specs(data["suites"])
        test, = case["tests"]
        result, = test["results"]
        mutations = [
            (data, {"errors": ["local-only"], "suites": []}),
            (data["stats"], {"expected": 1, "unexpected": 1, "skipped": 1, "flaky": 1}),
            (config, {"version": "old", "workers": 2, "forbidOnly": False,
                      "projects": [project, project], "filteredProjects": [runtime, runtime]}),
            (runtime, {"name": "webkit", "__projectId": "webkit", "use": {"channel": "chrome"}}),
            (runtime["use"], {"browserName": "chromium", "channel": "chrome"}),
            (project, {"name": "", "id": "webkit", "retries": 1, "repeatEach": 2}),
            (case, {"id": other["id"], "ok": False, "title": "替换", "file": other["file"],
                    "tests": [test, test]}),
            (test, {"projectId": "webkit", "projectName": "", "status": "flaky",
                    "expectedStatus": "failed", "results": [result, result]}),
            (result, {"retry": 1, "status": "skipped", "errors": ["error"], "error": {}}),
        ]
        for row, changes in mutations:
            for key, value in changes.items():
                with self.subTest(key=key), mock.patch.dict(row, {key: value}):
                    with self.assertRaises(ValueError):
                        gate.summary(data, "firefox")
