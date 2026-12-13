"""T43 process cleanup only. No browser, site, database or credentials."""
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import rehearse_local as trial


class BrowserCleanup(unittest.TestCase):
    def test_wait_handles_partial_output_and_uses_one_deadline(self):
        proc = Mock()
        timeout = subprocess.TimeoutExpired("playwright", 0.25, output=b"abc")
        proc.communicate.side_effect = [timeout, (b"abcdef", None)]
        with patch.object(trial.app, "STOP", False), patch.object(
                trial.time, "monotonic", side_effect=[100, 100, 259.875]):
            self.assertEqual(trial.wait_browser(proc), b"abcdef")
        self.assertEqual([c.kwargs["timeout"] for c in proc.communicate.call_args_list], [0.25, 0.125])
        proc.communicate.side_effect = [timeout]
        with patch.object(trial.app, "STOP", False), patch.object(
                trial.time, "monotonic", side_effect=[5, 164.9, 165]):
            with self.assertRaises(subprocess.TimeoutExpired) as expired:
                trial.wait_browser(proc)
        self.assertEqual(expired.exception.timeout, 160)

    def test_stop_during_communication_cannot_report_success(self):
        for completed in [True, False]:
            proc = Mock()

            def interrupted(timeout):
                trial.app.STOP = True
                if completed:
                    return b"1 passed", None
                raise subprocess.TimeoutExpired("playwright", timeout)

            proc.communicate.side_effect = interrupted
            with patch.object(trial.app, "STOP", False):
                with self.assertRaisesRegex(trial.LocalError, "网页联验中断"):
                    trial.wait_browser(proc)
            proc.communicate.assert_called_once()

    def test_timeout_is_still_a_failure_after_graceful_cleanup(self):
        proc, ready = Mock(), Mock()
        proc.poll.return_value = None
        proc.communicate.return_value = (b"", None)
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "package.json").write_text('{"engines":{"node":"test"}}')
            for site in ("platform", "ops"):
                index = root / "apps" / site / "dist" / "index.html"
                index.parent.mkdir(parents=True)
                index.touch()

            def coordinate(child, sync):
                with patch.object(trial.time, "monotonic", side_effect=[0, 60]):
                    trial.rendezvous(child, sync, ready, b"VERIFIED\n")

            with patch.object(trial.app, "WEB", root), patch.object(trial.app, "run", return_value=b"vtest"), \
                    patch.object(trial.shutil, "which", return_value="node"), \
                    patch.object(subprocess, "Popen", return_value=proc) as launch, patch.object(os, "killpg") as kill:
                with self.assertRaisesRegex(trial.LocalError, "^等待复核界面超时$"):
                    trial.browser(root, root / "unused", "reversal", coordinate=coordinate)
            self.assertTrue(launch.call_args.kwargs["start_new_session"])
            ready.assert_not_called()
            proc.send_signal.assert_called_once_with(signal.SIGINT)
            proc.communicate.assert_called_once_with(timeout=5)
            kill.assert_not_called()

    def test_interrupt_and_stubborn_child_in_new_sessions(self):
        for ignore in (False, True):
            handler = "signal.SIG_IGN" if ignore else "lambda *_: sys.exit(0)"
            child = f"""import os, signal, sys
signal.signal(signal.SIGINT, {handler})
os.write(1, b'R')
signal.pause()
"""
            with self.subTest(ignore=ignore):
                proc = subprocess.Popen([sys.executable, "-I", "-B", "-S", "-c", child],
                                        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                        stderr=subprocess.DEVNULL, start_new_session=True)
                try:
                    self.assertTrue(select.select([proc.stdout], [], [], 5)[0])
                    self.assertEqual(proc.stdout.read(1), b"R")
                    self.assertEqual(os.getpgid(proc.pid), proc.pid)
                    with patch.object(os, "killpg", wraps=os.killpg) as kill:
                        trial.stop_browser(proc, grace=0.1 if ignore else 5)
                    if ignore:
                        kill.assert_called_once_with(proc.pid, signal.SIGKILL)
                    else:
                        kill.assert_not_called()
                    self.assertEqual(proc.returncode, -signal.SIGKILL if ignore else 0)
                    self.assertTrue(proc.stdout.closed)
                finally:
                    if proc.poll() is None:
                        proc.kill()
                    proc.wait(timeout=5)
                    proc.stdout.close()

    def test_runner_exits_during_cleanup(self):
        proc = Mock()
        proc.poll.side_effect = [None, 1]
        proc.communicate.side_effect = subprocess.TimeoutExpired("playwright", 5)
        with patch.object(os, "killpg") as kill:
            trial.stop_browser(proc)
        kill.assert_not_called()
        proc.stdout.close.assert_called_once()


if __name__ == "__main__":
    unittest.main()
