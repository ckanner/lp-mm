"""Synthetic parser tests, independent from the PG19/TLS evidence."""
from contextlib import redirect_stdout
from copy import deepcopy
import hashlib
from io import StringIO
import json
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0,str(Path(__file__).resolve().parents[1]/"scripts"))
import check_ops_acceptance as audit
del sys.path[0]


def binding(row):
    fields = (row["operationId"], row["requestId"], row["callStart"], row["at"], row["callEnd"], row["audit"])
    return hashlib.sha256("\n".join(fields).encode()).hexdigest()


def stamp(micros):
    return f"2026-10-01T00:00:00.{micros:06d}Z"


def synthetic(vectors):
    feed = []

    def emit(action, name=None, output=None):
        r = dict(Time="2026-10-01T01:00:00+01:00", Package=audit.PACKAGE, Action=action)
        if name:
            r["Test"] = name
        if output is not None:
            r["Output"] = output
        feed.append(r)
    emit("start")
    emit("run",audit.TEST)
    for i, (name,v) in enumerate(vectors.items()):
        base = 10000*i
        test = audit.TEST+"/"+name
        emit("run",test)
        feed[-1]["Time"] = stamp(base)
        identifier = "example-%d" % i
        request = "\n".join((v["method"],v["path"],identifier,v["payload"]))
        sample = dict(source=v["source"],operation=name,operationId=v["operationId"],at=stamp(base+2000),
                      callStart=stamp(base+1000),callEnd=stamp(base+3000),
                      requestId=identifier,action=v["action"],resource=v["resource"],target=v["target"],
                      route=v["method"]+" "+v["route"],role="ops-reader",status=403,
                      request=hashlib.sha256(request.encode()).hexdigest(),
                      audit=hashlib.sha256(test.encode()).hexdigest(),before="a"*64,after="a"*64)
        sample["binding"] = binding(sample)
        emit("output",test,"    ops_acceptance_test.go:10: BG15_OB08 "+json.dumps(sample)+"\n")
        feed[-1]["Time"] = stamp(base+5000)
        emit("pass",test)
        feed[-1]["Time"] = stamp(base+6000)
    emit("pass",audit.TEST)
    feed[-1]["Time"] = stamp(base+7000)
    emit("pass")
    feed[-1]["Time"] = stamp(base+8000)
    return feed


def lines(feed):
    return [(json.dumps(e)+"\n").encode() for e in feed]


class OpsReview(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.vectors, cls.remaining = audit.inventory(audit.ROOT)
        cls.feed = synthetic(cls.vectors)

    def test_scope_and_backlog(self):
        docs = [(audit.ROOT / path).read_text() for path in (audit.PRD,"docs/MASTER.md",audit.DOC)]
        self.assertEqual(audit.planned(*docs),dict(launch=90,constraints=17,scenarios=13))
        for index, pattern in [(0,"| TRF-05 |"),(0,"| BNF-03 |"),(0,"| B5 |"),
                               (1,"DIC-01～04"),(2,"| OB08 |"),(2,"| BAL-08 |")]:
            changed = docs.copy()
            changed[index] = changed[index].replace(pattern, "REMOVED",1)
            with self.subTest(index=index,pattern=pattern),self.assertRaises(audit.Blocked):
                audit.planned(*changed)
        for index in (0,1,2):
            changed = docs.copy()
            changed[index] *= 2
            with self.assertRaises(audit.Blocked):
                audit.planned(*changed)

    def test_actual_write_denominator(self):
        self.assertGreaterEqual(len(self.vectors),22)
        self.assertEqual(self.remaining, [])
        preview = json.loads(self.vectors["submitPreviewMovement"]["payload"])
        registration = json.loads(self.vectors["submitRegisterMovement"]["payload"])
        self.assertNotIn("snapshot", preview)
        self.assertNotEqual(preview["operationId"], registration["operationId"])
        examples = json.loads((audit.ROOT/"web/test/fixtures/movements.json").read_text())
        self.assertEqual(registration, dict(examples["receipt"], snapshot=examples["receiptPreview"]["snapshot"]))
        for name, resource in (("submitPreviewMovement","CASH_REGISTER"),
                               ("submitRegisterMovement","CASH_REGISTER"), ("submitRuleChange","RULE_MANAGE"), ("submitHalt","HALT"),
                               ("submitResume","HALT"), ("submitRestore","RESUME_RISK"),
                               ("submitBalanceExport","BALANCE_EXPORT"), ("submitBankEntry","RECON_BANK"),
                               ("submitVerification","RECON_VERIFY")):
            self.assertEqual(self.vectors[name]["resource"], resource)
        self.assertNotIn("/ops/v1/bank-reveals",self.remaining)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for location in ["contracts/operations.openapi.json","tests/fixtures/ops-writes.json",
                             "backend/internal/adapters/httpapi/ops_console.go"]:
                path = root / location
                path.parent.mkdir(parents=True,exist_ok=True)
                path.write_bytes((audit.ROOT/location).read_bytes())
            path = root / "contracts/operations.openapi.json"
            data = json.loads(path.read_text())
            data["paths"]["/ops/v1/new-command"] = {"post":{"operationId":"newCommand"}}
            path.write_text(json.dumps(data))
            with self.assertRaisesRegex(audit.Blocked,"UNTESTED_WRITE"):
                audit.inventory(root)
            path.write_bytes((audit.ROOT/"contracts/operations.openapi.json").read_bytes())
            router = root / "backend/internal/adapters/httpapi/ops_console.go"
            router.write_text(router.read_text().replace('"/ops/v1/bank-reveals"','"/ops/v1/new-command"'))
            with self.assertRaisesRegex(audit.Blocked,"ROUTER_DRIFT"):
                audit.inventory(root)

    def test_confirmation_requires_its_own_preview(self):
        sample = json.loads((audit.ROOT/"web/test/fixtures/movements.json").read_text())
        req, preview = sample["receipt"], sample["receiptPreview"]
        raw = json.dumps(req)
        self.assertEqual(json.loads(audit.confirmation(raw, req, preview)), dict(req, snapshot=preview["snapshot"]))
        for item in [sample["exchangePreview"], dict(preview, canSubmit=False),
                     dict(preview, snapshot=None), dict(preview, snapshot="a"*63)]:
            with self.assertRaisesRegex(audit.Blocked, "UNBOUND_PREVIEW"):
                audit.confirmation(raw, req, item)
        with self.assertRaisesRegex(audit.Blocked, "UNBOUND_PREVIEW"):
            audit.confirmation(raw, dict(req, snapshot=preview["snapshot"]), preview)

    def test_database_clock_bounds_audit_despite_delayed_test_output(self):
        # Delay only the JSON start record until 2.923 ms after the real
        # database audit. The HTTP call itself remains strictly bounded.
        stream = deepcopy(self.feed)
        stream[2]["Time"] = stamp(4923)
        self.assertEqual(len(audit.evidence(lines(stream), self.vectors)["writes"]), len(self.vectors))

        def change(index, **values):
            head, content = stream[index]["Output"].split("OB08 ")
            altered = deepcopy(stream)
            event = {**json.loads(content), **values}
            event["binding"] = binding(event)
            altered[index]["Output"] = head+"OB08 "+json.dumps(event)
            return lines(altered)

        # Recompute the check value to exercise the independent clock checks.
        for wrong in (dict(at=stamp(999)), dict(at=stamp(3001)), dict(callEnd=stamp(5001)),
                      dict(callStart=stamp(2000), callEnd=stamp(2000)),
                      dict(callStart=stamp(3000), callEnd=stamp(1000))):
            with self.subTest(wrong=wrong), self.assertRaisesRegex(audit.Blocked, "MISPLACED_AUDIT"):
                audit.evidence(change(3, **wrong), self.vectors)
        for invalid in ("2026-10-01T00:00:00.003000001Z", "2026-10-01T01:00:00.002+01:00"):
            with self.assertRaisesRegex(audit.Blocked, "DATABASE_CLOCK"):
                audit.evidence(change(3, at=invalid), self.vectors)
        for start in (1000, 2999, 3000):
            with self.subTest(start=start), self.assertRaisesRegex(audit.Blocked, "MISPLACED_AUDIT"):
                audit.evidence(change(6, callStart=stamp(start)), self.vectors)
        for name in ("callStart", "callEnd", "binding"):
            altered = deepcopy(stream)
            head, content = altered[3]["Output"].split("OB08 ")
            event = json.loads(content)
            del event[name]
            altered[3]["Output"] = head+"OB08 "+json.dumps(event)
            with self.subTest(missing=name), self.assertRaisesRegex(audit.Blocked, "AUDIT_TARGET"):
                audit.evidence(lines(altered), self.vectors)

    def test_go_clock_retains_nanoseconds(self):
        stream = deepcopy(self.feed)
        stream[4]["Time"] = "2026-10-01T01:00:00.010000000+01:00"
        self.assertEqual(len(audit.evidence(lines(stream), self.vectors)["writes"]), len(self.vectors))
        stream[4]["Time"] = "2026-10-01T01:00:00.010000001+01:00"
        with self.assertRaisesRegex(audit.Blocked, "MISPLACED_AUDIT"):
            audit.evidence(lines(stream), self.vectors)
        for extra in ("2026-10-01T00:00:00.0100000001Z", "2026-10-01T00:00:00.01"):
            stream[4]["Time"] = extra
            with self.subTest(invalid=extra), self.assertRaisesRegex(audit.Blocked, "CLOCK_ZONE"):
                audit.evidence(lines(stream), self.vectors)

    def test_reject_interleaved_audits_and_swapped_digests(self):
        stream = deepcopy(self.feed)
        stream[4], stream[5] = stream[5], stream[4]
        with self.assertRaisesRegex(audit.Blocked, "OVERLAPPING_TESTS"):
            audit.evidence(lines(stream), self.vectors)
        stream = deepcopy(self.feed)
        stream[4]["Time"] = stamp(16000)
        with self.assertRaisesRegex(audit.Blocked, "MISPLACED_AUDIT"):
            audit.evidence(lines(stream), self.vectors)
        stream = deepcopy(self.feed)
        rows = [json.loads(stream[i]["Output"].split("OB08 ")[1]) for i in (3, 6)]
        rows[0]["audit"], rows[1]["audit"] = rows[1]["audit"], rows[0]["audit"]
        for i, row in zip((3, 6), rows):
            stream[i]["Output"] = stream[i]["Output"].split("OB08 ")[0]+"OB08 "+json.dumps(row)
        with self.assertRaisesRegex(audit.Blocked, "AUDIT_BINDING"):
            audit.evidence(lines(stream), self.vectors)

    def test_go_stream_must_be_one_complete_execution(self):
        result = audit.evidence(lines(self.feed),self.vectors)
        self.assertEqual(set(result["writes"]),set(self.vectors))
        for transform in (
                lambda f:f.clear(),lambda f:f.pop(),lambda f:f.pop(3),lambda f:f.pop(4),
                lambda f:f.extend(f),lambda f:f.insert(4,deepcopy(f[3])),
                lambda f:f[2].update(Action="skip"),lambda f:f[-1].update(Action="fail"),
                lambda f:f[3].update(Package="unrelated"),lambda f:f[2].update(Test="other"),
                lambda f:f[3].update(Time="2026-10-02T00:00:00Z"),lambda f:f[2].update(Time="2026-10-01T00:00:00"),
                lambda f:f[3].update(Output=f[3]["Output"].replace('OB08 {','OB08 {"role":"operator",'))):
            altered = deepcopy(self.feed)
            transform(altered)
            with self.assertRaises(audit.Blocked):
                audit.evidence(lines(altered),self.vectors)

    def test_reject_substituted_proofs(self):
        for key, value in dict(role="operator",status=401,target="other",resource="OTHER",action="READ",
                               operationId="wrong-intent",route="POST /ops/v1/other",before="x",after="b"*64,
                               at="2026-09-30T00:00:00Z",request="1"*64,source="f"*64,requestId="different",
                               extra="invented",audit="").items():
            altered = deepcopy(self.feed)
            head, msg = altered[3]["Output"].split("OB08 ")
            record = json.loads(msg)
            record[key] = value
            altered[3]["Output"] = head+"OB08 "+json.dumps(record)
            with self.subTest(key=key),self.assertRaises(audit.Blocked):
                audit.evidence(lines(altered),self.vectors)
        altered = deepcopy(self.feed)
        head, msg = altered[3]["Output"].split("OB08 ")
        record = json.loads(msg)
        record["before"] = record["after"] = "2"*64
        altered[3]["Output"] = head+"OB08 "+json.dumps(record)
        with self.assertRaisesRegex(audit.Blocked, "MIXED_FACTS"):
            audit.evidence(lines(altered),self.vectors)
        changed = deepcopy(self.vectors)
        changed[next(iter(changed))]["payload"] += " "
        with self.assertRaisesRegex(audit.Blocked, "REQUEST_DRIFT"):
            audit.evidence(lines(self.feed),changed)

    def test_no_local_signature(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "report"
            path.write_bytes(b"".join(lines(self.feed)))
            for args, code in (([],0),(["--log",str(path)],0),(["--log",str(path),"--require-signoff"],3),
                               (["--log",str(path)+"-missing"],1)):
                with redirect_stdout(StringIO()) as output:
                    self.assertEqual(audit.main(args),code)
                result = json.loads(output.getvalue())
                self.assertTrue(all(result[k] is False for k in audit.NEVER))
                if code:
                    self.assertEqual(result["status"],"BLOCKED")
                else:
                    self.assertEqual(result["checkedWrites"],len(self.vectors) if args else 0)
            path.write_text('{"message":"do-not-print"}')
            with redirect_stdout(StringIO()) as output:
                self.assertEqual(audit.main(["--log",str(path)]),1)
            self.assertNotIn("do-not-print",output.getvalue())
