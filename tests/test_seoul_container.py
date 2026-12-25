"""The memory standard of the wallet and the CI step that enforces it. No Docker."""
from contextlib import nullcontext, redirect_stdout
import io
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import types
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "deploy/seoul"))
import check_container as check  # noqa: E402

WORKFLOWS = ROOT / ".github/workflows"
STEP = "Press native amd64 wallet images under the limits of the Nomad job"
COMMANDS = [
    'curl --fail --location --retry 3 -o "$RUNNER_TEMP/nomad.zip" https://releases.hashicorp.com/nomad/2.1.1/nomad_2.1.1_linux_amd64.zip',
    'echo "073084f7690fdaea756ff1eff8b669b25c3a6c17778f19ae0c47606973ed3f39  $RUNNER_TEMP/nomad.zip" | sha256sum -c -',
    'unzip -q "$RUNNER_TEMP/nomad.zip" nomad -d "$RUNNER_TEMP/nomad"',
    'PATH="$RUNNER_TEMP/nomad:$PATH" python3 -B deploy/seoul/check_nomad.py',
    "commit=$(git rev-parse HEAD)",
    """digest=$(sha256sum "$RUNNER_TEMP/first/SHA256SUMS" | cut -d' ' -f1)""",
    'if ! python3 -B deploy/docker/images.py "$RUNNER_TEMP/first" --commit "$commit" --digest "$digest" '
    '--arch amd64 --prefix lpmm-ci --smoke > "$RUNNER_TEMP/images.log" 2>&1; then',
    'echo "Image build or smoke test failed"',
    "exit 1",
    "fi",
    'PATH="$RUNNER_TEMP/nomad:$PATH" python3 -B deploy/seoul/check_container.py --native '
    '--backend "lpmm-ci-backend:$commit-amd64" --wallet "lpmm-ci-wallet:$commit-amd64"',
]

BLOCKS = """      - name: Build the Seoul database from the runbook, stop PostgreSQL under systemd and try the exit of the worker
        timeout-minutes: 25
        run: |
          python3 -B deploy/seoul/check_steps.py
          python3 -B deploy/seoul/check_stop.py --rounds 10
          python3 -B deploy/seoul/check_egress.py
          python3 -B deploy/seoul/check_firewall.py
"""


def enforced(text):
    """Raise unless every pull request runs the step and fails with it."""
    head, jobs = text.split("\njobs:\n")
    if head != ("name: LP-MM staging checks\non:\n  pull_request:\n  push:\n    branches: [main]\n"
                "permissions:\n  contents: read"):
        raise ValueError("trigger or permission")
    job = re.split(r"^  (?=\S)", jobs, flags=re.M)
    job = next(part for part in job if part.startswith("staging-release:\n"))
    if re.search(r"^ *(- )?[\"']?(if|continue-on-error|needs|strategy|permissions|shell|defaults|env)[\"']? *:", job, re.M):
        raise ValueError("can be switched off")
    lines = job.splitlines()
    if lines[1:4] != ["    runs-on: ubuntu-24.04", "    timeout-minutes: 45", "    steps:"]:
        raise ValueError("runner")
    if not all(re.fullmatch(r"\S+@[0-9a-f]{40}", name) for name in re.findall(r"uses: (\S+)", job)):
        raise ValueError("action not pinned")
    if job.count("\n" + BLOCKS + "      - name: " + STEP + "\n") != 1:
        raise ValueError("database blocks")
    step = job.split("      - name: " + STEP + "\n")
    if len(step) != 2 or "\n      - " in step[1]:
        raise ValueError("step missing or not last")
    head, body = step[1].split("        run: |\n")
    if head != "        timeout-minutes: 12\n":
        raise ValueError("unexpected option")
    if [" ".join(line.split()) for line in body.replace("\\\n", "").splitlines()] != [" ".join(c.split()) for c in COMMANDS]:
        raise ValueError("commands")


class TestStep(unittest.TestCase):
    def test_cannot_be_disabled(self):
        text = (WORKFLOWS / "staging.yml").read_text(encoding="utf-8")
        enforced(text)
        name = "      - name: " + STEP + "\n"
        job = "  staging-release:\n"
        for old, new in (
            (name, name + "        if: false\n"),
            (name, name + "        continue-on-error: true\n"),
            (name, name + "        shell: bash {0} || true\n"),
            (name, "      - if: github.ref == 'refs/heads/main'\n        name: " + STEP + "\n"),
            (job, job + "    if: false\n"),
            (job, job + "    continue-on-error: true\n"),
            (job, job + "    needs: staging-network\n"),
            ("  pull_request:\n", "  pull_request:\n    paths: [backend/**]\n"),
            ("  contents: read", "  contents: write"),
            ("sha256sum -c -\n          unzip -q \"$RUNNER_TEMP/nomad", "sha256sum -c - || true\n          unzip -q \"$RUNNER_TEMP/nomad"),
            ("073084f7", "073084f8"),
            ("            exit 1\n", ""),
            (" --native", ""),
            ("check_container.py --native", "check_container.py --memory 256,256 --native"),
            ('lpmm-ci-wallet:$commit-amd64"', 'lpmm-ci-wallet:$commit-amd64" || true'),
            ("actions/setup-node@249970729cb0ef3589644e2896645e5dc5ba9c38", "actions/setup-node@v6"),
            (name, "      - name: Something else\n"),
            ("          python3 -B deploy/seoul/check_steps.py", "          true || python3 -B deploy/seoul/check_steps.py"),
            ("          python3 -B deploy/seoul/check_stop.py --rounds 10\n", ""),
            ("check_stop.py --rounds 10", "check_stop.py --rounds 10 || true"),
            ("check_stop.py --rounds 10", "check_stop.py --rounds 1"),
            ("          python3 -B deploy/seoul/check_egress.py\n", ""),
            ("          python3 -B deploy/seoul/check_firewall.py\n", ""),
            ("check_egress.py\n", "check_egress.py || true\n"),
            ("deploy/seoul/check_nomad.py\n", "deploy/seoul/check_nomad.py || true\n"),
        ):
            with self.subTest(new=new):
                changed = text.replace(old, new)
                self.assertNotEqual(changed, text)
                with self.assertRaises(ValueError):
                    enforced(changed)

    def test_same_kyc_version(self):
        # The draft of the test customers names it. The node has no copy of the contract.
        self.assertEqual(check.SCHEMA, str(json.loads((ROOT / "contracts/kyc-fields.json").read_text(encoding="utf-8"))["version"]))

    def test_same_database_image(self):
        images = set(re.findall(r"image: (postgres:\S+)", (WORKFLOWS / "quality.yml").read_text(encoding="utf-8")))
        self.assertEqual(images, {check.POSTGRES})
        for image in (check.POSTGRES, check.NODE):
            self.assertRegex(image, r"^[a-z]+:[\w.-]+@sha256:[0-9a-f]{64}$")


class TestNode(unittest.TestCase):
    """The first release runs the script on the node, away from the repository."""

    def test_listed_files_are_enough(self):
        item = re.search(r"^- \[ \] 3\. .*$", (ROOT / "deploy/seoul/README.md").read_text(encoding="utf-8"), re.M)[0]
        listed = re.findall(r"`((?:deploy|scripts)/[^`]+)`", item)
        self.assertEqual(len(listed), 5)
        source = (ROOT / "deploy/seoul/check_container.py").read_text(encoding="utf-8")
        for folder, name in re.findall(r'(ROOT|SEOUL) / "([^"]+\.[a-zA-Z]+)"', source):
            self.assertIn(("deploy/seoul/" if folder == "SEOUL" else "") + name, listed)
        for left_out in (None, *listed):
            with self.subTest(left_out=left_out), tempfile.TemporaryDirectory() as directory:
                for name in listed:
                    if name != left_out:
                        target = Path(directory, name)
                        target.parent.mkdir(parents=True, exist_ok=True)
                        target.write_bytes((ROOT / name).read_bytes())
                done = subprocess.run([sys.executable, "-B", str(Path(directory, listed[0])), "--help"], capture_output=True, text=True)
                # The job is only read later, when Nomad renders it.
                self.assertEqual(done.returncode == 0, left_out in (None, "deploy/seoul/nomad/lpmm.nomad.hcl"), done.stderr[-300:])


class TestStandard(unittest.TestCase):
    def used(self, **changes):
        return {"limit": 112 * check.MIB, "swap": 0, "oom": 0, "oom_kill": 0, "fixed": 84 * check.MIB, **changes}

    def test_quarter_stays_free(self):
        # 84 of 112 MiB is exactly three quarters. One byte more is too much.
        check.judge("api", self.used(), 112)
        for label, changes in (
            ("超过限额的 75%", {"fixed": 84 * check.MIB + 1}),
            ("没有采样", {"fixed": 0}),
            ("内存不足", {"oom": 1}),
            ("内存不足", {"oom_kill": 1}),
            ("与作业不符", {"limit": 128 * check.MIB}),
            ("与作业不符", {"swap": 1}),
        ):
            with self.subTest(changes=changes), self.assertRaisesRegex(check.LocalError, label):
                check.judge("api", self.used(**changes), 112)

    def test_second_pass_takes_a_quarter_away(self):
        job = {"api": {"Resources": {"MemoryMB": 112}}, "site": {"Resources": {"MemoryMB": 112}}}
        less = check.reduced(job)
        self.assertEqual([less[k]["Resources"]["MemoryMB"] for k in less], [84, 84])
        self.assertEqual(job["api"]["Resources"]["MemoryMB"], 112)
        # Close to the limit is expected here. A kill or a wrong limit is not.
        used = self.used(limit=84 * check.MIB, fixed=80 * check.MIB)
        check.judge("api", used, 84, whole=False)
        for changes in ({"oom_kill": 1}, {"limit": 112 * check.MIB}):
            with self.subTest(changes=changes), self.assertRaises(check.LocalError):
                check.judge("api", {**used, **changes}, 84, whole=False)

    def test_private_output_stays_out(self):
        self.assertFalse(check.DETAILS)
        self.assertEqual(check.detail("container log"), "")


SOURCE = ROOT / "deploy/seoul/check_container.py"
ROUNDS = [(limit, target, count) for limit, counts in ((112, (0, 10, 20, 40)), (84, (10, 20, 40)))
          for target in ("site", "api") for count in counts]


def load(text):
    module = types.ModuleType("check_container_copy")
    module.__file__ = str(SOURCE)
    exec(compile(text, str(SOURCE), "exec"), module.__dict__)  # our own file, or one line of it changed
    return module


def drive(module, broken=None, spoil=None):
    """Run main with a measurement we made up. Return the rounds and the output."""
    seen = []

    def measure(tasks, _volumes, _platform, target, count, _seconds):
        limit = tasks["api"]["Resources"]["MemoryMB"]
        assert tasks["site"]["Resources"]["MemoryMB"] == limit
        seen.append((limit, target, count))
        used = {"peak": limit * module.MIB, "limit": limit * module.MIB, "swap": 0, "max": 9, "oom": 0, "oom_kill": 0,
                "fixed": 60 * module.MIB}
        load = {"read": count, "refused": count, "closed": 0, "slowest": 1, "wrong": []}
        final = {name: dict(used) for name in (("api", "site") if target == "site" else ("api",))}
        if len(seen) - 1 == broken:
            spoil(load, final)
        return load, final, True

    tasks = {name: {"Resources": {"MemoryMB": 112}, "Env": {}} for name in ("api", "site")}
    out = io.StringIO()
    with patch.multiple(module, measure=measure, job=lambda images: tasks, cluster=lambda *_: nullcontext({}),
                        docker=lambda *_: "amd64"), \
            patch.object(module.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)), \
            patch.object(module.os, "umask"), \
            patch.object(sys, "argv", ["check", "--native", "--backend", "b", "--wallet", "w"]), redirect_stdout(out):
        error = None
        try:
            module.main()
        except module.LocalError as raised:
            error = raised
    return seen, out.getvalue(), error


def spoiled(module):
    """Everything one round can do wrong, on any container that took part."""
    def ended(_load, _final):
        raise module.LocalError("已退出")

    def change(name, key, value):
        def apply(_load, final):
            final[name][key] = value
        return apply

    def request(key, value):
        def apply(load, _final):
            load[key] = value
        return apply

    for index, (limit, target, count) in enumerate(ROUNDS):
        yield index, ended
        for name in ("api", "site") if target == "site" else ("api",):
            yield index, change(name, "oom_kill", 1)
            yield index, change(name, "limit", 256 * module.MIB)
            yield index, change(name, "fixed", 0)
            if limit == 112:
                yield index, change(name, "fixed", 84 * module.MIB + 1)
        if limit == 112:
            yield index, request("wrong", [200])
        if count:
            yield index, request("read", 0)


def complete(module):
    """Raise unless main runs every round, judges each of them and stops at the first bad one."""
    seen, text, error = drive(module)
    if error or seen != ROUNDS or "通过" not in text:
        raise AssertionError("轮次不全或正常结果未通过")
    for index, spoil in spoiled(module):
        seen, text, error = drive(module, index, spoil)
        if error is None or "通过" in text or seen != ROUNDS[:index + 1]:
            raise AssertionError(f"第 {index + 1} 轮失败未使检查失败")


class TestMain(unittest.TestCase):
    def test_every_round_counts(self):
        complete(load(SOURCE.read_text(encoding="utf-8")))

    def test_weaker_versions_are_noticed(self):
        text = SOURCE.read_text(encoding="utf-8")
        judge = 'judge(name, c, limits[name]["Resources"]["MemoryMB"], whole)'
        measure = "seen, final, cold = measure(limits, volumes, platform, target, count, args.seconds)"
        loop = "for whole, limits in ((True, tasks), (False, reduced(tasks))):"
        counts = "for count in (0, 10, 20, 40) if whole else (10, 20, 40):"
        for old, new in (
            # No judgement, for all or for some.
            (judge, "pass"),
            (judge, "whole and " + judge),
            (judge, judge.replace("whole)", "False)")),
            (judge, 'name == "api" and ' + judge),
            # No second pass, or one with the full limits.
            (loop, "for whole, limits in ((True, tasks),):"),
            (loop, "for whole, limits in ((False, reduced(tasks)),):"),
            (loop, loop.replace("reduced(tasks)", "tasks")),
            # Fewer rounds.
            (counts, "for count in (0, 10, 20) if whole else (10, 20, 40):"),
            (counts, "for count in (0, 10, 20, 40) if whole else (10, 20):"),
            (counts, "for count in (0, 10):"),
            ('for target in ("site", "api"):', 'for target in ("site",):'),
            # A failure that is swallowed, at once or until the next round.
            (judge, "\n                            try: " + judge + "\n                            except LocalError: pass"),
            (measure, "\n                        try: " + measure + "\n                        except LocalError: continue"),
            (judge, "\n                            try: " + judge + "\n                            except LocalError as e: print(e); break"),
            ('require(not whole or not seen["wrong"]', 'require(True or not seen["wrong"]'),
            ('require(not count or seen["read"]', 'require(True or seen["read"]'),
        ):
            with self.subTest(new=new.strip()):
                self.assertEqual(text.count(old), 1)
                module = load(text.replace(old, new))
                with self.assertRaises(AssertionError):
                    complete(module)

    def test_failure_reaches_the_exit_code(self):
        # Without docker on the path nothing can be measured.
        done = subprocess.run([sys.executable, "-B", SOURCE, "--backend", "b", "--wallet", "w"], env={"PATH": ""},
                              capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 1)
        self.assertIn("失败", done.stderr)
        self.assertNotIn("通过", done.stdout)


if __name__ == "__main__":
    unittest.main()
