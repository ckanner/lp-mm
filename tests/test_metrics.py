from http.client import HTTPConnection
from pathlib import Path
import sys
import tempfile
from threading import Thread
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import metrics  # noqa: E402

DATA = b"2|1|1|0|3|4|5|6\n1|1500000\n1|4000000\n0|-1\n"


class Exporter(unittest.TestCase):
    def test_format(self):
        text = "\n".join(metrics.lines(DATA))
        for fact in ('market_up{venue="binance"} 1', 'market_up{venue="bitstamp"} 0',
                     'market_age_seconds{venue="kraken"} -1', 'market_age_seconds{venue="binance"} 1.500000',
                     "manual_probes 1", "sending_halted 1", "open_probes 2", "venue_fills 5", "hedge_withdrawals 6"):
            self.assertIn("lpmm_" + fact, text)
        for corrupt in (b"", DATA[:-6], DATA.replace(b"|1|", b"|secret|"), DATA.replace(b"0|-1", b"2|1"),
                        DATA.replace(b"2|1|1", b"-1|1|1")):
            with self.assertRaises(ValueError):
                list(metrics.lines(corrupt))

    def test_listener(self):
        with tempfile.TemporaryDirectory() as temp:
            root = metrics.svc.home(Path(temp).resolve() / "host", True)
            with metrics.server(root, 0) as server, patch.object(metrics.svc, "sql_command", return_value=[]), \
                    patch.object(metrics.svc, "run", side_effect=[DATA, OSError("private"), b"malformed"]) as run:
                self.assertEqual(server.server_address[0], "127.0.0.1")
                client = HTTPConnection(*server.server_address, timeout=3)
                thread = Thread(target=server.serve_forever, args=(0.01,))
                thread.start()
                try:
                    for path, status, up in [("/", 404, None), ("/metrics", 200, 1), ("/metrics", 200, 0), ("/metrics", 200, 0)]:
                        client.request("GET", path)
                        response = client.getresponse()
                        self.assertEqual(response.status, status)
                        data = response.read()
                        if up is not None:
                            self.assertIn(f"lpmm_database_up {up}\n".encode(), data)
                            self.assertEqual(b"lpmm_open_probes" in data, bool(up))
                            self.assertNotIn(b"private", data)
                    self.assertEqual(run.call_count, 3)
                    self.assertIn(b"BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY", run.call_args.kwargs["payload"])
                finally:
                    server.shutdown()
                    client.close()
                    thread.join()
