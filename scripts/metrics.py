"""Bounded read-only Prometheus exporter for one local installation."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import os
from pathlib import Path
import sys

import services as svc

VENUES = ("binance", "bitstamp", "kraken")
TOTALS = ("open_probes", "manual_probes", "sending_halted", "reconciliation_differences",
          "unallocated_accounts", "customer_trades", "venue_fills", "hedge_withdrawals", "total_exposure_usd",
          "convert_limit_state", "testnet_paused_until", "reconciliation_unconfirmed",
          "lost_halts", "late_halts")
# -1 stands for a fact that nobody knows right now. It never looks like zero.
UNKNOWN = ("reconciliation_differences", "total_exposure_usd", "convert_limit_state")
# A single MVCC snapshot. Missing facts are unknown, never zero risk.
QUERY = b"""
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout='1500ms';
SET LOCAL lock_timeout='500ms';
SET LOCAL lpmm.runtime=:'installation';
WITH q AS (SELECT manual FROM hedge_recovery_queue WHERE entity_id='issuer' AND NOT closed),
 latest AS (SELECT jsonb_array_length(r.result->'Findings') AS n FROM recon_runs r
 JOIN recon_cuts c ON (r.entity_id,r.cut_id)=(c.entity_id,c.id) WHERE r.entity_id='issuer'
 AND c.captured_us BETWEEN (extract(epoch FROM statement_timestamp())*1000000)::bigint-90000000
 AND (extract(epoch FROM statement_timestamp())*1000000)::bigint
 ORDER BY c.captured_us DESC,r.id DESC LIMIT 1)
SELECT (SELECT count(*) FROM q),(SELECT count(*) FROM q WHERE manual),
 (SELECT halted::int FROM execution_controls WHERE entity_id='issuer' ORDER BY revision DESC LIMIT 1),
 coalesce((SELECT n FROM latest),-1),
 (SELECT count(*) FROM ledger_accounts WHERE entity_id='issuer' AND subaccount='UNALLOCATED' AND balance<>0),
 (SELECT count(*) FROM customer_trades WHERE entity_id='issuer'),
 (SELECT count(*) FROM venue_fills WHERE entity_id='issuer'),
 (SELECT count(*) FROM hedge_withdrawals WHERE entity_id='issuer'),
 coalesce((SELECT CASE WHEN total IS NOT NULL THEN ceil(least(total,1e18))::bigint END FROM total_exposure('issuer')),-1),
 (SELECT state FROM wallet_convert_usage('issuer')),
 coalesce((SELECT ceil(extract(epoch FROM observed))::bigint FROM lpmm_runtime_signals
 WHERE name='testnet-pause' AND observed>statement_timestamp()),0),
 coalesce((SELECT state::bigint FROM lpmm_runtime_signals WHERE name='testnet-recon-unconfirmed'),0),
 h.lost,h.late
FROM (SELECT count(*) FILTER (WHERE outcome='LOST' AND principal<>'') AS lost,
 count(*) FILTER (WHERE outcome='OK' AND occurred_at-arrived_at>interval '10 seconds') AS late
 FROM access_events WHERE entity_id='issuer' AND arrived_at IS NOT NULL
 AND occurred_at>statement_timestamp()-interval '1 hour') h
WHERE public.lpmm_check_schema() AND inet_server_addr() IS NULL AND EXISTS (SELECT FROM lpmm_runtime_seed);
SELECT coalesce((s.state='ONLINE' AND NOT s.pending AND s.observed<=statement_timestamp()
 AND s.observed>statement_timestamp()-interval '4 seconds')::int,0),
 coalesce(floor(extract(epoch FROM statement_timestamp()-h.observed)*1000000)::bigint,-1)
FROM unnest(ARRAY['binance','bitstamp','kraken']) WITH ORDINALITY AS v(name,n)
LEFT JOIN lpmm_runtime_signals s ON s.name=v.name||'-market'
LEFT JOIN lpmm_runtime_signals h ON h.name=s.name||'-last-online' AND h.state='ONLINE'
 AND h.observed<=statement_timestamp()
ORDER BY v.n;
COMMIT;
"""


def lines(data):
    rows = [list(map(int, row.split(b"|"))) for row in data.splitlines()]
    if len(rows) != 4 or len(rows[0]) != len(TOTALS):
        raise ValueError
    for key, value in zip(TOTALS, rows[0]):
        if value < (-1 if key in UNKNOWN else 0):
            raise ValueError
        yield f"# TYPE lpmm_{key} gauge\nlpmm_{key} {value}"
    for key in ("market_up", "market_age_seconds"):
        yield f"# TYPE lpmm_{key} gauge"
        for name, (up, age) in zip(VENUES, rows[1:]):
            if up not in (0, 1) or age < -1:
                raise ValueError
            if key == "market_up":
                value = int(up and 0 <= age < 4000000)
            else:
                value = "-1" if age < 0 else f"{age // 1000000}.{age % 1000000:06d}"
            yield f'lpmm_{key}{{venue="{name}"}} {value}'


def collect(root):
    kind = "# TYPE lpmm_database_up gauge\nlpmm_database_up "
    try:
        args = [*svc.sql_command(svc.home(root), "lpmm_app"), "-v", f"installation={root}"]
        body = svc.run(args, root, "采集失败", timeout=3, payload=QUERY)
        return (kind + "1\n" + "\n".join(lines(body)) + "\n").encode()
    except (ValueError, OSError, svc.LocalError):
        return (kind + "0\n").encode()


class Handler(BaseHTTPRequestHandler):
    timeout = 4

    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path != "/metrics":
            self.send_error(404)
            return
        payload = collect(self.server.installation)
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
        self.send_header("Content-Length", str(len(payload)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(payload)


def server(root, port=9464):
    http = HTTPServer(("127.0.0.1", port), Handler)
    http.installation = svc.home(root)
    return http


if __name__ == "__main__":
    try:
        with server(Path(os.environ.get("LPMM_DEV_ROOT", svc.PROJECT / ".local/services"))) as listener:
            print("仅本机采集 http://127.0.0.1:9464/metrics", flush=True)
            listener.serve_forever()
    except KeyboardInterrupt:
        pass
    except (svc.LocalError, OSError):
        sys.exit("启动失败，请检查运行目录和端口 9464")
