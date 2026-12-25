"""The memory standard of the wallet and the CI step that enforces it. No Docker."""
from contextlib import nullcontext, redirect_stdout
import io
import ipaddress
import json
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import types
import unittest
from unittest.mock import MagicMock, patch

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
    # First whether the wallet API can do with what the job gives it. The other one takes the same limits.
    'PATH="$RUNNER_TEMP/nomad:$PATH" python3 -B deploy/seoul/check_container.py --native --accounts --api-memory job --subnet 172.28.25.0/24 '
    '--backend "lpmm-ci-backend:$commit-amd64" --wallet "lpmm-ci-wallet:$commit-amd64"',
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
    if head != "        timeout-minutes: 15\n":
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
            (" --accounts", ""),
            (" --api-memory job", ""),
            (" --api-memory job", " --api-memory 128"),
            (" --api-memory job", " --api-memory job --api-memory 256"),
            ("timeout-minutes: 15", "timeout-minutes: 12"),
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


MIXTURES = [(whole, count, logins) for whole in (True, False) for count, logins in ((40, 40), (20, 20), (10, 10), (0, 40))]


def sign(module, need, *options, spoil=None, given=112):
    """Run main with --accounts on an API that holds from so many MiB on, in a job that gives it so many. Return the rounds, the jobs, the output and the error."""
    seen, jobs = [], []

    def measure(tasks, _volumes, _platform, target, count, _seconds, logins):
        assert target == "api"
        limit = tasks["api"]["Resources"]["MemoryMB"]
        seen.append((limit, count, logins))
        load = {"read": count, "refused": count, "closed": 0, "slowest": 1, "judged": 9, "busy": logins, "wrong": []}
        used = {"peak": limit * module.MIB, "limit": limit * module.MIB, "swap": 0, "max": 9, "oom": 0, "oom_kill": 0,
                "fixed": min(need * 3 // 4, limit) * module.MIB}
        if spoil:
            spoil(len(seen) - 1, load, used)
        return load, {"api": used}, True

    def job(_images):
        jobs.append((module.DATABASE, module.STORE, module.LOADER))
        return {name: {"Resources": {"MemoryMB": given}, "Env": {}} for name in ("api", "site")}

    out, error = io.StringIO(), None
    with patch.multiple(module, measure=measure, job=job, cluster=lambda *_: nullcontext({}), docker=lambda *_: "amd64"), \
            patch.object(module.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)), patch.object(module.os, "umask"), \
            patch.object(sys, "argv", ["check", "--native", "--backend", "b", "--wallet", "w", "--accounts", *options]), redirect_stdout(out):
        try:
            module.main()
        except module.LocalError as raised:
            error = raised
    return seen, jobs, out.getvalue(), error


def signing_holds(module):
    """Raise unless main finds the smallest limit that holds, after every round, and excuses nothing but a lack of memory."""
    def rounds(limit):
        return [(limit if whole else limit * 3 // 4, count, logins) for whole, count, logins in MIXTURES]

    def expect(value, message):
        if not value:
            raise AssertionError(message)

    for need, limit in ((60, 112), (112, 112), (120, 128), (256, 256)):
        seen, jobs, text, error = sign(module, need, "--subnet", "172.28.25.0/24")
        failed = [(n, 40, 40) for n in range(112, limit, 16)]
        expect(error is None and seen == failed + rounds(limit) and f"通过　启用钱包配置时 API 限额 {limit} MiB 够用" in text, "建议值不符")
        expect(jobs == [("172.28.25.11", "172.28.25.41", "172.28.25.42")], "没有按临时网段测量")
    _, _, text, error = sign(module, 260)
    expect(isinstance(error, module.Short) and "通过" not in text, "全部不够时没有失败")
    seen, _, text, error = sign(module, 128, "--api-memory", "112")
    expect(isinstance(error, module.Short) and "通过" not in text and seen == [(112, 40, 40)], "指定的限额不够时没有失败")
    seen, _, _, error = sign(module, 128, "--api-memory", "128")
    expect(error is None and seen == rounds(128), "指定的限额够用时没有通过")

    # The limit of the job itself, whatever that is. No larger one is tried.
    for need, given in ((112, 112), (128, 112), (128, 128), (144, 128)):
        seen, _, text, error = sign(module, need, "--api-memory", "job", given=given)
        if need <= given:
            expect(error is None and seen == rounds(given), "作业的限额够用时没有通过")
        else:
            expect(isinstance(error, module.Short) and "通过" not in text and seen == [(given, 40, 40)], "作业的限额不够时没有失败")

    # In every round: a kill is a lack of memory. What the program does wrong never is, and ends the check.
    for index, (whole, count, logins) in enumerate(MIXTURES):
        def short(at, _load, used, index=index):
            if at == index:
                used["oom_kill"] = 1
        seen, _, _, error = sign(module, 60, spoil=short)
        expect(error is None and seen == rounds(112)[:index + 1] + rounds(128), "内存不足没有换下一个限额")
        faults = [("judged", 0)] + [("wrong", ["customer 500"])] * whole + [("busy", 0)] * (logins == 40) + [("read", 0)] * (count > 0)
        for key, value in faults:
            def fault(at, load, _used, index=index, key=key, value=value):
                if at == index:
                    load[key] = value
            seen, _, text, error = sign(module, 60, spoil=fault)
            expect(error is not None and not isinstance(error, module.Short) and "通过" not in text and seen == rounds(112)[:index + 1],
                   "应答或并发上限异常没有使检查失败")


# Stands in for the network of the load script: every request is written down and answered at once.
OFFLINE = r"""
const until = Date.now() + 40, asked = [], readFileSync = () => "[]", sleep = ms => new Promise(done => setTimeout(done, ms));
const request = (options, answer) => ({on() { return this; }, end(text) {
  if (options.path.endsWith("/login")) asked.push([JSON.parse(text).email, options.headers["x-lpmm-client-ip"]]);
  setImmediate(() => {
    const parts = {data: '{"code":"INVALID_CREDENTIALS"}'}, res = {statusCode: 401, headers: {}, on(name, take) { setImmediate(() => name === "error" || take(parts[name])); return this; }};
    answer(res);
  });
}});
"""


def strangers_differ(module):
    """Raise if two attempts of a run share an address, or a network that the program counts together."""
    volumes, started = {"site": "v", "api": "v"}, []
    tasks = {"api": {"local": "b", "Config": {"ipv4_address": "172.28.24.21", "args": ["--wallet", "172.28.24.21:8082"]}},
             "site": {"local": "w", "Config": {"ipv4_address": "172.28.24.31"}, "Env": {"LPMM_SITE_ORIGIN": "https://wallet.localhost:15175"}}}
    seen = json.dumps({"wrong": [], "late": []}).encode()

    class Popen:
        returncode = 0

        def __init__(self, args, **_):
            self.sampler = module.SAMPLER in args
            if not self.sampler:
                started.append(args[args.index("-e") + 1:])

        def communicate(self, timeout):
            return (b"api 1\n" if self.sampler else seen), b""

        def __enter__(self):
            return self

        def __exit__(self, *_):
            return None

    with patch.multiple(module, docker=lambda *a, **_: "true false" if a[0] == "inspect" else "", evict=lambda *_: True, start=lambda *_: None,
                        folder=lambda _: "/cgroup", counters=lambda _: {}), \
            patch.object(module.subprocess, "Popen", Popen), patch.object(module.subprocess, "run"):
        for _ in range(9):
            module.measure(tasks, volumes, "linux/amd64", "api", 10, 6, 4)
    emails, networks = set(), set()
    for script, *args in started:
        script = re.sub(r"(?m)^(?:import .*|const until = .*)$", "", script).replace("console.log(JSON.stringify(seen))", "console.log(JSON.stringify(asked))")
        # Node takes the arguments in the same places. No attachments here.
        args[2] = "0"
        done = subprocess.run(["node", "--input-type=module", "-e", OFFLINE + script, *args], capture_output=True, text=True, timeout=20)
        if done.returncode:
            raise ValueError(done.stderr[-500:])
        for email, source in json.loads(done.stdout):
            network = str(ipaddress.ip_network(source + "/48", strict=False))
            if email in emails or network in networks:
                raise AssertionError("登录的邮箱或来源重复 " + email)
            emails.add(email)
            networks.add(network)
    if len(emails) < 9 * 4:
        raise AssertionError("没有登录")


# Ends or keeps a connection in one way each. The attachment is read, so that its sender comes to the end.
UNKIND = r"""
import {createServer} from "node:tls";
import {createServer as plain} from "node:net";
import {readFileSync} from "node:fs";
const [folder, manner] = process.argv.slice(1);
const says = {mute: "", half: "HTTP/1.1 401 X\r\ncontent-length: 9\r\n\r\nabc", upgrade: "HTTP/1.1 101 X\r\nconnection: upgrade\r\nupgrade: x\r\n\r\n"};
const talk = socket => socket.on("error", () => {}).once("data", () => manner === "ends" ? socket.end() : says[manner] && socket.write(says[manner])).resume();
const server = manner === "deaf" ? plain(socket => socket.on("error", () => {}).resume()) : createServer({key: readFileSync(folder + "/key"), cert: readFileSync(folder + "/ca")}, talk);
server.listen(0, "127.0.0.1", () => console.log(server.address().port));
"""
CLIENTS = {"附件": 2, "普通请求": 1, "登录": 2}


def pressed(module, manner):
    """What the load script says about a server that behaves in one way. The times are shorter, nothing else."""
    script = module.LOAD.replace('{"附件": 35000, "普通请求": 15000, "登录": 15000}', '{"附件": 900, "普通请求": 600, "登录": 600}')
    assert script != module.LOAD
    with tempfile.TemporaryDirectory() as folder:
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=check", "-addext",
                        "subjectAltName=DNS:wallet.localhost", "-keyout", "key", "-out", "ca"], cwd=folder, check=True, capture_output=True)
        Path(folder, "customers").write_text("[{}]")
        with subprocess.Popen(["node", "--input-type=module", "-e", UNKIND, folder, manner], stdout=subprocess.PIPE, text=True) as server:
            try:
                done = subprocess.run(["node", "--input-type=module", "-e", script.replace("/srv/lpmm/", folder + "/"),
                                       "127.0.0.1:" + server.stdout.readline().strip(), "https://wallet.localhost:15175", "2", "1.5", "2", "1"],
                                      capture_output=True, text=True, timeout=12)
            except subprocess.TimeoutExpired:
                raise AssertionError("负载脚本没有自己结束") from None
            finally:
                server.kill()
    if done.returncode:
        raise ValueError(done.stderr[-500:])
    return json.loads(done.stdout)


def requests_end(module):
    """Raise unless every request that gets no whole answer is counted as late, once for each client and by what it waited for."""
    for manner, at in (("deaf", "等待握手"), ("mute", "已发完，等待应答"), ("half", "等待应答读完")):
        seen = pressed(module, manner)
        if sorted(seen["late"]) != sorted(f"{kind} {at}" for kind, n in CLIENTS.items() for _ in range(n)):
            raise AssertionError(f"{manner} 的超时没有如实计入 {seen}")
        if any(seen[key] for key in ("read", "refused", "closed", "judged", "busy", "wrong")):
            raise AssertionError("超时又算成了别的结果")
    # A connection that is over is no timeout, whatever ended it.
    for manner in ("ends", "upgrade"):
        seen = pressed(module, manner)
        if seen["late"] or not seen["closed"] or seen["read"]:
            raise AssertionError(f"{manner} 被当成超时 {seen}")


def setup_ends(module):
    """Raise unless the program that signs the customers up stops at the first request that gets no answer, and names it."""
    script = module.CUSTOMERS.replace("}, 15000);", "}, 600);")
    assert script != module.CUSTOMERS
    with tempfile.TemporaryDirectory() as folder, socket.create_server(("127.0.0.1", 0)) as deaf:
        Path(folder, "ca").write_text("")
        address = f"127.0.0.1:{deaf.getsockname()[1]}"
        try:
            done = subprocess.run(["node", "--input-type=module", "-e", script.replace("/srv/lpmm/", folder + "/"), address,
                                   "https://wallet.localhost:15175", address, "3"], capture_output=True, text=True, timeout=5)
        except subprocess.TimeoutExpired:
            raise AssertionError("准备客户的脚本没有结束") from None
    # The line of the step stands before the request, for whoever stops the script instead.
    if done.returncode == 0 or "超时 GET /wallet/v1/session" not in done.stderr or done.stderr.splitlines()[:1] != ["第 1 位 GET /wallet/v1/session"]:
        raise AssertionError(done.stderr[-300:])


LATE = ["附件 已发完，等待应答", "附件 已发完，等待应答", "登录 等待握手"]
COUNTERS = f"peak {84 << 20}\nlimit {84 << 20}\nswap 0\nlow 0\nhigh 0\nmax 122\noom 0\noom_kill 0"
STRAIN = "pressure some avg10=31.00 avg60=9.00 avg300=2.00 total=99\npgmajfault 77\nworkingset_refault_file 88"


def measured(module, answers, killed="false", deaf=False):
    """Run one measurement whose load programs answer like this. Return how many ran and the error.

    Once a load program is late, docker may stop answering as well. Nothing may then wait for long."""
    tasks = {"api": {"local": "b", "Config": {"ipv4_address": "172.28.24.21", "args": ["--wallet", "172.28.24.21:8082"]}, "Resources": {"MemoryMB": 84}},
             "site": {"local": "w", "Config": {"ipv4_address": "172.28.24.31"}, "Env": {"LPMM_SITE_ORIGIN": "https://wallet.localhost:15175"}}}
    left, ran, over = iter(answers), [], []

    class Popen:
        returncode = 0

        def __init__(self, args, **_):
            self.sampler, self.ended = module.SAMPLER in args, False

        def communicate(self, timeout):
            if self.sampler:
                self.ended = True
                return b"api 1\n", b""
            ran.append(timeout)
            late = next(left)
            if late != []:
                over.append(True)
            if late is None:
                raise subprocess.TimeoutExpired("docker", timeout)
            return json.dumps({"wrong": [], "late": late}).encode(), b""

        def kill(self):
            self.ended = True

        def __enter__(self):
            return self

        def __exit__(self, *_):
            if not self.ended:
                raise AssertionError("还在等采样程序")

    def docker(*args, timeout=300):
        if over and timeout != module.GLANCE:
            raise AssertionError(f"取现场的 docker {args[0]} 没有短时限")
        if over and deaf:
            raise module.LocalError(f"docker {args[0]} 超过 {timeout} 秒没有结束")
        if module.ACTIVITY in args:
            return "active/Lock/tuple=3"
        if args[0] != "inspect":
            return "/cgroup" if "for f in" in args[-1] else COUNTERS if "memory.peak" in args[-1] else STRAIN if "memory.pressure" in args[-1] else ""
        return {"{{.State.Running}} {{.State.OOMKilled}}": "true " + killed, "{{.State.OOMKilled}}": killed}.get(args[2], "running 0 " + killed)

    def run(args, timeout=None, **_):
        if over and timeout is None:
            raise AssertionError(f"{args[1]} 没有时限")
        if over and deaf:
            raise subprocess.TimeoutExpired(args, timeout)
        return subprocess.CompletedProcess(args, 0, b"private log", b"")

    with patch.multiple(module, docker=docker, evict=lambda *_: True, start=lambda *_: None), \
            patch.object(module.subprocess, "Popen", Popen), patch.object(module.subprocess, "run", run), redirect_stdout(io.StringIO()):
        try:
            module.measure(tasks, {"site": "v", "api": "v"}, "linux/amd64", "api", 40, 6, 40)
        except module.LocalError as error:
            return len(ran), error
    return len(ran), None


def timeouts_fail(module):
    """Raise unless a request or a program that does not end fails the check at once, and says where, what and in which state."""
    def expect(value, message):
        if not value:
            raise AssertionError(message)

    expect(measured(module, [[], []]) == (2, None), "正常结果没有通过")
    told = ("直连 api", "限额 api 84 MiB", "附件并发 40、登录并发 40", "api 状态、退出码、OOMKilled 为 running 0 false", "max=122", "oom_kill=0", "峰值 84/84 MiB", "store 为 running", "postgres 为 running",
            "pressure some avg10=31.00", "pgmajfault 77", "workingset_refault_file 88", "数据库连接按状态与等待计数 active/Lock/tuple=3")
    # While the service starts, and under the load.
    for before in ([], [[]]):
        for late, what in ((LATE, ("请求超时 附件 已发完，等待应答 2 个，登录 等待握手 1 个",)), (None, ("负载程序 120 秒没有结束",))):
            ran, error = measured(module, [*before, late, [], []])
            expect(error is not None and not isinstance(error, module.Short), "超时没有使检查失败")
            expect(ran == len(before) + 1, "超时后又重试")
            expect(all(part in str(error) for part in told + what) and "private log" not in str(error), f"报告不全 {error}")
            _, error = measured(module, [*before, late, [], []], killed="true")
            expect(isinstance(error, module.Short) and all(part in str(error) for part in what), "内存不足没有如实说明")
            # Docker does not answer either. What is known by then is still told, and remains a fault.
            for state in ("false", "true"):
                ran, error = measured(module, [*before, late, [], []], killed=state, deaf=True)
                expect(isinstance(error, module.LocalError) and not isinstance(error, module.Short) and ran == len(before) + 1, "取不到现场时没有如实失败")
                expect(all(part in str(error) for part in told[:3] + what + ("api 状态、退出码、OOMKilled 为 读不到", "数据库连接按状态与等待计数 读不到")), f"取不到现场时丢了报告 {error}")


def enrolment_ends(module):
    """Raise unless a setup that takes too long names its stage and its last step."""
    tasks = {"api": {"Config": {"args": ["--wallet", "172.28.24.21:8082"]}},
             "site": {"Config": {"ipv4_address": "172.28.24.31"}, "Env": {"LPMM_SITE_ORIGIN": "https://wallet.localhost:15175"}}}
    said = "第 1 位 GET /wallet/v1/session\n第 2 位 POST /wallet/v1/email/verify\nprivate\n第 3 位 GET /ma".encode()
    for stderr, at in ((said, "停在 第 3 位 GET /ma。"), (said + " il".encode(), "停在 第 2 位 POST /wallet/v1/email/verify。"), (None, "停在 脚本启动之前。")):
        with patch.multiple(module, scene=lambda names: "现场 " + " ".join(names)), \
                patch.object(module.subprocess, "run", side_effect=subprocess.TimeoutExpired("docker", 120, stderr=stderr)):
            try:
                module.enrol(tasks, {"site": "v"})
            except module.LocalError as error:
                if "准备测试客户 120 秒没有结束，" + at + "现场 api" not in str(error) or "private" in str(error):
                    raise AssertionError(f"没有报明阶段 {error}") from None
            else:
                raise AssertionError("准备超时没有失败")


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

    def test_accounts(self):
        signing_holds(load(SOURCE.read_text(encoding="utf-8")))

    def test_weaker_accounts_are_noticed(self):
        text = SOURCE.read_text(encoding="utf-8")
        passes = "for full, limits in ((True, tasks), (False, reduced(tasks))):\n        memory"
        for old, new in (
            ('            judge("api", final["api"], memory, full)\n', ""),
            ('judge("api", final["api"], memory, full)', 'judge("api", final["api"], memory, False)'),
            (passes, passes.replace(", (False, reduced(tasks))", ",")),
            (passes, passes.replace("reduced(tasks)", "tasks")),
            ("MIXED = ((40, 40), (20, 20), (10, 10), (0, 40))", "MIXED = ((40, 40), (20, 20), (10, 10))"),
            ("LIMITS = range(112, 257, 16)", "LIMITS = range(128, 257, 16)"),
            ("LIMITS = range(112, 257, 16)", "LIMITS = range(112, 273, 16)"),
            ('require(not full or not got["wrong"], "登录', 'require(True, "登录'),
            ('require(got["judged"] and (logins', 'require((logins'),
            ('(logins < 40 or got["busy"])', "True"),
            ('require(not count or got["read"] and got["refused"] + got["closed"], "附件的', 'require(True, "附件的'),
            ("except Short as error", "except LocalError as error"),
            ('    raise Short(f"API 限额 {limits[-1]}', '    return limits[-1]\n    raise Short(f"API 限额 {limits[-1]}'),
            (".get(args.api_memory, [args.api_memory])", "[None]"),
            ('"job": [tasks["api"]["Resources"]["MemoryMB"]]', '"job": LIMITS'),
            ('"job": [tasks["api"]["Resources"]["MemoryMB"]]', '"job": [112]'),
            ('DATABASE, STORE, LOADER = (args.subnet + part for part in ("11", "41", "42"))', 'DATABASE = args.subnet + "11"'),
        ):
            with self.subTest(new=new.strip()):
                self.assertEqual(text.count(old), 1)
                with self.assertRaises(AssertionError):
                    signing_holds(load(text.replace(old, new)))

    def test_attempts_never_repeat(self):
        strangers_differ(load(SOURCE.read_text(encoding="utf-8")))

    def test_repeated_attempts_are_noticed(self):
        text = SOURCE.read_text(encoding="utf-8")
        for old, new in (
            ("str(next(ROUNDS))", '"1"'), ("who(+round, ++attempts)", "who(1, ++attempts)"), ("who(+round, ++attempts)", "who(+round, 1)"),
            ("nobody-${round}-${n}@", "nobody-${n}@"), ("round * 2 ** 24 + n", "n"), (":${hex.slice(6)}::1", ":0:${hex.slice(6)}::1"),
            ('"x-lpmm-client-ip": from}, req', '"x-lpmm-client-ip": "2001:db8::7"}, req'),
        ):
            with self.subTest(new=new):
                self.assertEqual(text.count(old), 1)
                with self.assertRaises(AssertionError):
                    strangers_differ(load(text.replace(old, new)))

    def test_every_request_ends(self):
        requests_end(load(SOURCE.read_text(encoding="utf-8")))

    def test_endless_requests_are_noticed(self):
        text = SOURCE.read_text(encoding="utf-8")
        for old, new in (
            ("  }, PATIENCE[kind]);", "  }, 1e6);"),
            ('    seen.late.push(kind + " " + at);\n', ""),
            ("    resolve(null);\n", '    resolve([null, ""]);\n'),
            ('.on("close", () => answered || done([null, ""]))', ""),
        ):
            with self.subTest(new=new):
                self.assertEqual(text.count(old), 1)
                with self.assertRaises(AssertionError):
                    requests_end(load(text.replace(old, new)))
        # A client that asks again hides the first timeout behind the next answer.
        with self.assertRaises(AssertionError):
            requests_end(load(text.replace("    if (!got) return;\n", "    if (!got) continue;\n")))

    def test_setup_ends(self):
        text = SOURCE.read_text(encoding="utf-8")
        setup_ends(load(text))
        for old in ("!left || error.late", "{late: true}"):
            self.assertEqual(text.count(old), 1)
            with self.assertRaises(AssertionError):
                setup_ends(load(text.replace(old, {"!left || error.late": "!left", "{late: true}": "{}"}[old])))

    def test_local_check_has_no_quiet_timeout(self):
        import check_memory
        peer = MagicMock()
        peer.__enter__.return_value = peer
        with patch.object(check_memory.socket, "create_connection"), patch.object(check_memory.ssl, "SSLContext") as tls, \
                patch.object(check_memory.time, "sleep"):
            tls.return_value.wrap_socket.return_value = peer
            peer.recv.side_effect = ConnectionResetError
            self.assertEqual(check_memory.upload(Path("/"), 1, b"body", {}, 1), "closed")
            peer.recv.side_effect = TimeoutError
            with self.assertRaisesRegex(check.LocalError, "没有应答"):
                check_memory.upload(Path("/"), 1, b"body", {}, 1)

    def test_timeouts(self):
        timeouts_fail(load(SOURCE.read_text(encoding="utf-8")))

    def test_excused_timeouts_are_noticed(self):
        text = SOURCE.read_text(encoding="utf-8")
        for old, new in (
            ('        if seen["late"]:\n', "        if False:\n"),
            ('        if seen["late"]:\n', '        if len(seen["late"]) > 9:\n'),
            ('            stuck("负载程序 120 秒没有结束")\n', '            return {"wrong": [], "late": []}\n'),
            ("        require(False, text)\n", "        return None\n"),
            ("        require(False, text)\n", "        raise Short(text)\n"),
            ('enough(killed != "true", text)', 'require(killed != "true", text)'),
            ("{what}。{scene(names)}", "{what}"),
            # Something that waits for docker, or a report that is lost with it.
            ('f"{NAME}-{name}", timeout=GLANCE)\n            except LocalError:\n                continue', 'f"{NAME}-{name}")\n            except LocalError:\n                continue'),
            ("            except LocalError:\n                continue  # Nobody", "            except ZeroDivisionError:\n                continue  # Nobody"),
            ("lambda: status(name, GLANCE))}\")\n", "lambda: status(name))}\")\n"),
            ("lambda: folder(f\"{NAME}-{name}\", GLANCE)", "lambda: folder(f\"{NAME}-{name}\")"),
            ("counters(path, GLANCE)", "counters(path)"),
            ("strain(path, GLANCE)", "strain(path)"),
            ("ACTIVITY, timeout=GLANCE)", "ACTIVITY)"),
            ("sampler.kill()", "pass"),
            ("capture_output=True, timeout=60)", "capture_output=True)"),
            ("    except subprocess.TimeoutExpired:\n        print(", "    except ZeroDivisionError:\n        print("),
            ("附件并发 {count}、登录并发 {logins}：{what}", "{what}"),
        ):
            with self.subTest(new=new.strip()):
                self.assertEqual(text.count(old), 1)
                with self.assertRaises((AssertionError, TypeError, check.LocalError, subprocess.TimeoutExpired)):
                    timeouts_fail(load(text.replace(old, new)))

    def test_enrolment_ends(self):
        text = SOURCE.read_text(encoding="utf-8")
        enrolment_ends(load(text))
        for old, new in (("steps[-1] if", "steps[0] if"), ("    except subprocess.TimeoutExpired as error:\n        steps", "    except ZeroDivisionError as error:\n        steps"),
                         ('(error.stderr or b"")', "error.stderr")):
            with self.subTest(new=new):
                self.assertEqual(text.count(old), 1)
                with self.assertRaises((AssertionError, AttributeError, subprocess.TimeoutExpired)):
                    enrolment_ends(load(text.replace(old, new)))

    def test_logs_have_a_limit(self):
        # Only for a terminal, and never in the way of the state.
        for details, timeouts in ((False, []), (True, [check.GLANCE])):
            with patch.object(check, "DETAILS", details), patch.object(check, "docker", return_value="running 0 false"), \
                    patch.object(check.subprocess, "run", side_effect=subprocess.TimeoutExpired("docker", 10)) as run:
                self.assertEqual(check.status("api", check.GLANCE), "running 0 false" + (" 日志读不到" if details else ""))
            self.assertEqual([call.kwargs["timeout"] for call in run.call_args_list], timeouts)

    def test_no_text_of_a_query(self):
        self.assertNotIn("query", check.ACTIVITY.replace("pg_stat_activity", ""))

    def test_limits_of_the_api(self):
        self.assertEqual([check.megabytes(text) for text in ("job", "112", "256")], ["job", 112, 256])
        for text in ("", "0", "100", "272", "-112", "112.0", "Job"):
            with self.subTest(text=text), self.assertRaises(check.argparse.ArgumentTypeError):
                check.megabytes(text)

    def test_docker_has_a_limit(self):
        with patch.object(check.subprocess, "run", side_effect=subprocess.TimeoutExpired("docker", 300)) as run, \
                self.assertRaisesRegex(check.LocalError, "docker ps 超过 300 秒没有结束"):
            check.docker("ps")
        self.assertEqual(run.call_args.kwargs["timeout"], 300)

    def test_temporary_network(self):
        self.assertEqual(check.subnet("172.28.25.0/24"), "172.28.25.")
        # The networks of the node, of the VPC and of Docker, anything public, and other sizes.
        for text in ("172.28.24.0/24", "172.28.20.0/24", "172.28.23.0/24", "10.20.10.0/24", "172.17.0.0/24", "8.8.8.0/24", "172.28.25.0/25",
                     "172.28.0.0/16", "172.28.25.1/24", "fd00::/24", "x"):
            with self.subTest(text=text), self.assertRaises(check.argparse.ArgumentTypeError):
                check.subnet(text)

    def test_failure_reaches_the_exit_code(self):
        # Without docker on the path nothing can be measured.
        done = subprocess.run([sys.executable, "-B", SOURCE, "--backend", "b", "--wallet", "w"], env={"PATH": ""},
                              capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 1)
        self.assertIn("失败", done.stderr)
        self.assertNotIn("通过", done.stdout)


if __name__ == "__main__":
    unittest.main()
