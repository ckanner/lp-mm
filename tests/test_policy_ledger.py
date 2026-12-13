"""Boundary checks for the read-only witness. SQL is exercised in the PG19 rehearsal."""
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import policy_ledger as witness


WIRE = {"requestedAt": "2026-01-01T00:00:00.123Z", "nodes": [{"at": "2026-01-01T00:00:00.456Z"}]}
TIMES = [1767225600123999, 1767225600456000]


def answer(cluster="1234567890123456789", opening="a"*64, prior="b"*64, checks=None, times=TIMES):
    return json.dumps([cluster, opening, prior] + ([True]*6 if checks is None else checks) + [times]).encode()


class PolicyLedger(unittest.TestCase):
    def setUp(self):
        local = patch.object(witness.ledger, "_local", return_value=("ephemeral",))
        reader = patch.object(witness.ledger, "_psql", return_value=answer())
        self.local = local.start()
        self.read = reader.start()
        self.addCleanup(local.stop)
        self.addCleanup(reader.stop)
        self.root, self.tools = Path("/isolated"), Path("/tools")

    def begin(self):
        self.read.return_value = answer(times=None)
        return witness.initial(self.root, self.tools)

    def test_same_cluster_ordered_three_read_only_cuts(self):
        self.read.side_effect = [answer(prior="c"*64, times=None), answer(), answer()]
        state = self.begin()
        self.assertNotIn(str(self.root), repr(state))
        self.assertIs(witness.retired(state, WIRE), state)
        self.assertIs(witness.final(state, WIRE), state)
        self.assertEqual(self.read.call_count, 3)
        for phase, request in enumerate(self.read.call_args_list):
            run, query = request.args
            self.assertEqual(request.kwargs, {})
            self.assertEqual(run.files, ("ephemeral",))
            self.assertEqual(run.client, self.tools / "psql")
            self.assertEqual(run.cluster, "1234567890123456789" if phase else "")
            self.assertNotIn(str(self.root), query)
            self.assertIn("FROM venue_orders", query)
            self.assertEqual("p.fingerprint<>ops_resume_hash" in query, phase == 1)
            self.assertEqual("i.observed_us>p.captured_us" in query, phase == 1)
            self.assertEqual("least(x.policy_until,p.until_us)>clock_us" in query, phase == 1)
            self.assertEqual("live.writer=fresh.writer" in query, phase == 2)
            self.assertEqual("70189" in query, phase > 0)

    def test_no_unbound_directory_or_phase_jump(self):
        with self.assertRaises(witness.app.LocalError):
            witness.initial(self.root, Path("bin"))
        self.local.assert_not_called()
        with patch.object(witness.ledger, "_local", side_effect=witness.app.LocalError("isolated")):
            with self.assertRaises(witness.app.LocalError):
                self.begin()
        self.read.assert_not_called()
        state = self.begin()
        with self.assertRaises(witness.app.LocalError):
            witness.final(state, WIRE)
        self.read.return_value = answer()
        witness.retired(state, WIRE)
        with self.assertRaises(witness.app.LocalError):
            witness.retired(state, WIRE)
        witness.final(state, WIRE)
        with self.assertRaises(witness.app.LocalError):
            witness.final(state, WIRE)
        self.assertEqual(self.read.call_count, 3)

    def test_malformed_responses_and_changed_facts_do_not_advance_or_escape(self):
        state = self.begin()
        for value in (b"private", b"null", b"[]", answer(cluster="2"*19), answer(opening="3"*64),
                      answer(prior="private"), answer(cluster=True), answer(checks=[True]*5)):
            self.read.return_value = value
            with self.assertRaises(witness.app.LocalError) as rejected:
                witness.retired(state, WIRE)
            self.assertNotIn("private", str(rejected.exception))
            self.assertEqual(state.phase, 1)
        self.read.return_value = answer()
        witness.retired(state, WIRE)
        for value in (answer(prior="d"*64), answer(opening="e"*64), answer(cluster="3"*19)):
            self.read.return_value = value
            with self.assertRaises(witness.app.LocalError):
                witness.final(state, WIRE)
            self.assertEqual(state.phase, 2)

    def test_no_false_null_or_integer_substitutes_for_positive_results(self):
        for step in (0, 1, 2):
            for index in range(6):
                for value in (False, None, 1):
                    with self.subTest(step=step, index=index, value=value):
                        self.read.return_value = answer()
                        state = self.begin() if step else None
                        if step == 2:
                            self.read.return_value = answer()
                            witness.retired(state, WIRE)
                        checks = [True]*6
                        checks[index] = value
                        self.read.return_value = answer(checks=checks, times=TIMES if step else None)
                        with self.assertRaises(witness.app.LocalError):
                            if not step:
                                witness.initial(self.root, self.tools)
                            else:
                                (witness.retired if step == 1 else witness.final)(state, WIRE)

    def test_control_times_must_match_the_same_database_event_to_the_millisecond(self):
        state = self.begin()
        for phase, read in enumerate((witness.retired, witness.final), 1):
            for wrong in (None, [], [True, TIMES[1]], [float(TIMES[0]), TIMES[1]], TIMES[::-1],
                          [TIMES[0] + 1, TIMES[1]], [TIMES[0], TIMES[1] - 1],
                          [n - 1000000 for n in TIMES], [n + 1000000 for n in TIMES]):
                self.read.return_value = answer(times=wrong)
                with self.subTest(phase=phase, wrong=wrong), self.assertRaises(witness.app.LocalError):
                    read(state, WIRE)
                self.assertEqual(state.phase, phase)
            self.read.return_value = answer()
            read(state, WIRE)
