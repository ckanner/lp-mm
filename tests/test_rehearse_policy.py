"""Deterministic negative checks around the PG19 and browser policy rehearsal."""
import copy
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import rehearse_policy as review


def snapshot():
    return dict(commandId=review.FIRST, scope="ALL", phase="STOPPED", revision="2",
                requestedAt="2026-01-01T00:00:00.123Z", required=["simulation-1"],
                nodes=[dict(id="simulation-1", state="STOPPED", at="2026-01-01T00:00:00.456Z")])


class ReviewedControl(unittest.TestCase):
    def test_only_the_expected_current_node_may_acknowledge(self):
        stop = snapshot()
        self.assertTrue(review.control(stop, 2, review.FIRST))
        wrong = [dict(stop, **{k: v}) for k, v in dict(scope="", commandId=review.LAST, revision="4",
                 required=[], phase="RUNNING", nodes=stop["nodes"]*2).items()]
        for key, value in (("id", "simulation-2"), ("state", "RUNNING"), ("at", ""),
                           ("at", "2026-01-01T00:00:00.122Z")):
            item = copy.deepcopy(stop)
            item["nodes"][0][key] = value
            wrong.append(item)
        for record in wrong:
            with self.subTest(record=record), self.assertRaises(review.LocalError):
                review.control(record, 2, review.FIRST)

    def test_receive_is_not_a_barrier_and_changed_request_is_not_same_command(self):
        stop = snapshot()
        early = dict(stop, phase="RECEIVED", nodes=[dict(at="", id="simulation-1", state="PENDING")])
        self.assertFalse(review.control(early, 2, review.FIRST))
        with patch.object(review.time, "sleep"):
            changed = dict(stop, requestedAt="2026-01-01T00:00:00.124Z")
            for output in ([early, changed, changed, changed], [early, stop, stop, early]):
                with self.assertRaises(review.LocalError):
                    review.stopped(Mock(side_effect=output), review.FIRST, 2)
            dealer = Mock(side_effect=[early, stop, stop, stop])
            self.assertEqual(review.stopped(dealer, review.FIRST, 2), stop)
            self.assertEqual(dealer.call_args_list[-1].args, ("/trader/control",))

    def test_running_contains_no_leftover_stop(self):
        current = dict(snapshot(), phase="RUNNING", commandId="", requestedAt="", revision="3",
                       nodes=[dict(at="", id="simulation-1", state="RUNNING")])
        self.assertTrue(review.control(current, 3))
        with self.assertRaises(review.LocalError):
            review.control(dict(current, commandId=review.FIRST), 3)
        current["nodes"][0]["at"] = snapshot()["nodes"][0]["at"]
        with self.assertRaises(review.LocalError):
            review.control(current, 3)

    def test_policy_phases_do_not_accept_cross_program_or_skipped_steps(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(review.trial.subprocess, "Popen") as start:
            for purpose, rollback in (("policy", True), ("other", False)):
                with self.assertRaises(review.LocalError), review.trial.issuer(Path(tmp), purpose=purpose, rollback=rollback):
                    self.fail()
            start.assert_not_called()
        with patch.object(review.trial, "command") as command, patch.object(review.trial, "receive") as answer:
            with self.assertRaises(review.LocalError):
                review.signal_source(None, "SETTLE")
            command.assert_not_called()
            answer.return_value = b"CUT_NEW_OK"
            with self.assertRaises(review.LocalError):
                review.signal_source(None, "CUT_OLD")
            command.assert_called_once_with(None, b"CUT_OLD\n")

    def test_replace_requires_the_private_exact_screen_signal(self):
        browser = Mock()
        browser.poll.return_value = None
        with tempfile.TemporaryDirectory() as tmp, patch.object(review, "signal_source") as signal_issue:
            folder = Path(tmp)
            ready = folder / "ready"
            for mode, data in ((0o644, b"READY\n"), (0o600, b"OTHER\n"), (0o600, b"READY\n!")):
                ready.write_bytes(data)
                os.chmod(ready, mode)
                with self.assertRaises(review.LocalError):
                    review.replace(None, browser, folder)
                self.assertFalse((folder / "done").exists())
            signal_issue.assert_not_called()
            ready.write_bytes(b"READY\n")
            review.replace(None, browser, folder)
            signal_issue.assert_called_once_with(None, "REPLACE")
            self.assertEqual((folder / "done").read_bytes(), b"REPLACED\n")
            self.assertEqual((folder / "done").stat().st_mode & 0o777, 0o600)

    def test_exact_browser_phase_and_exit_are_both_required(self):
        good = ("passed · 审批同名替换与模板生效 · 注销、清理与跨站检查 · 120 ms\n"
                "LPMM_MATERIALS_POLICY_OK\n联调 passed\n").encode()
        review.trial.check_browser(0, good, "policy")
        for code, report in ((1, good), (0, good + b"extra"), (0, good.replace(b"POLICY", b"AFTER"))):
            with self.assertRaises(review.LocalError):
                review.trial.check_browser(code, report, "policy")
