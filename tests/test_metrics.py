from http.client import HTTPConnection
from pathlib import Path
import sys
import tempfile
from threading import Thread
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import metrics  # noqa: E402

DATA = b"2|1|1|0|3|4|5|6|-1|2|1798099200|7|8|9\n1|1500000\n1|4000000\n0|-1\n"


class Exporter(unittest.TestCase):
    def test_format(self):
        text = "\n".join(metrics.lines(DATA))
        for fact in ('market_up{venue="binance"} 1', 'market_up{venue="bitstamp"} 0',
                     'market_age_seconds{venue="kraken"} -1', 'market_age_seconds{venue="binance"} 1.500000',
                     "manual_probes 1", "sending_halted 1", "open_probes 2", "venue_fills 5", "hedge_withdrawals 6",
                     "total_exposure_usd -1", "convert_limit_state 2", "testnet_paused_until 1798099200", "reconciliation_unconfirmed 7",
                     "lost_halts 8", "late_halts 9"):
            self.assertIn("lpmm_" + fact, text)
        for corrupt in (b"", DATA[:-6], DATA.replace(b"|1|", b"|secret|"), DATA.replace(b"0|-1", b"2|1"),
                        DATA.replace(b"2|1|1", b"-1|1|1"),
                        DATA.replace(b"|-1|2|", b"|-2|2|"), DATA.replace(b"|-1|2|", b"|-1|-2|"), DATA.replace(b"|6|-1|2|", b"|-1|-1|2|")):
            with self.assertRaises(ValueError):
                list(metrics.lines(corrupt))

    def test_pause_is_shown(self):
        # The row that the worker writes, only while the pause lasts. The alert names its end.
        root = Path(__file__).resolve().parents[1]
        source = (root / "backend/internal/bootstrap/testnet_pause.go").read_text(encoding="utf-8")
        self.assertIn("lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-pause',", source)
        self.assertIn(b"FROM lpmm_runtime_signals\n WHERE name='testnet-pause' AND observed>statement_timestamp()),0)", metrics.QUERY)
        self.assertIn("|testnet_paused_until|reconciliation_unconfirmed|lost_halts|late_halts)\"", (root / "deploy/monitoring/collector.yml").read_text(encoding="utf-8"))
        rules = (root / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        # Up to the longest ban of the exchange it ends by itself. Beyond that a person has to act.
        self.assertIn("expr: lpmm_testnet_paused_until > time() and lpmm_testnet_paused_until <= time() + 259200\n", rules)
        self.assertIn("expr: lpmm_testnet_paused_until > time() + 259200\n", rules)
        source = (root / "backend/internal/adapters/cex/testnet.go").read_text(encoding="utf-8")
        self.assertRegex(source, r"\bTestnetBan\s*= 72 \* time\.Hour")
        self.assertIn("测试网限流停顿至 {{ $value | humanizeTimestamp }}", rules)

    def test_exposure_and_limit(self):
        # An unknown sum is -1 and has an alert of its own. The limit has one for every state but the calm one.
        root = Path(__file__).resolve().parents[1]
        self.assertIn(b"coalesce((SELECT CASE WHEN total IS NOT NULL THEN ceil(least(total,1e18))::bigint END FROM total_exposure('issuer')),-1)", metrics.QUERY)
        self.assertIn("|total_exposure_usd|convert_limit_state|", (root / "deploy/monitoring/collector.yml").read_text(encoding="utf-8"))
        rules = (root / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        for condition in ("total_exposure_usd < 0", "convert_limit_state == 1", "convert_limit_state == 2", "convert_limit_state < 0"):
            self.assertIn(f"expr: lpmm_{condition}\n", rules)

    def test_unconfirmed_is_counted(self):
        # The row that the worker steps, and the alert for one that keeps coming back.
        root = Path(__file__).resolve().parents[1]
        source = (root / "backend/internal/bootstrap/testnet_recon.go").read_text(encoding="utf-8")
        self.assertIn("lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-recon-unconfirmed',$1,'1',false)", source)
        self.assertIn(b"(SELECT state::bigint FROM lpmm_runtime_signals WHERE name='testnet-recon-unconfirmed'),0)", metrics.QUERY)
        rules = (root / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        self.assertIn("expr: lpmm_reconciliation_unconfirmed - min_over_time(lpmm_reconciliation_unconfirmed[1h]) >= 3\n", rules)
        self.assertIn("expr: lpmm_reconciliation_unconfirmed - min_over_time(lpmm_reconciliation_unconfirmed[24h]) >= 5\n", rules)
        self.assertIn('log.Warn("对账看到差异', source)
        self.assertIn("「对账看到差异」", rules)

    def test_halts_are_told(self):
        # What the sites write, counted for an hour, with the threshold of the log.
        root = Path(__file__).resolve().parents[1]
        source = (root / "backend/internal/app/halts/halts.go").read_text(encoding="utf-8")
        self.assertRegex(source, r"\bLate\s*= 10 \* time\.Second")
        self.assertRegex(source, r"\bLimit\s*= time\.Minute")
        self.assertIn("急停未生效", source)
        queries = (root / "backend/db/queries/identity.sql").read_text(encoding="utf-8")
        self.assertRegex(queries, r"(?s)AuditLostHalt :.*arrived_at.*'LOST'")
        self.assertIn(b"FILTER (WHERE outcome='LOST' AND principal<>'') AS lost", metrics.QUERY)
        self.assertIn(b"WHERE outcome='OK' AND occurred_at-arrived_at>interval '10 seconds') AS late", metrics.QUERY)
        rules = (root / "deploy/monitoring/rules.yml").read_text(encoding="utf-8")
        for name, words in (("lost", "急停未生效：一小时内有"), ("late", "急停迟到生效：一小时内有")):
            self.assertIn(f"expr: lpmm_{name}_halts > 0\n        labels: {{severity: critical}}\n", rules)
            self.assertIn(words, rules)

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
