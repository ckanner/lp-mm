import sys
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import replay_faults as faults


def event(action, name="", output=""):
    return {"Action": action, "Time": "2026-12-12T00:00:00Z", "Test": name, "Output": output}


class TestFaultEvidence(unittest.TestCase):
    def test_missing_subtests_and_skips(self):
        self.assertEqual(set(faults.FAULTS), {f"F{i:02d}" for i in range(1, 18)})
        events = []
        for test in sorted(faults.dependencies(["F13"]) | {"TestOrderMultiQuoteBudget"}):
            events += [event("run", test), event("pass", test)]
        events.append(event("pass"))
        self.assertTrue(faults.summarize(events, ["F13"], 0)["passed"])
        absent = [e for e in events if not e["Test"].endswith("/daily")]
        for bad in (absent, events[:-1], events + [event("skip", "TestOrderMultiQuoteBudget/daily")], events * 2):
            self.assertFalse(faults.summarize(bad, ["F13"], 0)["passed"])
        self.assertFalse(faults.summarize(events, ["F13"], 1)["passed"])

    def test_missing_output_and_changed_facts(self):
        test = "TestHedgeCommitToWire"

        def read(message):
            events = [event("run", test), event("output", test, "    faults_test.go:50: " + message),
                      event("pass", test), event("pass")]
            return faults.summarize(events, ["F16"], 0)

        self.assertFalse(read("untrusted output")["passed"])
        stable = read("F16 original=H-1 writes=1 held=0 net=0 upper_bound_us=45000")
        self.assertTrue(stable["passed"])
        for key, value in (("net", "1"), ("held", "2"), ("writes", "3"), ("original", "H-2")):
            changed = read("F16 original=H-1 writes=1 held=0 net=0 " + key + "=" + value)
            self.assertNotEqual(stable["fingerprint"], changed["fingerprint"])
        repeated = read("F16 original=H-1 writes=1 held=0 net=0 upper_bound_us=80000")
        self.assertEqual(stable["fingerprint"], repeated["fingerprint"])


if __name__ == "__main__":
    unittest.main()
