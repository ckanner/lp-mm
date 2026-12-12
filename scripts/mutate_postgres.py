"""Run against a disposable test database. Overlays never change checked-in queries."""
from mutate_go import detect


def probe(package, file, before, after, test):
    detect(package, file, before, after, test, suite="tests/integration")


if __name__ == "__main__":
    db = "internal/gen/db"
    pg = "internal/adapters/postgres"
    probe(pg, "execution.go", "t.Side == venue.Buy, t.Quantity",
          "t.Side == venue.Sell, t.Quantity", "TestG0Capacity")
    probe(db, "execution.sql.go", "AND state='PENDING_SEND'",
          "AND state IN ('PENDING_SEND','SENDING')", "TestExecutionOneSendPermit")
    probe(db, "execution.sql.go", "AND limit_price=$8::text::numeric\n  AND state=",
          "AND limit_price<=$8::text::numeric\n  AND state=", "TestExecutionOneSendPermit")
    probe(db, "execution.sql.go", "AND $2::text::numeric=(\n",
          "AND $2::text::numeric>=(\n", "TestG0Disconnect")
    probe(db, "execution.sql.go", "AND filled=(SELECT COALESCE(sum(f.quantity),0)",
          "AND filled<=(SELECT COALESCE(sum(f.quantity),0)", "TestG0Disconnect")
    probe(db, "execution.sql.go", "AND price=$5::text::numeric",
          "AND price>=$5::text::numeric", "TestG0LateOutcomes")
    probe(db, "execution.sql.go", "THEN -1 ELSE 1 END >= $6::text::numeric",
          "THEN -1 ELSE 1 END >= $6::text::numeric * 0", "TestG0LateOutcomes")
    probe(pg, "execution.go", "if err == nil && (e.State == venue.Canceled ||",
          "if err == nil && (false ||", "TestG0LateOutcomes")
    probe(pg, "ledger.go", ' || r.DifferenceText != "0"', '',
          "TestLedgerAccountsAndCurrencyTrial")
    probe(db, "ledger.sql.go", 'b.debits-b.credits)::text AS rebuilt_text',
          'b.credits-b.debits)::text AS rebuilt_text', "TestLedgerAccountsAndCurrencyTrial")
    probe(db, "ledger.sql.go", 'AND owner_key=$4 AND subaccount=$5',
          'AND length($4::text)>0 AND subaccount=$5', "TestLedgerAccountsAndCurrencyTrial")
