"""Run against a disposable test database. Overlays never change checked-in queries."""
if __package__:
    from .mutate_go import detect
else:
    from mutate_go import detect


def probe(package, file, before, after, test):
    detect(package, file, before, after, test, suite="tests/integration")


def pg_window_uses(probe):
    sql, file = "internal/gen/db", "venue_window_store.sql.go"
    probe(sql, file, "t.account=p.account AND t.uid=p.uid", "true", "TestVenueWindowSharedReserve")
    probe(sql, file, "w.live_ticket=0 AND w.until_us", "w.until_us", "TestVenueWindowRetirement")
    probe(sql, file, "coalesce(w.blocked_until_us,0)", "0", "TestVenueWindowRetirement")
    probe(sql, file, "greatest(c.next_us,c.claimed_us+p.gap_us)", "c.claimed_us+p.gap_us", "TestVenueWindowRenewal")
    probe(sql, file, "venue_aliases.batch<>excluded.batch OR venue_aliases.uid=excluded.uid", "true", "TestVenueWindowRenewal")
    probe(sql, file, "orders_left=a.orders_left-t.orders_cost", "orders_left=a.orders_left", "TestVenueWindowSharedReserve")
    probe(sql, file, "s.at_us=w.observed_us", "true", "TestVenueWindowClock")
    probe(sql, file, " UPDATE venue_windows x SET observed_us=greatest(x.observed_us,s.at_us)", " UPDATE venue_windows x SET observed_us=s.at_us", "TestVenueWindowClockDenial/contended")
    probe(sql, file, "w.observed_us<w.until_us", "false", "TestVenueWindowClockDenial/inbound")
    probe(sql, file, "a.entity_id=$7", "a.entity_id<>'' AND $7::text<>''", "TestVenueWindowWire")
    probe(sql, file, "s.at_us>=w.blocked_until_us", "s.at_us>w.blocked_until_us", "TestVenueWindowBurst")
    probe("internal/adapters/cex", "client.go", "approval.endWrite()", "_ = approval", "TestVenueWindowDrain")
    probe(sql, file, "s.at_us<x.until_us", "s.at_us<=x.until_us", "TestVenueWindowHalt/late")
    pg, store = "internal/adapters/postgres", "venue_window_store.go"
    probe(pg, store, "w.ObservedUs + delayMS*1000", "w.AtUs + delayMS*1000", "TestVenueWindowClock")
    probe(pg, store, "if err := checkHedgeWrite(ctx, q, a.Control, a.Node, v); err != nil", "if err := error(nil); err != nil", "TestVenueWindowHalt/halt")
    probe("internal/adapters/cex", "client.go", "w.Store.ConfirmVenueWrite(ctx, w.Scope, r.ticket, *r.approval) != nil", "false", "TestVenueWindowHalt/retire")


def stable_settlement(probe):
    probe("internal/adapters/postgres", "orders_gate.go", "!orders.SettlementSupported(pair, v.Product.Settlement.Asset)", "false", "TestStableAdmission")
    probe("internal/adapters/postgres", "desk_view.go", " || !orders.SettlementSupported(row.Pair, p.Settlement.Asset)", "", "TestStableAdmission")
    probe("internal/adapters/postgres", "policy_frame.go", "!orders.SettlementSupported(o.Symbol, spec.Settlement.Asset) ||", "", "TestStableAdmission")
    probe("internal/app/checkup", "products.go", "!orders.SettlementSupported(p.Pair, p.Settlement)", "false", "TestStableAdmission")
    probe("internal/domain/orders", "routes.go", "VenueAvailable: len(a.Legs) > 0", "VenueAvailable: true", "TestStableDollarSettlement")
    probe("internal/adapters/postgres", "risk.go", "AnchorResidual: a.Anchor.Residual.String()", 'AnchorResidual: "0"', "TestStableDollarSettlement")


def client_ledger(probe):
    sql = "internal/gen/db"
    query = "registry.sql.go"
    probe(sql, query, "ce.counter_key=a.account_key", "false", "TestClientLedgerOffsetPayments/posted")
    probe(sql, query, "cc.evidence_id=ce.id", "false", "TestClientLedgerOffsetPayments/posted")
    probe(sql, query, "AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC' FOR UPDATE", "AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'", "TestClientLedgerOffsetPayments/posting")
    probe(sql, query, "sa.delta>0", "false", "TestClientLedgerObligation")
    probe(sql, query, "e.action='OPEN_CLIENT'", "e.action='NO_OPEN'", "TestClientLedgerOpening")
    probe(sql, query, "AND e.resource_id=a.owner_key", "", "TestClientLedgerOpening")
    probe(sql, query, "a.subaccount='UNALLOCATED' AND EXISTS(SELECT FROM registry_current_routes", "false AND EXISTS(SELECT FROM registry_current_routes", "TestClientLedgerRoute")
    probe(sql, query, "WHERE r.entity_id=a.entity_id AND r.institution_id", "WHERE r.institution_id", "TestClientLedgerRoute")
    probe(sql, query, "AND r.institution_id=a.owner_key", "", "TestClientLedgerRoute")
    probe(sql, query, "o.receive_currency=a.currency", "false", "TestClientLedgerObligation")
    probe(sql, query, "o.pay_currency=a.currency", "false", "TestClientLedgerObligation")
    probe(sql, query, "a.account_key=o.receive_account", "false", "TestClientLedgerObligation")
    probe(sql, query, "a.account_key=o.pay_account", "false", "TestClientLedgerObligation")
    probe(sql, "orders.sql.go", "WHERE active='false'", "WHERE false", "TestClientLedgerPriorStop")
    probe(sql, "orders.sql.go", "AND a.owner_key=p.institution_id AND a.currency=ANY(string_to_array(p.pair,'/'))", "AND a.owner_key=p.institution_id", "TestClientLedgerPriorStop")
    probe("internal/adapters/postgres", "orders_gate.go", "if err == nil && n == 1 {", "if false {", "TestClientLedgerRoute")
    probe(sql, "orders.sql.go", "(SELECT count(*) FROM slots)=4", "(SELECT count(*) FROM slots)>=3", "TestClientLedgerPartial")
    probe("internal/adapters/postgres", "registry.go", "if _, e := f.q.LockBoardQuote(ctx, s.Entity); e != nil {", "if e := error(nil); e != nil {", "TestClientLedgerFirstEdit/first-close")
    probe("internal/adapters/postgres", "registry.go", "if _, e := f.q.LockBoardQuote(ctx, s.Entity); e != nil {", "if e := error(nil); e != nil {", "TestClientLedgerFirstEdit/first-route")
    probe("internal/adapters/postgres", "registry.go", "if _, e := f.q.LockBoardQuote(ctx, s.Entity); e != nil {", "if e := error(nil); e != nil {", "TestClientLedgerFirstEdit/dictionary-between")
    probe(sql, "orders.sql.go", "subaccount='SETTLEMENT' AND active IS NOT NULL", "false", "TestClientLedgerPartial")
    probe("internal/adapters/postgres", "orders_gate.go", 'RequireClearing: g.profile != ""', 'RequireClearing: false', "TestClientLedgerManaged")
    probe(sql, "orders.sql.go", "a.subaccount='UNALLOCATED' OR a.account_key=p.definition", "a.subaccount='UNALLOCATED' OR a.subaccount='SETTLEMENT' AND a.account_key=p.definition", "TestClientLedgerManaged")
    probe(sql, "desk.sql.go", "OR 4=(SELECT count(*) FROM ledger_accounts", "OR 3<=(SELECT count(*) FROM ledger_accounts", "TestClientLedgerManaged")
    probe(sql, "checkup.sql.go", "4<>(SELECT count(*) FROM ledger_accounts", "3>(SELECT count(*) FROM ledger_accounts", "TestClientLedgerManaged")
    probe(sql, "policy_board.sql.go", "4<>(SELECT count(*) FROM ledger_accounts", "3>(SELECT count(*) FROM ledger_accounts", "TestClientLedgerManaged")
    probe("internal/adapters/postgres", "policy_frame.go", "|| o.MissingAccounts", "", "TestClientLedgerManaged")
    probe("internal/app/checkup", "products.go", "if policy.MissingAccounts {", "if false {", "TestClientLedgerManaged")


def trading_ledger(probe):
    sql = "internal/gen/db"
    for case in ("first-route", "first-close"):
        probe("internal/adapters/postgres", "registry.go", ' || x.Role == "TRADING"', "", "TestTradingLedgerFirstEdit/" + case)
    for file in ("orders.sql.go", "desk.sql.go", "checkup.sql.go", "policy_board.sql.go"):
        probe(sql, file, "AND a.category='TRADING'", "", "TestTradingLedgerManaged")
    probe(sql, "orders.sql.go", "WHERE rb.entity_id=p.entity_id AND to_jsonb(rb)->'ops_policy' IS NOT NULL", "WHERE false", "TestTradingLedgerPublish")
    probe(sql, "orders.sql.go", "OR (SELECT count(*) FROM slots WHERE subaccount<>'UNALLOCATED' AND active='true')=2", "OR true", "TestTradingLedgerPublish")
    probe(sql, "orders.sql.go", "WHERE a.entity_id=p.entity_id AND a.category='TRADING'", "WHERE a.category='TRADING'", "TestTradingLedgerPublish")
    probe(sql, "orders.sql.go", "AND a.owner_key=p.entity_id", "", "TestTradingLedgerManaged")
    probe(sql, "orders.sql.go", "a.account_key=p.definition->>'TradingAccount'", "a.account_key='desk'", "TestTradingLedgerManaged")
    probe(sql, "orders.sql.go", "AND 2=(SELECT count(*) FROM ledger_accounts", "AND 1<=(SELECT count(*) FROM ledger_accounts", "TestTradingLedgerManaged")
    probe(sql, "orders.sql.go", "AND to_jsonb(a)->>'registry_active'='true'", "", "TestTradingLedgerPriorStop")


def obligation_review(probe):
    probe("internal/gen/db", "ops_books.sql.go", "s.due_us<=p.now_us", "s.due_us<p.now_us", "TestBooksObligationCut")
    probe("internal/gen/db", "ops_books.sql.go", "receive_currency AS asset FROM overdue", "pay_currency AS asset FROM overdue", "TestBooksObligationCut")
    probe("internal/gen/db", "ops_books.sql.go", "pay_currency AS asset FROM overdue", "receive_currency AS asset FROM overdue", "TestBooksObligationCut")
    probe("internal/adapters/postgres", "ops_settlement.go", "o.ReviewReason = status.Review", "o.ReviewReason = r.Review", "TestOpsObligationReview/OVERDUE")
    probe("internal/adapters/postgres", "ops_settlement.go", "if x.Correction == \"\" && t.Reversal == \"\"", "if o.State != \"REVIEW\" && x.Correction == \"\" && t.Reversal == \"\"", "TestOpsObligationReview/EARLY_DELIVERY")
    probe("internal/adapters/postgres", "ops_settlement.go", "current.AllocationOnly = true", "current.AllocationOnly = true; current.ReviewReason = \"\"", "TestOpsObligationReview/DISPUTED")
    probe("internal/domain/settlement", "settlement.go", "s.Released = s.Review == \"\" && s.Received == s.Receivable && s.Delivered == s.Payable", "s.Released = s.Received == s.Receivable && s.Delivered == s.Payable", "TestOpsAllocation")
    probe("internal/app/operations", "accounts.go", "`json:\"dueAt,omitempty\"`", "`json:\"dueAt\"`", "TestOpsAllocationArchive")


def monitor_facts(probe):
    probe("internal/gen/db", "monitor.sql.go", "due_us<=$3::bigint", "due_us<$3::bigint", "TestMonitorFacts")
    probe("internal/gen/db", "monitor.sql.go", "receivable>received AS receive", "receivable>=received AS receive", "TestMonitorFacts")
    probe("internal/gen/db", "monitor.sql.go", "u.entity_id=$1::text AND u.locked", "u.locked", "TestMonitorFacts")
    probe("internal/gen/db", "monitor.sql.go", "FROM access_events WHERE entity_id=$1::text AND alert", "FROM access_events WHERE alert", "TestMonitorFacts")
    probe("internal/gen/db", "monitor.sql.go", "ORDER BY e.id DESC LIMIT 1", "ORDER BY e.id ASC LIMIT 1", "TestMonitorFacts")
    probe("internal/gen/db", "monitor.sql.go", "trim_scale(l.frozen)::text AS frozen", "'0'::text AS frozen", "TestMonitorDeposit")
    probe("internal/adapters/postgres", "monitor.go", "pgx.RepeatableRead", "pgx.ReadCommitted", "TestMonitorSnapshot")
    probe("internal/adapters/postgres", "monitor.go", "Batch: monitorLimit + 1", "Batch: monitorLimit", "TestMonitorOverflow")


def books_rebook(probe):
    probe("internal/gen/db", "ops_books.sql.go", "WHERE $12::text IN ('JOURNAL','OPERATION','HEDGE')", "WHERE $12::text IN ('OPERATION','HEDGE')", "TestBooksReplacementAllocation")
    probe("internal/gen/db", "ops_books.sql.go", "AND (SELECT e.customer_trade_id FROM position_events e\n        WHERE e.entity_id=h.entity_id AND e.journal_id=h.id) IS NOT NULL", "AND true", "TestBooksLegacyTrade")
    probe("internal/gen/db", "ops_books.sql.go", "h.book_kind=p.kind", "h.kind=p.kind", "TestBooksLegacyTrade")
    probe("internal/gen/db", "ops_books.sql.go", "AND $4::text<>'CUSTOMER_FILL'", "", "TestBooksLegacyTrade")
    probe("internal/gen/db", "ops_books.sql.go", "'Kind',h.book_kind", "'Kind',h.kind", "TestBooksLegacyTrade")
    probe("internal/gen/db", "ops_books.sql.go", "a.prior_id AS adjacent", "a.journal_id AS adjacent", "TestBooksReplacementTrail")
    probe("internal/gen/db", "ops_books.sql.go", "a.original_key||'|J-CASH-'||a.journal_id", "a.original_key||'|J-'||a.journal_id", "TestBooksReplacementTrail")
    probe("internal/gen/db", "ops_books.sql.go", "(to_jsonb(n)->>'prior_journal')::bigint=a.journal_id", "(to_jsonb(n)->>'prior_journal')::bigint<>a.journal_id", "TestBooksReplacementRace")
    probe("internal/gen/db", "ops_books.sql.go", "FROM origins d JOIN journal_links x", "FROM direct d JOIN journal_links x", "TestBooksReplacementAllocation")
    probe("internal/gen/db", "ops_books.sql.go", "e.journal_id=o.journal_id OFFSET 0", "false OFFSET 0", "TestBooksReplacementAllocation")
    probe("internal/gen/db", "ops_books.sql.go", "WHERE p.prior_id IS NOT NULL", "WHERE false", "TestBooksReplacementFX")
    probe("internal/gen/db", "ops_books.sql.go", "'J-CASH-'||p.prior_id,''", "'J-CASH-'||p.prior_id,'client'", "TestBooksReplacementTrail")
    probe("internal/gen/db", "ops_books.sql.go", "SELECT DISTINCT entity_id,root_id FROM candidates WHERE cash", "SELECT DISTINCT entity_id,id AS root_id FROM candidates WHERE cash", "TestBooksReplacementTrail")
    probe("internal/gen/db", "ops_books.sql.go", "to_jsonb(v)->>'prior_journal'", "v.body->>'prior_journal'", "TestBooksRegisteredMovement")


def board_stock(probe):
    probe('internal/gen/db', 'checkup.sql.go', "END),'{}'::jsonb)", "END),jsonb_build_object('USDT','1'))", 'TestBoardDepthStock')
    probe('internal/gen/db', 'checkup.sql.go', 'NOT i.refresh_required AND i.observed_us', 'i.observed_us', 'TestBoardStockCut/refresh')
    probe('internal/gen/db', 'checkup.sql.go', 'AND i.observed_us<=', 'AND 0<=', 'TestBoardStockCut/future')
    probe('internal/gen/db', 'checkup.sql.go', 'AND i.expires_us>', 'AND 9223372036854775807::bigint>', 'TestBoardStockCut/expired')
    probe('internal/gen/db', 'checkup.sql.go', 'WHERE (x.entity_id,x.venue,x.venue_account)=(i.entity_id,i.venue,i.venue_account)', 'WHERE false', 'TestBoardStockReview')
    probe('internal/gen/db', 'checkup.sql.go', 'least(i.available,a.balance)', 'i.available', 'TestBoardStockCut/ledger')
    probe('internal/gen/db', 'checkup.sql.go', 'least(i.available,a.balance)', 'a.balance', 'TestBoardStockCut/empty')
    probe('internal/gen/db', 'checkup.sql.go', 'AND h.held>0),0))::text END', 'AND h.held<0),0))::text END', 'TestBoardStockHold')
    probe('internal/gen/db', 'policy_board.sql.go', "END),'{}'::jsonb)", "END),jsonb_build_object('USDT','1'))", 'TestBoardDepthStock')
    probe('internal/gen/db', 'policy_board.sql.go', 'NOT i.refresh_required AND i.observed_us', 'i.observed_us', 'TestBoardStockCut/refresh')
    probe('internal/gen/db', 'policy_board.sql.go', 'AND i.observed_us<=', 'AND 0<=', 'TestBoardStockCut/future')
    probe('internal/gen/db', 'policy_board.sql.go', 'AND i.expires_us>', 'AND 9223372036854775807::bigint>', 'TestBoardStockCut/expired')
    probe('internal/gen/db', 'policy_board.sql.go', 'WHERE (x.entity_id,x.venue,x.venue_account)=(i.entity_id,i.venue,i.venue_account)', 'WHERE false', 'TestBoardStockReview')
    probe('internal/gen/db', 'policy_board.sql.go', 'least(i.available,a.balance)', 'i.available', 'TestBoardStockCut/ledger')
    probe('internal/gen/db', 'policy_board.sql.go', 'least(i.available,a.balance)', 'a.balance', 'TestBoardStockCut/empty')
    probe('internal/gen/db', 'policy_board.sql.go', 'AND h.held>0),0))::text END', 'AND h.held<0),0))::text END', 'TestBoardStockHold')


def movement_fee_currency(probe):
    test = "TestPaymentBankToVenueWithFeeAsset"
    probe("internal/app/movements", "command.go", "*c.Fee != *v.Fee", "c.Fee.Currency != v.Fee.Currency", test)
    probe("internal/app/movements", "plan.go", "accountKey{v.Expense, f.Currency}", "accountKey{v.Expense, v.Legs[0].Leg.Currency}", test)
    probe("internal/app/movements", "plan.go", "p.append(a, n.Neg())", "p.append(a, n)", test)
    probe("internal/gen/db", "ops_books.sql.go", "WHERE p.tab='fees' AND (p.cur='' OR p.cur=f.currency)", "WHERE p.tab='fees'", test)
    probe("internal/gen/db", "ops_books.sql.go", "AND (p.venue='' OR p.venue=f.venue)", "", test)


def exchange_ledgers(probe):
    probe("internal/gen/db", "recon.sql.go", "recon_spot_net($1,recon_material($1,$6))", "recon_spot_net_v33($1,recon_material($1,$6))", "TestReconExchangeTrading")
    probe("internal/gen/db", "recon.sql.go", "recon_spot_net($1,recon_material($1,$6))", "recon_material($1,$6)", "TestReconExchangeCommission")


def risk_boundaries(probe):
    probe("internal/adapters/postgres", "risk_control.go", "c, _ := in.Config.Fit(m)", "c := in.Config", "TestRiskBandAboveDollarLimit")
    probe("internal/adapters/postgres", "risk_control.go", '"band_tightened": d.BandTightened', '"band_tightened": false', "TestRiskBandAboveDollarLimit")
    probe("internal/gen/db", "risk.sql.go", " AND (instrument='USDT/USD')=$3::boolean", " AND $3::boolean IS NOT NULL", "TestWalletConvertDesk")
    probe("internal/gen/db", "ops_risk.sql.go", "THEN '，持仓带已按美元上限收紧' ELSE ''", "THEN '' ELSE ''", "TestRiskBandAboveDollarLimit")
    probe("internal/adapters/postgres", "orders_gate.go", "Short: o.High", "Short: o.Price", "TestWalletConvertDesk")
    probe("internal/domain/risk", "decision.go", 'd.Reason = "FLAT"', 'd.Reason = "IN_BAND"', "TestRiskCustomerFlatBeforePlanning")
    probe("internal/domain/risk", "decision.go", 'd.Reason = "IN_BAND"', 'd.Reason = "FLAT"', "TestRiskBandBothSides")
    probe("internal/domain/risk", "decision.go", "same, opposite = opposite, same", "same, opposite = d.Pending.Sell, d.Pending.Buy", "TestRiskMirrorPending/short")
    probe("internal/domain/risk", "decision.go", "in.Bid.Cmp(d.LimitPrice) < 0", "in.Bid.Cmp(d.LimitPrice) <= 0", "TestRiskProtectedPrices/sell-at-limit")
    probe("internal/domain/risk", "decision.go", "in.Ask.Cmp(d.LimitPrice) > 0", "in.Ask.Cmp(d.LimitPrice) > 1", "TestRiskProtectedPrices/buy-one-tick-high")
    probe("internal/domain/risk", "decision.go", "excess.Cmp(c.Minimum) >= 0", "excess.Cmp(c.Minimum) > 0", "TestRiskMinimumCrossing")
    probe("internal/domain/risk", "decision.go", "d.Mode = Forced", "d.Mode = Normal", "TestRiskForceAfterWait/98.99")
    probe("internal/domain/risk", "decision.go", "value.Cmp(c.MaxLossUSD.Neg()) <= 0", "value.Cmp(c.MaxLossUSD.Neg()) < 0", "TestRiskStopAtLoss")
    probe("internal/domain/risk", "decision.go", "usd.Cmp(l.MaxUSD) >= 0", "usd.Cmp(l.MaxUSD) > 0", "TestOrderNotionalRecovery/BUY")
    probe("internal/domain/orders", "routes.go", "change.Cmp(headroom) > 0", "change.Cmp(headroom) > 1", "TestOrderPortfolioContention/projected")


def fiat_legs(probe):
    probe("internal/domain/pricing", "exact.go", "return b.Bids", "return b.Asks", "TestFiatLegs/L01")
    probe("internal/domain/legs", "split.go", "if p.FXOp == catalog.Multiply {", "if false && p.FXOp == catalog.Multiply {", "TestFiatLegs/L02")
    probe("internal/domain/orders", "policy.go", "amount.ParsePositive(r.Amount, p.AmountScale)", 'amount.ParsePositive("", p.AmountScale)', "TestFiatLegs/L02")
    probe("internal/domain/legs", "split.go", "stable, err = cash.Div(p.AnchorRate, amount.MaxScale, amount.HalfEven)", "stable, err = prorate(q, tier.Spot.Rate)", "TestFiatLegs/L03")
    probe("internal/domain/catalog", "catalog.go", "at.UnixMicro() < w.End", "at.UnixMicro() <= w.End", "TestFiatLegsClosed")
    probe("internal/domain/catalog", "catalog.go", "if !p.Hours.Open(now) {", "if false && !p.Hours.Open(now) {", "TestFiatBooksAfterHours")
    probe("internal/gen/db", "ops_trace.sql.go", "a.revision=l.revision", "a.revision>=l.revision", "TestFiatLegs/L06")
    probe("internal/app/broker", "profile.go", "cash(quote, value) &&", "(cash(quote, value) || true) &&", "TestFiatLegs/L06")


def credit_settlement(probe):
    probe("internal/domain/capacity", "policy.go", "after.Cmp(s.Near) > 0", "after.Cmp(s.Near) >= 0", "TestCapacityWitness/S01")
    probe("internal/domain/capacity", "policy.go", "err != nil || after.Cmp(s.Ceiling) > 0", "err != nil", "TestCapacityWitness/S01-hard")
    probe("internal/domain/capacity", "policy.go", "mult, _ := parse(p.Multiplier)", 'mult, _ := parse("4")', "TestCapacityWitness/S02")
    case = "TestSettlementHKDMirror/SELL"
    probe("internal/domain/pricing", "exact.go", "if (e.side == Buy) == (e.plan.FXOp == catalog.Divide) {",
          "if e.side == Buy && e.plan.FXOp == catalog.Divide {", case)
    probe("internal/gen/db", "settlement.sql.go", "SELECT sum(a.delta) FROM settlement_actions a WHERE a.entity_id=e.entity_id AND a.evidence_id=e.id",
          "SELECT sum(a.delta) FROM settlement_actions a WHERE a.entity_id=e.entity_id AND a.evidence_id=e.id AND a.action='RECEIVE'", case)
    probe("internal/adapters/postgres", "settlement.go", "if a.change.Action == settlement.Deliver {",
          "if a.change.Action == settlement.Deliver && s.Delivered.Sign() == 0 {", case)


def expiry_matrix(probe):
    case = "TestBandPendingAtExpiry/remaining"
    probe("internal/app/hedge", "plan.go", "if !eligible(p.Intent, d, minimum) {",
          "if d.Mode == risk.Expired || !eligible(p.Intent, d, minimum) {", case)
    probe("internal/app/hedge", "dispatch.go", "reply, err = d.Sender.SendOnce(bounded, o)",
          "reply, err = d.Sender.SendOnce(bounded, o); if reply.State == venue.Filled { _, _ = d.Sender.SendOnce(bounded, o) }", case)
    probe("internal/gen/db", "hedge_reports.sql.go", "WHERE h.entity_id=$1 AND h.plan_id=$2 AND h.asset=$3",
          "WHERE h.entity_id=$1 AND (h.plan_id=$2 OR $5::text::numeric=0) AND h.asset=$3", case)
    probe("internal/domain/risk", "decision.go", "d.Target = excess.Max(expired).Min(n)", "both, _ := excess.Add(expired); d.Target = both.Min(n)", "TestBandOverlapAtExpiry/normal")
    probe("internal/domain/risk", "decision.go", "remaining, _ := d.Target.Abs().Sub(same)", "if d.StopLatched { same = amount.Decimal{} }; remaining, _ := d.Target.Abs().Sub(same)", "TestBandOverlapAtExpiry/stop")
    probe("internal/adapters/postgres", "risk_control.go", "wake := optionalMicros(d.DueAt)", "wake := optionalMicros(d.DueAt); if d.Reason == \"BELOW_MINIMUM\" { wake = 0 }", "TestBandOverlapAtExpiry/minimum")
    probe("internal/domain/risk", "decision.go", "if in.Halted {", "if in.Halted && !d.StopLatched {", "TestBandOverlapAtExpiry/halt")


def pending_payments(probe):
    probe("internal/gen/db", "ops_movements.sql.go", "FROM ops_pending_payments u JOIN", "FROM ops_movement_proofs u JOIN", "TestPendingMovementsLifecycle")
    probe("internal/gen/db", "ops_movements.sql.go", "max(u.recorded_at)", "min(u.recorded_at)", "TestPendingMovementsGroups")
    probe("internal/gen/db", "ops_movements.sql.go", "HAVING count(DISTINCT p.proof)=", "HAVING count(*)>0 OR count(DISTINCT p.proof)=", "TestPendingMovementsIncomplete")
    probe("internal/gen/db", "ops_movements.sql.go", "e.item->>'Counter',", "''::text,", "TestPendingMovementsPaging")
    probe("internal/gen/db", "ops_movements.sql.go", """string_agg(g.token,'' ORDER BY g.token COLLATE "C")""", "count(*)::text", "TestPendingMovementsPaging")
    probe("internal/gen/db", "ops_movements.sql.go", "t.token COLLATE \"C\" DESC", "t.token COLLATE \"C\" ASC", "TestPendingMovementsPaging")


def preview_fiat(probe):
    probe("internal/app/checkup", "check.go", 'fingerprint([]string{"preview", out.Revision, in.SimulatedCurrency})', 'fingerprint([]string{"preview", out.Revision})', "TestCheckupPreviewFiat")
    probe("internal/app/checkup", "products.go", 'if c.in.SimulatedCurrency != "" && !target {', 'if false && !target {', "TestCheckupPreviewFiat")
    probe("internal/app/checkup", "products.go", "if policy.MissingAccounts {", 'if policy.MissingAccounts && c.in.SimulatedCurrency == "" {', "TestCheckupPreviewCustomers")
    probe("internal/adapters/postgres", "checkup.go", 'if e == checkup.ErrNotCandidate {\n\t\tif c.Last != "" {', 'if e == checkup.ErrNotCandidate {\n\t\tif false {', "TestCheckupPreviewFiat")
    probe("internal/app/checkup", "products.go", "c.banks[quote] && !slices.Contains(approved.BankCurrencies, quote)", 'c.in.SimulatedCurrency == "" && c.banks[quote] && !slices.Contains(approved.BankCurrencies, quote)', "TestCheckupPreviewBank")
    probe("internal/app/checkup", "check.go", 'case "CUSTOMER_LIMIT", "NO_RECIPIENT", "POSITION_BAND",', 'case "POSITION_LIMIT", "CUSTOMER_LIMIT", "NO_RECIPIENT", "POSITION_BAND",', "TestCheckupPreviewRisk")


def approved_pair(probe):
    probe("internal/adapters/postgres", "policy_setup.go", "if f.describe(b.Entity) != nil {", "if f.describe(b.Entity) != nil && false {", "TestPairSetupDetailBudget")
    probe("internal/adapters/postgres", "policy_setup.go", "f.SetFiat(ctx, s.Entity, x.Currency, false, 0, s.Actor)", "f.SetFiat(ctx, s.Entity, x.Currency, true, 0, s.Actor)", "TestPairSetup/USD")
    probe("internal/gen/db", "policy_board.sql.go", "AND t.institution_id=x.v->>'Party' AND t.pair=x.v->>'Pair'", "AND t.institution_id=x.v->>'Party' AND t.subject_id=x.v->>'Party' AND t.pair=x.v->>'Pair'", "TestPairSetupPriorFacts/orphan")
    probe("internal/adapters/postgres", "ops.go", "err != nil || !setupGranted(s, stored.setupGrants)", "err != nil && !setupGranted(s, stored.setupGrants)", "TestPairSetupAuthority")
    probe("internal/adapters/postgres", "policy_apply.go", "SetupUntil: b.setupUntil", "SetupUntil: 0", "TestPairSetupExpiry")
    probe("internal/adapters/postgres", "policy_setup.go", "usable && c.Accounts && customer.Enabled", "usable && customer.Enabled", "TestPairSetupDependenciesMissing/clearing")
    probe("internal/adapters/postgres", "policy_setup.go", "if fiat.Enabled {", "if false {", "TestPairSetupDependencies/switch")


def customer_to_ledger(probe):
    probe("internal/adapters/postgres", "ops_settlement.go", "Gap: state.Deficit.String()", 'Gap: "0"', "TestCapacityDowngrade/order")
    probe("internal/adapters/postgres", "orders_quote.go", "t.board != g.boardRevision || ", "", "TestCapacityDowngrade/rating")
    probe("internal/adapters/postgres", "capacity.go", "Rating: p.Rating, Multiplier: p.Multiplier", 'Rating: "A", Multiplier: "4"', "TestCapacityDowngrade/rating")
    probe("internal/domain/pricing", "exact.go", "cmp := price.Cmp(chosen.price)", "a, _ := new(big.Rat).SetString(string(level.UnitCost)); b, _ := new(big.Rat).SetString(string(chosen.level.UnitCost)); cmp := a.Cmp(b)", "TestTwoBookChoice/AB/BUY")
    probe("internal/domain/pricing", "exact.go", "ticks(cost.Mul(cost, factor), e.plan.PriceScale, e.side == Buy)", "ticks(cost.Mul(cost, factor), e.plan.PriceScale, false)", "TestTwoBookChoice/BA/BUY")
    probe("internal/adapters/postgres", "orders_quote.go", "l.ExtraBPS.String(), l.SpreadSource, l.Spot", "l.ExtraBPS.String(), pricing.PairDefault, l.Spot", "TestTwoBookChoice/B-first-in-lock-order/SELL")
    probe("internal/adapters/postgres", "hedge_reports.go", 'p.Expense, x.FeeAsset, "D", x.Fee.String()', 'p.Trading, x.FeeAsset, "D", x.Fee.String()', "TestLedgerIncome")
    probe("internal/app/hedge", "report.go", "spent, _ = spent.Add(cost)", "spent = cost", "TestLedgerIncome")
    probe("internal/adapters/postgres", "hedge_reports.go", ", Fee: x.Fee, FeeCurrency: x.FeeAsset}", "}", "TestLedgerIncome")
    probe("internal/adapters/postgres", "policy_runtime.go", "src.FeeRate != x.FeeRate.String() || ", "", "TestLedgerIncome")


def bank_privacy(probe):
    probe("internal/app/registry", "prepare.go", "replayOnly: true", "replayOnly: false", "TestRegistryUpgradeReplay")
    probe("internal/adapters/postgres", "ops.go", 'digest != "" && row.Fingerprint != digest', 'false && row.Fingerprint != digest', "TestRegistryUpgradeReplay")
    probe("internal/adapters/postgres", "registry_read.go", "redact(&items[i])", "", "TestRegistryHistoricalPrivacy")
    probe("internal/adapters/postgres", "ops_system.go", "OldValue: x.publicValue(x.OldValue)", "OldValue: x.OldValue", "TestRegistryHistoricalPrivacy")
    probe("internal/adapters/postgres", "registry.go", "registry.PublicName(changed.Previous)", "changed.Previous", "TestRegistryHistoricalPrivacy")


def trade_audit(probe):
    test = 'TestOpsTradeAudit'
    go = pg = 'internal/adapters/postgres'
    db = 'internal/gen/db'
    sql = 'ops_trade_audit.sql.go'
    probe(pg,'desk.go','rejectionCode(in.Task, err)','desk.Rejection(err)','TestQuoteRejection')
    probe(pg,'orders_gate.go','!b.ValidUntil.IsZero() && !at.Before(b.ValidUntil)','!at.Before(b.ValidUntil)','TestQuoteRejection')
    probe(pg,'orders_quote.go','quoteRefusal{err, quoteDirection}','err','TestQuoteRejection')
    probe(go, "ops_system.go", ' || q.Scope == "trading" && !s.Has("RISK_READ")', "", test)
    probe(db, sql, "WHERE a.entity_id=$1::text AND (q.quote_id", "WHERE (q.quote_id", test)
    probe(db, sql, " OR q.parent_id=$4", "", test)
    probe(db, sql, "q.snapshot->>'PriorPrice'", "q.snapshot#>>'{Levels,0,Price}'", test)
    probe(db, sql, "(m.stamp,m.row_id)<(", "(m.stamp,m.row_id)<=(", test)
    probe(go, "ops_system.go", "c.Mark != records[0].Mark", "false", test)
    probe(go, 'ops_system.go', 'Reason: x.publicReason()', 'Reason: x.Reason', test)
    probe(go, 'orders_gate.go', 'if !c.Valid(g.Controls[symbol].Position.Key, g.At) {', 'if !c.Valid(g.Controls[symbol].Position.Key, g.At) { if len(g.Controls)>1 { return orders.ErrUnavailable }', 'TestOrderFXQuoteAndLegs')


def quote_audit_journey(probe):
    test = "TestQuoteAuditJourney"
    http = "internal/adapters/httpapi"
    probe(http, "desk.go", "Code: code, RequestId: r.RequestID", 'Code: "QUOTE_DIRECTION_LIMIT", RequestId: r.RequestID', test)
    probe("internal/adapters/postgres", "desk.go", "ref := req.RequestID", "ref := scope.Subject", test)
    probe(http, "ops_console.go", 'case "resourceId", "key":\n\t\t\tq.ResourceID = v', 'case "resourceId", "key":\n\t\t\tcontinue', test)
    probe("internal/gen/db", "ops_trade_audit.sql.go", "OR a.reference=$4 ", "", test)


def dollar_warnings(probe):
    probe('internal/adapters/postgres', 'policy_apply.go', 'p.LongUSD = value', 'p.ShortUSD = value', 'TestNetUSDBoard')
    probe('internal/adapters/postgres', 'policy_apply.go', 'p.ShortUSD = value', 'p.LongUSD = value', 'TestNetUSDBoard')
    probe('internal/domain/orders', 'routes.go', 'next.Cmp(long) > 0 && next.Cmp(g.NetUSD) > 0', 'false', 'TestNetUSDBoard')
    probe('internal/domain/orders', 'routes.go', 'next.Cmp(short.Neg()) < 0 && next.Cmp(g.NetUSD) < 0', 'false', 'TestNetUSDBoard')
    probe('internal/gen/db', 'ops_risk.sql.go', 'WHERE $3::boolean AND entity_id=$1', 'WHERE ($3::boolean OR true) AND entity_id=$1', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', 'WHERE $3::boolean AND entity_id=$1', 'WHERE $3::boolean', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', 'JOIN trading_policies p ON p.entity_id=$1', 'JOIN trading_policies p ON true', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', 'ORDER BY institution_id DESC,subject_id DESC,pair DESC,revision DESC', 'ORDER BY institution_id DESC,subject_id DESC,pair DESC,revision ASC', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', 'DISTINCT ON (institution_id,subject_id,pair)', 'DISTINCT ON (institution_id)', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', 'f ON f.enabled', 'f ON true', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', "i ON i.definition->>'Enabled'='true'", 'i ON true', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', "SELECT DISTINCT p.definition->>'LongUSD'", "SELECT p.definition->>'LongUSD'", 'TestNetUSDWarning')
    probe('internal/adapters/postgres', 'ops_recon.go', 'f.readRiskFrame(ctx, s.Entity, true)', 'f.readRiskFrame(ctx, s.Entity, false)', 'TestNetUSDWarning')
    probe('internal/adapters/postgres', 'ops_risk.go', 'dollarWarnings(&r, summary.OwnUSD, summary.USDLimits)', '', 'TestNetUSDWarning')
    probe('internal/gen/db', 'ops_risk.sql.go', "CASE WHEN EXISTS(SELECT FROM current_risk r WHERE r.instrument<>'USDT/USD') THEN e.own::text END", 'e.own::text', 'TestTraderRiskFrame')
    # A conversion neither uses up nor frees the dollars of the institutions.
    probe('internal/gen/db', 'orders.sql.go', " AND left(account_key,7)<>'wallet:'\n AND category", '\n AND category', 'TestWalletConvertNetUSD')
    probe('internal/gen/db', 'ops_risk.sql.go', "sum(balance) FILTER(WHERE left(account_key,7)<>'wallet:')", 'sum(balance)', 'TestWalletConvertNetUSD')


def deposit_details(probe):
    probe('internal/adapters/postgres', 'ops_settlement.go', 'Purpose: v.Purpose', 'Purpose: "RECEIPT"', 'TestOpsDepositPages')
    probe('internal/adapters/postgres', 'ops_settlement.go', 's.Has("CASH_READ") && s.AllAccounts', 's.Has("CASH_READ")', 'TestOpsDepositPages')
    probe('internal/adapters/postgres', 'ops_settlement.go', 'if len(lots) == 1 {', 'if len(lots) >= 1 {', 'TestOpsDepositPages')
    probe('internal/adapters/postgres', 'ops_settlement.go', 'Frozen: l.Frozen', 'Frozen: l.Paid', 'TestOpsDepositPages')


def dual_venue(probe):
    spot = "TestDualVenue/spot-reply-lost"
    fx = "TestDualVenue/fx-link-lost"
    pg = "internal/adapters/postgres"
    db = "internal/gen/db"
    app = "internal/app/hedge"
    probe(db, "hedges.sql.go", "FROM pending_hedges", "FROM (SELECT * FROM pending_hedges WHERE plan_id<>0) AS spot_only", fx)
    probe(app, "report.go", 'return stop(prev, Verify, "NO_EVIDENCE")', 'return stop(prev, Acknowledged, "NO_EVIDENCE")', spot)
    probe(pg, "broker_reports.go", 'input.Outcome = "STATUS"', 'input.Outcome = "APPLIED"', fx)
    probe(pg, "hedge_reports.go", "Held: u.Held.String(), Spent: u.Spent.String()", "Held: u.Held.String(), Spent: u.Held.String()", spot)
    probe(pg, "broker_reports.go", "Expense: e.Expense}", "Expense: e.Trading}", spot)
    probe(app, "report.go", 'a.Outcome, a.Reason = Duplicate, "UNCHANGED"', 'a.Outcome, a.Reason = Verify, "UNCHANGED"', fx)
    probe(db, "ops_trace.sql.go", "WHERE m.outcome='APPLIED' AND m.event_type='F'", "WHERE m.outcome IN ('APPLIED','DUPLICATE') AND m.event_type='F'", spot)
    probe(db, "ops_trace.sql.go", "trim_scale(r.in_flight)::text AS held", "trim_scale(r.filled)::text AS held", fx)


def anchor_settlement(probe):
    case = "TestAnchorSettlement"
    pg = "internal/adapters/postgres"
    probe(pg, "risk.go", "CashRounding: a.CashRounding.String()", "CashRounding: a.Anchor.Residual.String()", case)
    probe(pg, "risk.go", "AnchorUSD: a.Anchor.USD.String()", "AnchorUSD: a.Amount.String()", case)
    probe(pg, "risk.go", "Residual: l.Residual.String()", "Residual: a.CashRounding.String()", case)
    probe(pg, "risk.go", "Source: l.Source})", "Source: tier.Spot})", case)
    probe(pg, "settlement.go", "debit, credit = s.payAccount, p.CounterKey", "debit, credit = p.CounterKey, s.payAccount", case)
    probe("internal/domain/settlement", "settlement.go", 's.Released = s.Review == "" && s.Received == s.Receivable && s.Delivered == s.Payable', 's.Released = s.Review == "" && s.Received == s.Receivable && s.Delivered.Sign() > 0', case)


def pair_and_expiry(probe):
    paired = "TestDualPairDay/BTC-first"
    pg = "internal/adapters/postgres"
    db = "internal/gen/db"
    probe("internal/domain/capacity", "limits.go", "cash.Round(scale, amount.Ceiling)", "cash.Round(scale, amount.HalfEven)", paired)
    probe(db, "capacity.sql.go", "DO UPDATE SET ceiling=0", "DO UPDATE SET ceiling=0,used=0", paired)
    probe(db, "ops_settlement.sql.go", "AND a.business_day=(m.at AT TIME ZONE (g.policy->>'Zone'))::date", "AND true", paired)
    probe(pg, "capacity.go", "FX: d.Valuation, Pair: d.Pair", "FX: capacity.Valuation{}, Pair: d.Pair", paired)
    probe(pg, "capacity.go", "zone = b.Limits.Zone", 'zone = "UTC"', "TestDualPairDay/ETH-first")
    probe(pg, "capacity.go", "ceiling := b.State.Ceiling.String()", "ceiling := b.Policy.Absolute", "TestDualPairDay/ETH-first")

    case = "TestBandPendingAtExpiry/remaining"
    probe(db, "write_gate.sql.go", "AND o.state='SENDING'", "AND o.state='FILLED'", case)
    probe(db, "hedges.sql.go", "$3,$4,$5,$6,$7::text::numeric",
          "$3,$4,CASE WHEN $14::text='EXPIRED' THEN 'H-' || repeat('a',34) ELSE $5::text END,$6,$7::text::numeric", case)
    probe(db, "hedges.sql.go", "FROM pending_hedges",
          "FROM (SELECT p.* FROM pending_hedges p WHERE NOT EXISTS (SELECT FROM hedge_dispatches d JOIN hedge_reports h USING(entity_id, order_id) WHERE d.entity_id=p.entity_id AND d.plan_id=p.plan_id AND h.outcome='ACK')) AS visible", case)
    probe(db, "hedges.sql.go", "FROM pending_hedges",
          "FROM (SELECT p.* FROM pending_hedges p WHERE EXISTS (SELECT FROM venue_orders o WHERE o.entity_id=p.entity_id AND o.plan_id=p.plan_id)) AS visible", case)
    probe(db, "risk.sql.go", "wake_us>0 AND wake_us<=$2", "wake_us>0 AND wake_us<$2", case)
    probe("internal/domain/risk", "decision.go", "d.Target.Abs().Sub(same)", "d.Target.Abs().Sub(opposite)", case)
    probe("internal/domain/risk", "decision.go", "same.Cmp(d.Net.Abs()) > 0",
          "d.Net.Sign() != 0 && same.Cmp(d.Net.Abs()) > 0", "TestBandPendingAtExpiry/flat")


def deposit_opening(probe):
    pg = "internal/adapters/postgres"
    probe(pg, "client_opening.go", "for _, asset := range deposits {", "for _, asset := range x.Assets {", "TestClientDepositDimensions")
    probe(pg, "client_opening.go", "if !out.Replay {", "if true {", "TestClientDepositDimensions")
    probe(pg, "client_opening.go", "s.Entity, account, true", "s.Entity, account, false", "TestClientDepositLegacy")
    probe("internal/gen/db", "client_opening.sql.go", "HAVING count(a.id)<>1 OR NOT", "HAVING false AND NOT", "TestClientDepositLegacy")
    order = "TestClientDepositOrder/fresh"
    probe("internal/gen/db", "registry.sql.go", "AND r.resource=$2", "AND r.resource=$2 AND r.kind<>'MARGIN'", order)
    probe("internal/app/movements", "plan.go", "Amount: value.String()", "Amount: value.Abs().String()", order)
    probe("internal/domain/capacity", "policy.go", "factor, _ := parse(d.Factor)", "factor, _ := parse(d.Rate)", order)
    probe(pg, "funding.go", "_, err = f.RevalueCapacity(ctx, p.Entity, p.Institution)", "", order)
    probe(pg, "ops_settlement.go", '(v.Purpose != "DEPOSIT" || s.Has("DEPOSIT_ALLOCATE"))', "true", order)
    probe(pg, "ops_policy.go", "p.Rating, p.Multiplier = value, choices[value]", "p.Rating, p.Multiplier = value, choices[p.Rating]", order)
    probe(pg, "orders_quote.go", "t.board != g.boardRevision || ", "", order)
    probe(pg, "settlement.go", "if p.Kind == string(funding.Deposit) {", "if false {", order)
    probe(pg, "settlement.go", "if _, err := f.RevalueCapacity(ctx, a.Entity, a.Institution); err != nil {\n\t\t\treturn 0, err\n\t\t}", "", order)


def lifecycle_funds(probe):
    case = "TestLifecycleFundsAndHedge"
    probe("internal/adapters/postgres", "ops_settlement.go", "Available: state.Available.String()", "Available: state.Ceiling.String()", case)
    probe("internal/adapters/postgres", "ops_settlement.go", "Asset: p.Currency, Capacity: c", 'Asset: "USDT", Capacity: c', case)
    probe("internal/domain/settlement", "settlement.go", 's.Released = s.Review == "" && s.Received == s.Receivable && s.Delivered == s.Payable', 's.Released = s.Review == "" && s.Received == s.Receivable', case)
    probe("internal/domain/risk", "decision.go", "remaining, _ := d.Target.Abs().Sub(same)", "remaining, _ := d.Target.Abs().Sub(amount.Decimal{})", case)
    probe("internal/app/hedge", "report.go", "cap, _ := p.FeeCap.Sub(fee)", "cap := p.FeeCap", case)
    probe("internal/adapters/postgres", "hedge_reports.go", 'fees = []Entry{{p.Expense, x.FeeAsset, "D", x.Fee.String()}, {p.Inventory, x.FeeAsset, "C", x.Fee.String()}}', "fees = nil", case)
    probe("internal/gen/db", "hedges.sql.go", "SELECT trim_scale(LEAST(i.available,a.balance)-COALESCE", "SELECT trim_scale(i.available-COALESCE", case)
    probe("internal/app/hedge", "report.go", 'a.Outcome, a.Reason = Duplicate, "UNCHANGED"', 'a.Outcome, a.Reason = Applied, "UNCHANGED"', case)
    for file, before, after in [
        ("hedge_reports.sql.go", "SET wake_us=LEAST(NULLIF(wake_us,0),(extract(epoch FROM clock_timestamp())*1000000)::bigint)", "SET wake_us=0"),
        ("ops_trace.sql.go", "trim_scale(r.quantity)::text AS requested",
         "trim_scale(CASE WHEN r.state='CANCELED' THEN r.filled ELSE r.quantity END)::text AS requested"),
        ("ops_trace.sql.go", "journal_id,'J-CASH-'||original FROM settled", "journal_id,'J-CASH-'||journal_id FROM settled"),
        ("ops_trace.sql.go", "'S-'||obligation,currency,trim_scale(amount)", "'S-'||(obligation+1),currency,trim_scale(amount)"),
        ("ops_settlement.sql.go", "'journal','J-'||a.journal_id,'amount'", "'journal','J-'||p.original,'amount'"),
    ]:
        probe("internal/gen/db", file, before, after, case)


def lifecycle_credit(probe):
    # OC16. The switch stops new credit, and nothing that was accepted before.
    case, pg = "TestLifecycleCreditSwitchedOff/trader", "internal/adapters/postgres"
    probe(pg, "orders_gate.go", "s.DepositOnly && b.Policy.Mode == capacity.Credit", "false && b.Policy.Mode == capacity.Credit", case)
    probe(pg, "desk_view.go", "	var v dealerView\n	v.Pair,", "	var v dealerView\n	s.DepositOnly = false\n	v.Pair,", case)
    probe(pg, "orders_place.go", "s = observe().WithMarket(s)", "s = observe().WithMarket(s)\n			s.DepositOnly = false", case)
    probe(pg, "write_gate.go", "		return venue.ErrUnavailable", "		return map[bool]error{true: venue.ErrUnavailable}[p.OrderID < 0]", case)


def lifecycle_late(probe):
    case = "TestLifecycleLateFillAndRecon"
    probe("internal/app/hedge", "report.go", "a.Terminal = e.State", "a.Terminal = prev.Terminal", case)
    probe("internal/app/hedge", "report.go", "if !known[f.TradeID] {", "if !known[f.TradeID] && prev.Filled.Sign() == 0 {", case)
    probe("internal/domain/recon", "recon.go", " || s.CutUS != c.At.UnixMicro()", "", case)
    probe("internal/app/reconboard", "command.go", "l.Expected == x.Corrected", 'x.Corrected != ""', case)
    probe("internal/gen/db", "ops_trace.sql.go", "ORDER BY ('B-'||b.id=$1::text) DESC,", "ORDER BY ('B-'||b.id=$1::text) ASC,", case)
    probe("internal/adapters/postgres", "orders_place.go", 'FillID: "F" + strconv.FormatInt(fillID, 10)', 'FillID: "F999"', case)
    probe("internal/adapters/postgres", "ops_settlement.go", 'UsageID: "U-" + opNumber(r.HoldID)', 'UsageID: "U-999"', case)
    probe("internal/gen/db", "recon.sql.go", "recon_spot_net($1,recon_material($1,$6))", "recon_spot_net_v33($1,recon_material($1,$6))", case)


def trader_risk_times(probe):
    for before, after in [
        ("lot_clock.first_opened", "(p.lots->0->>'Opened')::bigint"),
        ("min((l->>'Due')::bigint)", "max((l->>'Due')::bigint)"),
        ("coalesce(o.since_us,lot_clock.first_opened,a.at_us)", "coalesce(lot_clock.first_opened,o.since_us,a.at_us)"),
        ("::bigint,p.planned_us)", "::bigint,NULL)"),
    ]:
        probe("internal/gen/db", "ops_risk.sql.go", before, after, "TestTraderRiskLateLots")
    probe("internal/gen/db", "ops_risk.sql.go", "h.active AND pair IN", "pair IN", "TestTraderRiskFrame")
    probe("internal/gen/db", "risk.sql.go", " AND (instrument='USDT/USD')=$3::boolean", " AND NOT $3::boolean AND instrument<>'USDT/USD'", "TestConversionPosition")
    probe("internal/gen/db", "ops_risk.sql.go", "FROM current_risk WHERE instrument<>'USDT/USD')", "FROM current_risk)", "TestConversionPosition")
    probe("internal/gen/db", "ops_risk.sql.go", "CASE WHEN r.instrument='USDT/USD' THEN h.pair ELSE r.instrument END", "r.instrument", "TestConversionPosition")
    probe("internal/adapters/postgres", "orders_gate.go", "Short: o.High, Source: o.Origin", "Short: o.Price, Source: o.Origin", "TestConversionPosition")


def item_stamps(probe):
    probe("internal/adapters/postgres", "policy_frame.go", 'RuleStamps: resource == "rules"', "RuleStamps: true", "TestBoardStampReadScope")
    for before, after, test in [
        ("val IS DISTINCT FROM previous_value", "true", "TestBoardItemStamps"),
        ("c.revision<=s.revision", "true", "TestBoardTemplateStamps"),
        ("jsonb_build_array(s.doc->'Rating',s.doc->'Multiplier')", "s.doc->'Rating'", "TestBoardBudgetStamps"),
        ("cal.selected->'MaxLevels'", "null", "TestBoardProfileStamps"),
        ("expected=to_jsonb(preceding_version)", "true", "TestBoardStampGap"),
        ("WHEN imported THEN profile->'Expected'", "WHEN imported THEN to_jsonb(revision-1)", "TestBoardStampImportJump"),
        ("e.source_revision=d.revision::text", "true", "TestBoardStampUnboundSource"),
        ("e.changed_us>=d.prior_us", "true", "TestBoardStampUnboundSource"),
        ("THEN 'QUOTE_TEMPLATE' ELSE kind", "THEN kind ELSE kind", "TestBoardStampLegacy"),
    ]:
        probe("internal/gen/db", "policy_board.sql.go", before, after, test)


def calendar_stamps(probe):
    probe("internal/adapters/postgres", "policy_fields.go", "v == o.calendar.Schedule", "false",
          "TestRuleHistoryAtomicLimit")
    probe("internal/adapters/postgres", "policy_detail.go", "row, _ := json.Marshal(budget)", "row, _ := json.Marshal(f.Rule)",
          "TestBoardStampDetailBudget")


def stop_stamps(probe):
    for before, after in [
        ("p.stopped<>$1::boolean", "p.stopped=$1::boolean"),
        ("jsonb_build_object('stop_origin',a.detail->'stop_origin')", "'{}'::jsonb"),
    ]:
        probe("internal/gen/db", "risk.sql.go", before, after, "TestBoardStampRiskTransitions")
    for before, after in [
        ("a.entity_id=$1 AND a.id>0", "a.id>0"),
        ("x.instrument=p.instrument AND x.latched=p.stopped", "x.latched=p.stopped"),
        ("x.instrument=p.instrument AND x.latched=p.stopped", "x.instrument=p.instrument"),
        ("w.depth<64", "w.depth<65"),
        ("AND NOT w.restored", ""),
        ("w.latched OR w.restored", "true"),
        ("b.id=w.prior_id AND b.instrument=w.instrument", "b.id=x.id AND b.instrument=w.instrument"),
    ]:
        probe("internal/gen/db", "policy_board.sql.go", before, after, "TestBoardStampRiskHistory")


def board_depth(probe):
    for file in ("checkup.sql.go", "policy_board.sql.go"):
        for before, after, test in [
            ("(cap.schedule->>'MaxLevels')::int", "1000", "TestBoardDepthSignal"),
            ("jsonb_array_length(b.levels->'Bids')", "1", "TestBoardDepthSides"),
            ("LEFT JOIN market_books b USING(venue,pair,generation,sequence_no)",
             "LEFT JOIN market_books b USING(venue,pair)", "TestBoardDepthCut"),
            ("(h.definition->>'MaxLevels')::int", "1000", "TestBoardDepthFeed"),
        ]:
            probe("internal/gen/db", file, before, after, test)


def checkup_anchors(probe):
    for before, after, test in [
        ("p.definition #>> '{Settlement,Lower}'", "(SELECT approved_anchor->>'Lower' FROM config)", "TestCheckupAnchorBounds"),
        ("p.definition #>> '{Settlement,Upper}'", "(SELECT approved_anchor->>'Upper' FROM config)", "TestCheckupAnchorBounds"),
        ("p.definition #>> '{Settlement,Rate}'", "trim_scale(nullif(p.definition #>> '{Settlement,Rate}','')::numeric)::text", "TestCheckupAnchorScale"),
        ("ORDER BY currency,revision DESC", "ORDER BY currency,revision ASC", "TestCheckupAnchorFiat"),
        ("p.profile->'BankCurrencies'", """'["USD"]'::jsonb""", "TestCheckupAnchorBank"),
        ("p.profile->'DepegUpper'", "v.payload->'depegUpper'", "TestCheckupAnchorProjection"),
        ("p.profile->'DepegLower'", "v.payload->'depegLower'", "TestCheckupAnchorProjection"),
        ("p.revision=v.revision::bigint", "p.revision=1", "TestCheckupAnchorProjection"),
    ]:
        probe("internal/gen/db", "checkup.sql.go", before, after, test)


def book_review_operations(probe):
    for before, after, branch in [
        ("z.outcome='APPLIED'", "z.outcome='APPLIED' AND z.channel='MANUAL'", "original/by-operation"),
        ("f.cumulative>r.before_qty", "f.cumulative>=r.before_qty", "original/by-operation"),
        ("f.cumulative<=r.booked", "f.cumulative<r.booked", "original/by-operation"),
        ("sum(x.quantity) OVER (ORDER BY x.id)", "sum(x.quantity) OVER (ORDER BY x.id DESC)", "original/by-journal"),
        ("r.journal_id=h.id) u", "false) u", "original/by-journal"),
        ("JOIN eligible h ON h.entity_id=r.entity_id", "JOIN ops_book_heads h ON h.entity_id=r.entity_id", "original/scope"),
        ("AND NOT EXISTS (SELECT FROM requested_review q WHERE q.operation_id<>r.operation_id)", "", "original/later"),
        ("AND c.actor=r.actor", "", "legacy"),
        ("'revision',c.id::text,", "", "legacy"),
        (",\n      'confirmed',trim_scale(r.booked)::text", "", "legacy"),
        ("WHERE r.claims=1", "WHERE r.claims>0", "legacy"),
        ("a.receipt#>'{audit,version}'=to_jsonb((r.id::numeric+1)::text)", "a.receipt#>'{audit,version}'=to_jsonb(r.id::text)", "legacy"),
        ("r.channel='MANUAL' AND a.global_access", "a.global_access", "push"),
        ("NOT EXISTS (SELECT FROM requested_review) AND (p.ref_type", "(p.ref_type", "legacy"),
        ("AND (l.kind<>'OPERATION' OR origin.kind<>'VENUE_FILL')", "", "legacy"),
        ("AND (l.kind<>'OPERATION' OR (h.kind<>'VENUE_FILL' AND\n       (SELECT c.action FROM ops_commands c WHERE c.entity_id=l.entity_id AND c.operation_id=l.ref)<>'EXTERNAL_REVIEW'))", "", "legacy"),
        ("AND (l.kind<>'OPERATION' OR (h.kind<>'VENUE_FILL' AND\n               (SELECT c.action FROM ops_commands c WHERE c.entity_id=l.entity_id AND c.operation_id=l.ref)<>'EXTERNAL_REVIEW'))", "", "legacy"),
        ("'section','external',", "", "archive/section"),
        ("'fillId',f.trade_id,", "", "archive/fill"),
        ("'proof',r.evidence_ref,", "", "archive/proof"),
        ("'quantity',trim_scale(f.quantity)::text,", "", "archive/quantity"),
        ("'price',trim_scale(f.price)::text,", "", "archive/price"),
        (",\n     'at',to_char(f.executed_at AT TIME ZONE 'UTC','YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"')", "", "archive/time"),
        ("max(f.cumulative)=r.booked AND ", "", "archive/truncated"),
        ("f.id IS NOT NULL AND v.item", "v.item", "archive/extra"),
    ]:
        probe("internal/gen/db", "ops_books.sql.go", before, after, "TestBooksReviewOperations/" + branch)


def board_book_checks(probe):
    pg = "internal/adapters/postgres"
    probe(pg, "policy_books.go", "prepareQuoteBook(&authority, c.Source, &b, us)",
          "authority.Fence(c.Source, &b, us)", "TestBoardDepthCharge")
    probe(pg, "policy_frame.go", "b.invalidBooks = checkRouteBooks(b.Current.Routes, b.RouteBooks, b.at)", "", "TestBoardDepthRestored")
    probe(pg, "checkup.go", "cut.InvalidBooks = checkRouteBooks(cut.Profile.Routes, cut.RouteBooks, row.Captured)", "", "TestBoardDepthRestored")
    probe(pg, "market.go", "reader.DisallowUnknownFields()", "", "TestBoardDepthRestored")
    probe(pg, "policy_books.go", "errors.Is(err, market.ErrInvalid)", "errors.Is(err, market.ErrStale)", "TestBoardDepthMixed")
    probe(pg, "policy_frame.go", "!slices.ContainsFunc(bases, prices.CanPrice)", "false && !slices.ContainsFunc(bases, prices.CanPrice)", "TestBoardDepthSpread")
    probe(pg, "policy_frame.go", "a.BookInvalid = a.BookInvalid || leg.BookInvalid", "a.BookInvalid = false", "TestBoardDepthMixed")
    probe("internal/app/checkup", "products.go", 'c.add("BOOK_INVALID",', 'c.add("NO_ROUTE",', "TestBoardDepthMixed")


def currency_net_checks(probe):
    probe("internal/adapters/postgres", "ops_risk.go", 's.Role != "dealer" || ', "", "TestRiskCurrencyNet")
    # The same posted amounts serve both sites. Use real settlement and
    # ledger fixtures, including a currency with only a client account.
    for before, after, test in [
        ("trim_scale(sum(balance)) AS net", "trim_scale(sum(balance) FILTER(WHERE category='VENUE')) AS net", "TestPaymentBothSidesRequired"),
        ("'VENUE','CLIENT','MARGIN'", "'VENUE','MARGIN'", "TestTraderRiskFrame"),
        ("FROM ledger_accounts WHERE entity_id=$1 AND category", "FROM ledger_accounts WHERE category", "TestRiskCurrencyNet"),
        ("'CLIENT','MARGIN','CUSTODY')", "'CLIENT','MARGIN','CUSTODY','TRADING')", "TestRiskCurrencyNet"),
        ("THEN net::text END AS net", "THEN (net-coalesce(margin,0))::text END AS net", "TestRiskCurrencyNet"),
        ("THEN net::text END AS net", "THEN round(net,8)::text END AS net", "TestRiskCurrencyNet"),
        ("valid_magnitude(abs(net)) THEN net::text", "true THEN net::text", "TestRiskCurrencyNet"),
        ("valid_magnitude(abs(bank)) THEN bank::text END", "valid_magnitude(abs(bank)) THEN bank::text ELSE '0' END", "TestRiskCurrencyNet"),
    ]:
        probe("internal/gen/db", "ops_risk.sql.go", before, after, test)


def open_probes(probe):
    for predicate in [
        "$1::text<>'' AND NOT q.closed",
        "q.entity_id=$1",
        "q.entity_id=$1 AND NOT q.closed AND NOT q.manual",
        "q.entity_id=$1 AND NOT q.closed AND q.due_us<=extract(epoch FROM clock_timestamp())*1000000",
    ]:
        probe("internal/gen/db", "recovery.sql.go", "q.entity_id=$1 AND NOT q.closed", predicate, "TestHasOpenProbes")


def simultaneous_rules(probe):
    # A stale preview must lose even if both changes were approved and use
    # unique operation IDs. Audit fields are verified from another session.
    for before, after in [
        ("if rev != p.Expected() || !legacy && x.OldValue != v.Value {",
         "if false {"),
        ("if rev != p.Expected() || !legacy && x.OldValue != v.Value {\n\t\t\treturn board.Result{}, opVersion(rev)",
         "if rev != p.Expected() || !legacy && x.OldValue != v.Value {\n\t\t\treturn board.Result{}, opVersion(p.Expected())"),
        ("OldValue: v.Value, NewValue: x.Value, Currency: v.Unit", "OldValue: x.Value, NewValue: x.Value, Currency: v.Unit"),
        ("previous+1, s.Actor, b.at", "previous+1, b.Profile.Actor, b.at"),
    ]:
        probe("internal/adapters/postgres", "policy_apply.go", before, after,
              "TestOpsAcceptanceConcurrentConfig")


def funding_races(probe):
    pg = "internal/adapters/postgres"
    db = "internal/gen/db"
    chain = "TestOpsAcceptanceConcurrentChainImport"
    reverse = "TestOpsAcceptanceConcurrentTransferReversal"
    probe(db, "registry.sql.go", "SELECT entity_id FROM registry_guards WHERE entity_id=$1 FOR SHARE",
          "SELECT entity_id FROM registry_guards WHERE entity_id=$1", "TestRegistryRejectLatePayments")
    probe(db, "ops_movements.sql.go", "AND proof=$2 AND body=$3 AND physical_key=$4",
          "AND length($2::text)>0 AND $3::jsonb IS NOT NULL AND physical_key=$4", chain)
    probe(pg, "movements.go", "Replay: prior", "Replay: false", chain)
    probe(pg, "movements.go", "if row.Used {", "if false {", chain)
    probe(db, "ops_movements.sql.go", "SELECT party FROM ops_movements WHERE entity_id=$1 AND journal_id=$2 FOR UPDATE",
          "SELECT party FROM ops_movements WHERE entity_id=$1 AND journal_id=$2", reverse)
    probe(pg, "movements_reverse.go", "case row.Reversed:", "case false:", reverse)


def trace_delivery(probe):
    for before, after in [
        ("WHERE f.oid=r.oid", "WHERE f.oid=r.oid AND f.fill<>'T0000000000560'"),
        ("'V-'||id AS id,fill AS source", "'V-'||id AS id,'missing' AS source"),
        ("UNION SELECT trade_id,entity_id,journal_id,fill FROM performed", "UNION SELECT trade_id,entity_id,journal_id,'unknown' FROM performed"),
    ]:
        probe("internal/gen/db", "ops_trace.sql.go", before, after, "TestOpsTraceLarge")


def recon_fx_ack(probe):
    for before, after, branch in [
        ("s.m->>'value'='SENDING'", "s.m->>'value'='FILLED'", "literal"),
        ("WHERE o.entity_id=c.org AND o.state='SENDING'", "WHERE false", "literal"),
        ("r.outcome='APPLIED' AND r.event_type='0'", "r.outcome='DUPLICATE' AND r.event_type='0'", "direct"),
        ("r.outcome='STATUS' AND r.event_type='I'", "false", "status"),
        ("r.recorded_at<=statement_timestamp()", "r.recorded_at>statement_timestamp()", "direct"),
        ("o.state='SENDING' AND r.state='ACCEPTED'", "r.state='ACCEPTED'", "status"),
        ("r.head_id=d.head_id AND r.order_id=d.order_id", "r.head_id=d.head_id", "accounts"),
        ("r.head_id=d.head_id AND r.order_id=d.order_id", "true", "accounts"),
        ("r.order_id=d.order_id", "r.order_id=d.order_id AND r.generation=d.generation", "status"),
        ("min(accepted)=max(accepted)", "count(accepted)=1", "status"),
        ("r.outcome<>'CONFLICT'", "true", "untrusted"),
        ("r.outcome='CONFLICT' OR (o.state=", "false OR (o.state=", "untrusted"),
        ("bool_or(review)", "bool_and(review)", "accounts"),
        ("FROM facts WHERE review", "FROM replies WHERE review", "accounts"),
        ("m->>'field' IN ('STATE','REMOTE_ID')", "m->>'field'='STATE'", "direct"),
        ("m->>'field' IN ('STATE','REMOTE_ID')", "m->>'field'='REMOTE_ID'", "direct"),
        ("m->>'account'=a.venue_account", "m->>'account'=a.venue", "direct"),
    ]:
        probe("internal/gen/db", "recon.sql.go", before, after, "TestReconFXAcknowledgedBeforeFill/" + branch)


def books_fx(probe):
    for before, after in [
        ("l.revision=a.revision", "l.revision<=a.revision"),
        ("l.revision=a.revision",
         "l.revision=(SELECT max(k.revision) FROM risk_legs k JOIN order_receipts w ON w.entity_id=k.entity_id AND w.fill_id=k.event_id WHERE k.entity_id=a.entity_id AND k.instrument=a.instrument AND k.revision<=a.revision)"),
        ("r.fill_id=l.event_id",
         "(r.fill_id=l.event_id OR r.trade_id IN (SELECT z.id FROM customer_trades z WHERE z.entity_id=r.entity_id AND z.client_order_id=o.fx_reference))"),
        ("a.id=d.action_id", "true"),
        ("m.outcome='APPLIED' AND m.event_type='F'", "m.outcome='DUPLICATE' AND m.event_type='F'"),
        ("'TRIGGER'::text AS kind", "'ORDER'::text AS kind"),
        ("'CLIENT_ORDER',t.client_order_id", "'CLIENT_ORDER',t.quote_id"),
        ("'QUOTE',t.quote_id", "'QUOTE',t.client_order_id"),
        ("JOIN journal_links x", "JOIN ops_book_links x"),
        ("JOIN journal_links y", "JOIN ops_book_links y"),
        ("FROM journal_links l WHERE l.entity_id=h.entity_id AND l.journal_id=h.root_id",
         "FROM ops_book_links l WHERE l.entity_id=h.entity_id AND l.journal_id=h.root_id"),
        ("FROM param p JOIN journal_links l ON l.entity_id=p.org",
         "FROM param p JOIN ops_book_links l ON l.entity_id=p.org"),
        ("FROM journal_links l JOIN (", "FROM ops_book_links l JOIN ("),
        ("d.order_id=o.id\n JOIN fx_trade_heads h ON h.entity_id=d.entity_id AND h.id=d.head_id\n  AND h.venue=o.venue AND h.venue_account=o.venue_account AND h.pair=o.pair",
         "true\n JOIN fx_trade_heads h ON h.entity_id=d.entity_id AND h.id=d.head_id AND h.pair=o.pair"),
    ]:
        probe("internal/gen/db", "ops_books.sql.go", before, after, "TestBooksFXNetting")


def risk_fx(probe):
    for before, after, test in [
        ("h.plan_id<>0", "true", "TestOpsRiskFX"),
        ("o.entity_id=$1 AND o.plan_id IS NULL", "o.plan_id IS NULL", "TestOpsRiskFXReview"),
        ("o.plan_id IS NULL AND o.in_flight>0", "o.plan_id IS NULL", "TestOpsRiskFX"),
        ("d.order_id,false,", "NULL::bigint,false,", "TestOpsRiskFX"),
        ("r.head_id=d.head_id AND r.order_id=o.id", "r.head_id=d.head_id", "TestOpsRiskFX"),
        ("WHEN f.review THEN", "WHEN false THEN", "TestOpsRiskFXReview"),
        ("r.outcome='CONFLICT' ORDER BY r.id LIMIT 1", "r.outcome='CONFLICT' ORDER BY r.id DESC LIMIT 1", "TestOpsRiskFXReview"),
        ("WHEN f.logon_seq=0", "WHEN false", "TestOpsRiskFX"),
        ("WHEN f.next_in<=f.logon_seq", "WHEN false", "TestOpsRiskFX"),
        ('fx_alert_us AS "FXAlertUS"', 'CASE WHEN fx_alert_us IS NOT NULL THEN since_us END AS "FXAlertUS"', "TestOpsRiskFX"),
        ("THEN reason||CASE WHEN (detail->>'band_tightened')::boolean", "THEN CASE WHEN fx_alert_us IS NULL THEN reason END||CASE WHEN (detail->>'band_tightened')::boolean", "TestOpsRiskFXWarnings"),
    ]:
        probe("internal/gen/db", "ops_risk.sql.go", before, after, test)


def trace_fx(probe):
    for before, after, test in [
        ("a.revision=l.revision", "true", "TestOpsTraceFXNetting"),
        ("WHERE $3::boolean AND l.kind='FX'", "WHERE l.kind='FX'", "TestOpsTraceFX"),
        ("m.head_id=r.fx_head AND m.order_id=r.oid AND m.execution_key=f.trade_id", "m.execution_key=f.trade_id", "TestOpsTraceFXNetting"),
        ("m.outcome='APPLIED' AND m.event_type='F'", "m.event_type='F'", "TestOpsTraceFX"),
        ("fr.review OR", "false OR", "TestOpsTraceFX"),
        ("('APPLIED','STATUS','CONFLICT')", "('APPLIED','DUPLICATE','STATUS','CONFLICT')", "TestOpsTraceFX"),
        ("'FIX-'||m.id", "'FIX-'||f.id", "TestOpsTraceFX"),
        ("r.state='SENDING' AND fr.id IS NULL", "r.state='SENDING'", "TestOpsTraceFX"),
        ("AND m.execution_key=f.trade_id", "AND m.execution_key=f.trade_id AND m.generation=1", "TestOpsTraceFX"),
        ("h.review OR h.logon_seq=0", "h.logon_seq=0", "TestOpsTraceFXAccount"),
        ("h.logon_seq=0 OR h.next_in<=h.logon_seq", "h.next_in<=h.logon_seq", "TestOpsTraceFXAccount"),
        ("OR h.next_in<=h.logon_seq", "", "TestOpsTraceFXAccount"),
        ("o.in_flight>0 AND (h.review", "(h.review", "TestOpsTraceFXTerminal"),
    ]:
        probe("internal/gen/db", "ops_trace.sql.go", before, after, test)
    probe("internal/adapters/postgres", "broker_reports.go", "!ok || h.Review ||", "!ok ||", "TestOpsTraceFXHold")


def position_lots(probe):
    sql, file = "internal/gen/db", "position_lots.sql.go"
    case = "TestPositionLotsBoundedDecision"
    probe(sql, file, "l.due_us>t.last_opened", "l.due_us>=t.last_opened", case)
    probe(sql, file, "ORDER BY x.opened_us DESC", "ORDER BY x.opened_us ASC", case)
    probe(sql, file, "ORDER BY l.due_us,l.revision LIMIT 1", "ORDER BY l.due_us DESC,l.revision LIMIT 1", case)
    probe(sql, file, "ORDER BY l.opened_us,l.revision LIMIT 1", "ORDER BY l.opened_us DESC,l.revision LIMIT 1", case)
    probe(sql, file, "p.revision=l.revision-1", "p.revision=l.revision", "TestPositionLotsMigration")


def wallet_ledger(probe):
    """Remove each institutional filter alone. The ledger check stays as is."""
    gen, store = "internal/gen/db", "internal/adapters/postgres"

    def scope(file, alias, before, test, after=""):
        rule = f"coalesce(to_jsonb({alias})->>'business_scope','OTC')='OTC'"
        probe(gen, file, before + rule + after, before + "true" + after, test)

    scope("ops_books.sql.go", "a", "WHERE p.tab='balances' AND ", "TestWalletDeposit")
    scope("client_opening.sql.go", "c", "", "TestWalletClientOpening")
    scope("funding.sql.go", "a", "", "TestWalletCashAccounts")
    scope("registry.sql.go", "a", "", "TestWalletRegistryBinding", " AS institutional")
    scope("registry.sql.go", "a", "AND a.subaccount=$5\n AND ", "TestWalletRegistry")
    scope("registry.sql.go", "a", "AND NOT ", "TestWalletRegistry")
    scope("ops_movements.sql.go", "a", "WHERE entity_id=$1 AND ", "TestWalletMovementRefused")
    scope("ops_movements.sql.go", "t", "", "TestWalletMovementRefused")
    scope("ops_movements.sql.go", "a", "a.account_key=ANY($4::text[])\n AND ", "TestWalletMovementRefused")
    scope("ops_movements.sql.go", "a", "e.revision=$20\n   AND ", "TestWalletRegistryBinding")
    scope("recipients.sql.go", "a", "", "TestWalletRegistryBinding")
    for asset in ("AND t.currency=b.currency\n   AND ", "h.trading_key AND t.currency=q.currency\n   AND ", "h.expense_key AND t.currency=q.currency\n   AND "):
        scope("broker.sql.go", "t", asset, "TestWalletHedgeAccounts")
    for key in ("t.account_key=$5\n             AND ", "t.account_key=$6\n             AND "):
        scope("hedges.sql.go", "t", key, "TestWalletHedgeAccounts")
    for key in ("ANY(string_to_array(p.pair,'/'))\n AND ", "p.definition->>'TradingAccount'\n   AND "):
        scope("orders.sql.go", "a", key, "TestWalletRouteFilters")
    for key in ("->>'registry_active'='true'\n      AND ", "latest.definition->>'TradingAccount'\n      AND "):
        scope("desk.sql.go", "a", key, "TestWalletRouteFilters")
    for key in ("AND a.registry_active\n        AND ", "p.definition->>'TradingAccount'\n        AND "):
        scope("checkup.sql.go", "a", key, "TestWalletRouteFilters")
    for key in ("AND a.registry_active\n      AND ", "o.policy->>'TradingAccount'\n      AND "):
        scope("policy_board.sql.go", "a", key, "TestWalletRouteFilters")
    for key in ("AND a.registry_active\n  AND ", "a.currency=u.ccy AND "):
        scope("policy_board.sql.go", "a", key, "TestWalletPairTemplate")
    probe(gen, "ops_risk.sql.go", "'MARGIN','CUSTODY')", "'MARGIN')", "TestWalletDeposit")
    probe(gen, "ops_books.sql.go", "AND left(j.event_kind,7)<>'WALLET_'", "AND true", "TestWalletDeposit")
    probe(store, "store.go", 'case "LP011":', 'case "LP911":', "TestWalletPostingGuards")
    probe(store, "ledger.go", "cmp.Or(a.Scope, scopeOTC)", "cmp.Or(scopeOTC, a.Scope)", "TestWalletPostingGuards")


def wallet_tables(probe):
    """The rules of the wallet tables are in probe_budget. These need Go code."""
    case = "TestWalletJournalLocks"
    probe("internal/adapters/postgres", "facts.go", "return Result{}, f.lockAccounts(ctx, journals)", "return Result{}, nil", case)
    probe("internal/gen/db", "ledger.sql.go", "ORDER BY a.account_key,a.currency FOR NO KEY UPDATE OF a",
          "ORDER BY a.account_key DESC,a.currency DESC FOR NO KEY UPDATE OF a", case)
    probe("internal/gen/db", "ledger.sql.go", " FOR NO KEY UPDATE OF a", "", case)
    probe("internal/app/authn", 'email.go', '|" + strings.ToLower(email)', '|" + email', 'TestWalletEmailCase')
    store, file = "internal/adapters/postgres", "inbox.sql.go"
    sql = "internal/gen/db"
    probe(sql, file, "FROM channel_webhook_events WHERE entity_id = $1 AND provider = $2 AND delivery_event_id = $3\nFOR UPDATE", "FROM channel_webhook_events WHERE entity_id = $1 AND provider = $2 AND delivery_event_id = $3", "TestWalletInboxSameNumber")
    probe(sql, file, "WHERE entity_id = $1 AND subject = $2 FOR UPDATE", "WHERE entity_id = $1 AND subject = $2", "TestWalletInboxDeadlock")
    probe(sql, file, "LIMIT $2 FOR UPDATE SKIP LOCKED", "LIMIT $2 FOR UPDATE", "TestWalletInboxSameNumber")
    probe(sql, file, "AND w.due_at <= clock_timestamp()", "", "TestWalletInboxContract")
    probe(sql, file, "ORDER BY w.attempts, w.received_at,", "ORDER BY w.received_at DESC,", "TestWalletInboxContract")
    probe(sql, file, "SET attempts = attempts + 1, failures = failures + 1,", "SET attempts = attempts + 1,", "TestWalletInboxCrash/poison")
    probe(sql, file, "failures = failures - $2::integer,", "failures = failures,", "TestWalletInboxKeys")
    probe(sql, file, "AND attempts = $8 AND lease_until IS NOT NULL", "AND $8::integer IS NOT NULL AND lease_until IS NOT NULL", "TestWalletInboxContract")
    probe(sql, file, " AND lease_until IS NOT NULL\nRETURNING state", "\nRETURNING state", "TestWalletInboxContract")
    probe(sql, file, "SET state = 'RECEIVED', failures = 0,", "SET state = 'RECEIVED',", "TestWalletInboxContract")
    probe(sql, file, "s.seal_hmac_key_version = excluded.seal_hmac_key_version\n    OR ", "", "TestWalletInboxKeys")
    probe(sql, file, " AND v.closed_at IS NULL", "", "TestWalletInboxKeys")
    probe(sql, file, "WHERE v.table_name = 'channel_fact_seals' AND v.key_column = 'seal_hmac_key_version' AND", "WHERE", "TestWalletInboxKeys")
    probe(sql, file, " AND v.key_version = excluded.seal_hmac_key_version", "", "TestWalletInboxKeys")
    probe(sql, file, "AND EXISTS (SELECT FROM wallet_key_versions", "AND NOT EXISTS (SELECT FROM wallet_key_versions", "TestWalletInboxKeys")
    probe(sql, file, "WHERE w.entity_id = $1 AND", "WHERE $1::text <> '' AND", "TestWalletInboxKeys")
    probe(sql, file, "AND w.state = 'RECEIVED' AND", "AND w.state <> 'PROCESSED' AND", "TestWalletInboxCrash/poison")
    probe(sql, file, "greatest($1::bigint, $2::bigint)", "$2::bigint", "TestWalletInboxCrash/received")
    probe(sql, file, "WHERE entity_id = $1 AND state = 'RECEIVED'", "WHERE $1::text <> '' AND state = 'RECEIVED'", "TestWalletInboxKeys")
    probe(sql, file, "WHERE entity_id = $1 AND state <> 'PROCESSED'", "WHERE $1::text <> '' AND state <> 'PROCESSED'", "TestWalletInboxKeys")
    probe(sql, file, "last_error = 'KEY_MISSING'", "last_error <> ''", "TestWalletInboxConnectionLost")
    probe(store, "store.go", '"23502", "22021":', '"23502":', "TestWalletInboxRefused")
    probe(store, "inbox.go", "conflict = true // The number belongs", "return err // The number belongs", "TestWalletInboxKeys")
    probe(store, "inbox.go", "lookup && errors.Is(err, ErrCommitUnknown)", "lookup && false", "TestWalletInboxLostCommit")
    probe(store, "inbox.go", "if r.State != inbox.Received {\n\t\t\t\treturn nil // Somebody else", "if r.State == inbox.Suspended {\n\t\t\t\treturn nil // Somebody else", "TestWalletInboxLostCommit")


def wallet_signin(probe):
    """OC04: counters, sessions, links and letters of the wallet."""
    sql, store = "internal/gen/db", "internal/adapters/postgres"
    probe(sql, "wallet_auth.sql.go", "WHERE NOT EXISTS (SELECT FROM wallet_login_guards g WHERE g.entity_id = $1 AND g.kind = $2 AND g.subject_hmac = ANY($5::bytea[]))", "WHERE $5::bytea[] IS NOT NULL", "TestWalletSignInKeys")
    probe(sql, "wallet_auth.sql.go", "microsecond' AND g.failures >= $1::integer", "microsecond' AND g.failures > $1::integer", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", "statement_timestamp() THEN g.locked_until\n            WHEN", "statement_timestamp() THEN clock_timestamp() + $2::bigint * interval '1 microsecond'\n            WHEN", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", " AND failures <= $1::integer + 1", "", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", "CASE WHEN $1::boolean THEN 0 ELSE greatest(failures - 1, 0) END", "CASE WHEN $1::boolean THEN 0 ELSE failures END", "TestWalletBusy")
    probe(sql, "wallet_auth.sql.go", "SET failures = 0 WHERE entity_id", "SET failures = failures WHERE entity_id", "TestWalletBusy")
    probe(sql, "wallet_auth.sql.go", "lead(h.v, 1, 2147483648)", "lead(h.v, 1, 0::bigint)", "TestWalletMissingKeys")
    probe(sql, "wallet_auth.sql.go", "u.email_hmac_key_version < k.following", "k.following = 2147483648", "TestWalletMissingKeys")
    probe(sql, "wallet_auth.sql.go", "m.idempotency_key AND t.consumed_at IS NULL AND t.voided_at IS NULL\n", "m.idempotency_key\n", "TestWalletLateLetters")
    probe(sql, "wallet_auth.sql.go", "AND t.expires_at > clock_timestamp() AND t.identity_revision = u.identity_revision", "AND t.identity_revision = u.identity_revision", "TestWalletLateLetters")
    probe(sql, "wallet_auth.sql.go", "clock_timestamp() AND t.identity_revision = u.identity_revision", "clock_timestamp()", "TestWalletLateLetters")
    probe(sql, "wallet_auth.sql.go", "AND (failures = 0 OR window_from <= statement_timestamp() - $4::bigint * interval '1 microsecond')", "AND $4::bigint > 0", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", "pg_advisory_xact_lock(hashtextextended('wallet_users/' || $1::text, 0))", "length($1::text)", "TestWalletSignInKeys")
    probe(sql, "wallet_auth.sql.go", " AND u.email_hmac = ANY($3::bytea[]))::boolean AS known", " AND $3::bytea[] IS NOT NULL)::boolean AS known", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", " AND d.identity_revision = u.identity_revision", "", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", "AND d.expires_at > clock_timestamp() ", "", "TestWalletLocks")
    probe(sql, "wallet_auth.sql.go", "s.entity_id = $3 AND s.revoked_at IS NULL", "s.entity_id = $3", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", " AND s.expires_at > clock_timestamp()", "", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", "AND s.seen_at > clock_timestamp() - $4::bigint * interval '1 microsecond'", "AND $4::bigint > 0", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", " AND u.identity_revision = s.identity_revision", "", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", " AND revoked_at IS NULL RETURNING uid", " RETURNING uid", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", " AND expires_at > clock_timestamp()", "", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", "UPDATE wallet_email_tokens SET voided_at = clock_timestamp()", "UPDATE wallet_email_tokens SET voided_at = voided_at", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", "AND uid = $2 FOR NO KEY UPDATE", "AND uid = $2", "TestWalletSignInRace")
    probe(sql, "wallet_auth.sql.go", " AND attempts >= max_attempts\n`", "\n`", "TestWalletLetters")
    probe(sql, "wallet_auth.sql.go", " AND d.lease_until <= clock_timestamp()", "", "TestWalletLetters")
    probe(sql, "wallet_auth.sql.go", " AND d.due_at <= clock_timestamp()", "", "TestWalletLetters")
    probe(sql, "wallet_auth.sql.go", "AND lease_owner = $6 AND attempts = $7", "AND $6::text <> '' AND $7::integer > 0", "TestWalletLetters")
    probe(sql, "wallet_auth.sql.go", "AND attempts >= max_attempts THEN 'FAILED'", "AND false THEN 'FAILED'", "TestWalletLetters")
    probe(store, "wallet_auth.go", "user.LoginRevision != c.Login || user.IdentityRevision != c.Identity", "false", "TestWalletSignInRace")
    probe(store, "wallet_auth.go", "		if !known {\n			all = append", "		if true {\n			all = append", "TestWalletLocks")
    probe(store, "wallet_auth.go", "tiers(guardPair, who.pairs, s.rules.Pair)", "tiers(guardPair, who.pairs, s.rules.Pair)[:1]", "TestWalletNetworks")
    probe(store, "wallet_auth.go", "tiers(guardPeer, who.sources, s.rules.Peer)", "tiers(guardPeer, who.sources, s.rules.Peer)[:1]", "TestWalletNetworks")
    probe(store, "wallet_auth.go", "		if uid != session.UID {", "		if false {", "TestWalletVerifyNeedsItsCustomer")
    probe(store, "wallet_auth.go", "		again = moment(ends)\n		if taken", "		again = moment(ends).Add(-time.Second)\n		if taken", "TestWalletLetters")
    probe(store, "wallet_auth.go", "		d.all, d.keys = append(d.all, sum), append(d.keys, version)\n		if version == v.current {\n", "		if version == v.current {\n			d.all, d.keys = append(d.all, sum), append(d.keys, version)\n", "TestWalletSignInKeys")
    probe(store, "wallet_auth.go", '		if taken != "" {', "		if false {", "TestWalletSignIn")
    probe(store, "wallet_auth.go", "IdentityRevision: live.Revision, ExpiresAt: stamp(live.ExpiresAt)}", "IdentityRevision: live.Revision, LifeUs: micros(s.rules.Full)}", "TestWalletSignIn")
    probe(store, "wallet_auth.go", "life = s.rules.Rescue", "life = s.rules.Full", "TestWalletSignIn")


def wallet_security(probe):
    """OC04: replays, guesses at one moment, the cooldown, two people and the change of keys."""
    sql, store = "internal/gen/db", "internal/adapters/postgres"
    probe(sql, "wallet_auth.sql.go", " AND last_step < $1::bigint", " AND $1::bigint > 0", "TestWalletTotp")
    probe(sql, "wallet_auth.sql.go", "* interval '1 hour' > clock_timestamp())::timestamptz", "* interval '1 hour' > clock_timestamp() + interval '1 minute')::timestamptz", "TestWalletFundPassword")
    probe(sql, "wallet_auth.sql.go", "(SELECT max(c.created_at + c.hours", "(SELECT min(c.created_at + c.hours", "TestWalletFundPassword")
    probe(sql, "wallet_auth.sql.go", "(old_confirmed_at IS NOT NULL OR NOT old_required)::boolean AS complete", "true::boolean AS complete", "TestWalletEmailChange")
    probe(sql, "wallet_auth.sql.go", " AND slot = 'recoveryIdentity'\n", "\n", "TestWalletRecovery")
    probe(sql, "wallet_auth.sql.go", " AND scan_status <> 'REJECTED' FOR SHARE", " FOR SHARE", "TestWalletRecovery")
    probe(sql, "wallet_auth.sql.go", "(m.template = 'mail.accountExists' OR EXISTS (", "(EXISTS (", "TestWalletSignIn")
    probe(sql, "wallet_auth.sql.go", "[array_position($5::integer[], u.email_hmac_key_version)]", "[array_position($5::integer[], $3::integer)]", "TestWalletNewKey")
    probe(sql, "wallet_rekey.sql.go", "SET closed_at = clock_timestamp()", "SET closed_at = closed_at", "TestWalletNewKey")
    probe(store, "wallet_auth.go", "		return all[:1]\n", "		return all\n", "TestWalletCrowdedNetwork")
    probe(store, "wallet_auth.go", "			if err = s.dismiss(ctx, f, who); err != nil {", "			if err != nil {", "TestWalletMissingKeys")
    probe(store, "wallet_mail.go", "		found = walletauth.Ended\n", "", "TestWalletLateLetters")
    probe(store, "wallet_security.go", "user.LoginRevision != c.Login || user.IdentityRevision != c.Identity", "false", "TestWalletPasswordChange")
    probe(store, "wallet_security.go", "		if !locked.IsZero() {\n			locked, err = s.until(", "		if false {\n			locked, err = s.until(", "TestWalletTotp")
    probe(store, "wallet_security.go", "strconv.FormatInt(c.Identity, 10)", 'strconv.FormatInt(0, 10)', "TestWalletFundPassword")
    probe(store, "wallet_security.go", "		if link.Uid != session.UID {", "		if false {", "TestWalletEmailChange")
    probe(store, "wallet_security.go", "	return granted, f.q.VerifyWalletAddress(", "	return granted, nil\n	return granted, f.q.VerifyWalletAddress(", "TestWalletReset")
    probe('internal/adapters/postgres', 'ops_recovery.go', 'case at.ReviewedBy == s.Actor:', 'case false:', 'TestWalletRecoveryConsole')
    probe('internal/adapters/postgres', 'ops_recovery.go', 'if at.Kind == walletauth.LostTotp {\n\t\tif err', 'if at.Kind == walletauth.LostFundPassword {\n\t\tif err', 'TestWalletRecovery')
    probe(store, "wallet_rekey.go", "s.vault.current < 2", "s.vault.current < 1", "TestWalletNewKey")
    probe(store, "wallet_security.go", "s.countAll(ctx, f, s.about(from, c.Email), s.looks(c.UID, at))", "s.countAll(ctx, f, s.about(from, c.Email), s.looks(c.UID+strconv.FormatInt(c.Identity, 10), at))", "TestWalletCodeGuesses")
    probe(store, "wallet_security.go", "s.rules.Guess.Day, walletauth.Day}}", "1000, walletauth.Day}}", "TestWalletCodeGuesses")
    probe(store, "wallet_security.go", "return granted, s.giveBack(ctx, f, false, s.looks(c.UID, at))", "return granted, nil", "TestWalletCodeGuesses")
    probe(store, "wallet_security.go", "s.countAll(ctx, f, s.about(from, c.Email), s.looks(c.UID, at))\n		if err != nil || locked.IsZero() {", "s.countAll(ctx, f, s.about(from, c.Email), s.looks(c.UID, at))\n		if err != nil || !locked.IsZero() || true {", "TestWalletFundGuesses")
    probe(store, "wallet_security.go", "		if known {\n			ends, taken", "		if known = false; known {\n			ends, taken", "TestWalletLettersOfADay")
    probe(store, "wallet_security.go", "s.rules.Gap(n, own.Failures == 1)", "s.rules.Gap(n, false)", "TestWalletResetUnderAttack")
    probe(store, "wallet_security.go", "[]counter{mine, total})", "[]counter{mine})", "TestWalletLettersOfADay")
    probe(store, "wallet_security.go", "case taken && own.Failures < int32(s.rules.Letters):", "case taken && n > 0:", "TestWalletLettersOfADay")
    probe(store, "wallet_security.go", "		gap = s.rules.Link\n", "		gap = walletauth.Day\n", "TestWalletResetInSharedNetwork")
    probe(store, "wallet_security.go", "		gap = s.rules.Link\n", "		gap = s.rules.Resend\n", "TestWalletResetInSharedNetwork")
    probe(store, "wallet_security.go", "s.giveBack(ctx, f, false, []counter{total})", "nil", "TestWalletResetInSharedNetwork")
    probe("internal/app/walletauth", "service.go", "errors.Join(s.Store.Pardon(ctx, from, live), waive(ctx))", "errors.Join(s.Store.Pardon(ctx, from, live))", "TestWalletCodeGuesses")
    probe(store, "wallet_security.go", "guardForgot + daily, 1 << 30,", "guardForgot + daily, s.rules.Letters,", "TestWalletLettersOfADay")
    probe(sql, "wallet_auth.sql.go", "THEN CASE WHEN $3::boolean THEN g.window_from ELSE clock_timestamp() END", "THEN CASE WHEN $3::boolean AND false THEN g.window_from ELSE clock_timestamp() END", "TestWalletCodeGuesses")
    probe(store, "wallet_auth.go", "return s.until(ctx, f, locked, all[i+1:])", "return locked, nil", "TestWalletCodeGuesses")
    probe(store, "wallet_auth.go", "err != nil || !enough.IsZero() {", "err != nil || enough.IsZero() && false {", "TestWalletLettersOfADay")
    probe(store, "wallet_security.go", 'gone != nil && row.Status != "PENDING"', "gone != nil && false", "TestWalletNewKeyAfterMove")
    probe('internal/adapters/postgres', 'ops_recovery.go', 'overdue(ctx, f, s.Entity, who, uid, recoveryRules.Review)', 'false, error(nil)', 'TestWalletRecoveryDeadline')
    probe('internal/adapters/postgres', 'wallet_recovery.go', 'overdue(ctx, f, s.entity, who, c.UID, s.rules.Review)', 'false, error(nil)', 'TestWalletRecovery')
    probe('internal/adapters/postgres', 'ops_recovery.go', 'Reviewer: by, Reason: c.Reason, Status: "REJECTED"}', 'Reviewer: by, Reason: "seen", Status: "REJECTED"}', 'TestWalletRecoveryConsole')
    probe(store, "wallet_rekey.go", "if user.EmailKeyVersion < target {", "if true {", "TestWalletNewKeyAfterMove")
    probe(store, "wallet_rekey.go", "case len(others) > 0:", "case false:", "TestWalletNewKeyElsewhere")
    probe(store, "wallet_rekey.go", "case behind:", "case false:", "TestWalletNewKeyGap")
    probe(store, "wallet_rekey.go", "		if failure != nil {\n			return nil\n		}\n", "", "TestWalletNewKeyRefuses")
    probe(store, "wallet_rekey.go", " || !hmac.Equal(s.content(row.PayloadHmacKeyVersion, row.Template, text), row.PayloadHmac)", "", "TestWalletNewKeyRefuses")
    probe(store, "wallet_rekey.go", "		if c.NewEmailKeyVersion < target {", "		if true {", "TestWalletNewKey")


def wallet_kyc(probe):
    """OC05: the sealed papers of a customer and their next key."""
    sql, store = "internal/gen/db", "internal/adapters/postgres"
    probe(store, "inbox_vault.go", '"octoport-kyc/v1"', '"octoport-wallet/v1"', "TestWalletNewKeyPapers")
    probe(store, "kyc_seals.go", "names = append(names, fmt.Sprint(part))", "_ = part", "TestWalletNewKeyPapers")
    probe(store, "kyc_seals.go", "!hmac.Equal(kycDigest(old.digest", "false && !hmac.Equal(kycDigest(old.digest", "TestWalletNewKeyPapers")
    probe(sql, "wallet_rekey.sql.go", "'kyc_attachments', count(*), 0", "'kyc_attachments', 0, count(*)", "TestWalletNewKeyPapers")
    probe(sql, "wallet_rekey.sql.go", "'kyc_review_events', count(*), 0", "'kyc_review_events', 0, count(*)", "TestWalletNewKeyPapers")
    # The payer of a transfer and the reports of a case, under keys of their own.
    probe(store, "inbox_vault.go", '"octoport-payout-review/v1"', '"octoport-kyc/v1"', "TestWalletNewKeyChannels")
    probe(store, "channel_seals.go", "entity, kind, subject, hex.EncodeToString(sum[:]))", "entity, kind, hex.EncodeToString(sum[:]))", "TestWalletNewKeyChannels")
    probe(store, "channel_seals.go", "EvidenceCipher: evidence, ReplacedCipher: replaced})", "EvidenceCipher: evidence, ReplacedCipher: append(replaced[:0:0], row.ReplacedCipher...)})", "TestWalletNewKeyChannels")
    probe(sql, "wallet_rekey.sql.go", "replaced_key_version = CASE WHEN $4::bytea IS NOT NULL THEN $2::integer END", "replaced_key_version = CASE WHEN $4::bytea IS NOT NULL THEN replaced_key_version END", "TestWalletNewKeyChannels")
    probe(store, "facts.go", "locked != int64(len(accounts))", "locked > int64(len(accounts))", "TestWalletJournalLocks")
    probe(sql, "wallet_auth.sql.go", "AND detached_at IS NULL AND scan_status", "AND scan_status", "TestWalletRecovery")
    probe('internal/adapters/postgres', 'ops_recovery.go', 'case at.State != kyc.Passed:', 'case false:', 'TestWalletRecoveryGuards')
    probe('internal/gen/db', 'ops_wallet.sql.go', ' AND a.uid = r.uid AND a.attachment_id', ' AND a.uid <> r.uid AND a.attachment_id', 'TestWalletRecoveryGuards')
    probe(store, "wallet_kyc.go", "if err == nil && in.Revision == old.Revision {", "if err == nil && in.Revision == -old.Revision {", "TestWalletDraft")
    probe(sql, "wallet_kyc.sql.go", "FROM kyc_applications WHERE entity_id = $1 AND uid = $2", "FROM kyc_applications WHERE entity_id = $1 AND $2::text <> ''", "TestWalletDraft")
    probe(sql, "wallet_kyc.sql.go", "'REJECTED_INTERNAL', 'REJECTED_KYC_VENDOR'", "'REJECTED_INTERNAL'", "TestWalletDraft")
    probe(sql, "wallet_kyc.sql.go", "detached_at IS NULL AND slot <> 'recoveryIdentity'", "slot <> 'recoveryIdentity'", "TestWalletDraft")
    probe(sql, "wallet_kyc.sql.go", "detached_at IS NULL AND slot <> 'recoveryIdentity'", "detached_at IS NULL", "TestWalletDraft")
    probe(store, "wallet_papers.go", "terms.Most - 1", "terms.Most", "TestWalletPaperQuota")
    versions = sql, "wallet_kyc.sql.go"
    probe(*versions, "uid = $2 AND client_submission_id = $3", "$2::text <> '' AND client_submission_id = $3", "TestWalletSubmit")
    probe(*versions, "WHERE entity_id = $1 AND uid = $2 AND purpose = 'OPENING' ORDER BY version DESC LIMIT 1", "WHERE entity_id = $1 AND $2::text <> '' AND purpose = 'OPENING' ORDER BY version DESC LIMIT 1", "TestWalletSubmit")
    probe(*versions, "ORDER BY version DESC LIMIT 1", "ORDER BY version LIMIT 1", "TestWalletSubmit")
    probe(*versions, "AND version = $3 AND from_status <> to_status ORDER BY revision", "AND $3::bigint > 0 AND from_status <> to_status ORDER BY revision", "TestWalletSubmit")
    probe(store, "wallet_submit.go", "o.ID, o.Principal, o.Percent, o.Controls)", 'o.ID, o.Principal, "", o.Controls)', "TestWalletSubmitBusiness")
    probe(store, "wallet_submit.go", "number, v.Digest)", 'number, "")', "TestWalletSubmitBusiness")
    probe(store, "wallet_submit.go", "	first := false\n", "	first := true\n", "TestWalletSubmitUnsure")
    probe("internal/app/walletauth", "service.go", "err == ErrUnavailable {", "err == ErrUnknown {", "TestWalletSignInUnstored")
    papers = sql, "wallet_papers.sql.go"
    probe(*papers, "WHERE entity_id = $1 AND uid = $2 AND attachment_id = $3\n`", "WHERE entity_id = $1 AND $2::text <> '' AND attachment_id = $3\n`", "TestWalletPapers")
    probe(*papers, "coalesce(owner_id, '') = $4::text", "$4::text IS NOT NULL", "TestWalletPapers")
    probe(*papers, "(slot = 'recoveryIdentity') = $3::boolean", "$3::boolean IS NOT NULL", "TestWalletPaperQuota")
    probe(*papers, " AND created_at > clock_timestamp() - interval '1 day'", "", "TestWalletPaperQuota")
    probe(*papers, "AND scan_status = 'QUARANTINED' AND deleted_at IS NULL\nORDER", "AND deleted_at IS NULL\nORDER", "TestWalletDocuments")
    probe(*papers, "attachment_id = $5 AND scan_status = 'QUARANTINED' AND deleted_at IS NULL", "attachment_id = $5 AND scan_status = 'QUARANTINED'", "TestWalletDocuments")
    probe(*papers, "a.scan_status = 'REJECTED' AND a.scanned_at < clock_timestamp() - interval '7 days'", "a.scan_status = 'REJECTED'", "TestWalletDocuments")
    probe(*papers, "interval '7 days')\n    AND NOT EXISTS (SELECT FROM kyc_application_attachments b WHERE ", "interval '7 days')\n    AND NOT EXISTS (SELECT FROM kyc_application_attachments b WHERE false AND ", "TestWalletDocuments")
    probe(*papers, "r.attachment_id = a.attachment_id)\nORDER BY a.uid", "r.attachment_id = a.attachment_id AND false)\nORDER BY a.uid", "TestWalletDocuments")
    probe(*papers, "a.created_at < clock_timestamp() - interval '7 days'", "true", "TestWalletDocuments")
    probe(*papers, "THEN 'REJECTED' ELSE 'CLEAN' END", "THEN 'CLEAN' ELSE 'REJECTED' END", "TestWalletDocuments")


def kyc_review(probe):
    """OC06: what moves an application, who has its request, and what the customer sees of it."""
    sql, store = "internal/gen/db", "internal/adapters/postgres"
    probe(sql, "wallet_kyc.sql.go", " OR refusal_final AND released_at IS NULL))::boolean", "))::boolean", "TestWalletFinalRefusal")
    probe(sql, "wallet_kyc.sql.go", " AND released_at IS NULL))::boolean", "))::boolean", "TestWalletFinalRefusal")
    probe(sql, "wallet_kyc.sql.go", "AND purpose = 'OPENING' ORDER BY version DESC", "ORDER BY version DESC", "TestWalletRenewal")
    probe(sql, "wallet_auth.sql.go", " AND k.purpose = 'OPENING'", "", "TestWalletRenewal")
    probe(sql, "wallet_kyc.sql.go", " AND from_status <> to_status ORDER BY revision", " ORDER BY revision", "TestWalletFinalRefusal")
    probe(sql, "wallet_review.sql.go", "AND e.request_id = $2::text", "AND e.request_id = $2::text AND false", "TestWalletReviewOrders")
    probe(sql, "wallet_review.sql.go", "coalesce(e.checklist_items, '')::text", "''::text", "TestWalletReviewOrders")
    probe(sql, "wallet_review.sql.go", "OR s.provider = $3::text AND s.environment = $4::text)", "OR $3::text <> '' AND s.environment = $4::text)", "TestWalletProviderSteps")
    probe(sql, "wallet_review.sql.go", "OR s.provider = $3::text AND s.environment = $4::text)", "OR s.provider = $3::text AND $4::text <> '')", "TestWalletProviderSteps")
    probe(sql, "wallet_review.sql.go", "AND a.applicant_type = ANY ($2::text[])", "AND $2::text[] IS NOT NULL", "TestWalletProviderSteps")
    probe(sql, "wallet_review.sql.go", "a.status = 'PENDING_KYC_VENDOR' OR a.status = 'APPROVED_INTERNAL' AND s.status = 'PENDING'", "a.status = 'PENDING_KYC_VENDOR' OR s.status = 'PENDING'", "TestWalletProviderSteps")
    probe(sql, "wallet_review.sql.go", "error_code = '', forgiven = $1,", "error_code = '', forgiven = forgiven + 0 * $1,", "TestWalletProviderLimits")
    probe(sql, "wallet_review.sql.go", "error_code = '', forgiven = $1,", "error_code = '', heard_at = NULL, forgiven = $1,", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "(s.heard_at IS NOT NULL)::boolean AS heard, a.uid", "false AS heard, a.uid", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "(s.status = 'UNKNOWN' OR s.status = 'PENDING' AND s.heard_at IS NOT NULL) AND s.searches > $1::integer", "s.searches > $1::integer", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "(s.status = 'UNKNOWN' OR s.status = 'PENDING' AND s.heard_at IS NOT NULL) AND s.searches > $1::integer", "s.status = 'UNKNOWN' AND s.searches > $1::integer", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "(s.status = 'UNKNOWN' OR s.status = 'PENDING' AND s.heard_at IS NOT NULL) AND s.searches > $1::integer", "s.status IN ('UNKNOWN', 'PENDING') AND s.searches > $1::integer", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "s.searches > $1::integer AND", "$1::integer > 0 AND", "TestWalletProviderHeardResend")
    probe(sql, "wallet_review.sql.go", "THEN least(due_at, greatest(", "THEN greatest(due_at, greatest(", "TestWalletProviderMessages")
    # What the process that speaks to the provider reads, and what the desk sees of it.
    probe(sql, "wallet_review.sql.go", "b.application_id = $2 AND b.version = $3", "$2::text <> '' AND b.version = $3", "TestWalletProviderDossier")
    probe(sql, "wallet_review.sql.go", " AND a.scan_status = 'CLEAN' ORDER BY a.attachment_id", " ORDER BY a.attachment_id", "TestWalletProviderDossier")
    probe(sql, "wallet_review.sql.go", "DO UPDATE SET status = excluded.status, error_code = excluded.error_code", "DO NOTHING", "TestWalletHandoff")
    probe(store, "kyc_dossier.go", "return f.q.ViewKycPaper(", "_ = f.q.ViewKycPaper; return nil; return f.q.ViewKycPaper(", "TestWalletHandoff")
    probe(sql, "ops_system.sql.go", "WHERE h.entity_id = $1 AND h.channel = 'KYC'", "WHERE $1::text <> '' AND h.channel = 'KYC'", "TestOpsHealth")
    probe(sql, "ops_system.sql.go", "WHERE h.entity_id = $1 AND h.channel = 'KYC'", "WHERE h.entity_id = $1", "TestOpsHealth")
    probe(sql, "ops_system.sql.go", "ORDER BY h.checked_at DESC LIMIT 1", "ORDER BY h.checked_at LIMIT 1", "TestOpsHealth")
    # A search belongs to whoever has its number. A message only asks for the next one.
    probe(sql, "wallet_review.sql.go", "SET heard_at = clock_timestamp(),", "SET heard_at = heard_at,", "TestWalletProviderHeardSearches")
    probe(sql, "wallet_review.sql.go", "due_at = CASE WHEN status = 'UNKNOWN' THEN least(", "due_at = CASE WHEN true THEN least(", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "searches = searches + 1, heard_at = NULL,", "searches = searches + 1,", "TestWalletProviderHeardSearches")
    probe(sql, "wallet_review.sql.go", "searched_at + $1::bigint * interval", "searched_at + 0 * $1::bigint * interval", "TestWalletProviderStorm")
    probe(sql, "wallet_review.sql.go", "heard_at = CASE WHEN $1 = 'FAILED' THEN heard_at END,", "heard_at = NULL,", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", " AND s.status <> 'FAILED' AND (s.status, s.error_code) <> ('PENDING', 'DIVERGENT'))", " AND (s.status, s.error_code) <> ('PENDING', 'DIVERGENT'))", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", " AND s.status <> 'FAILED' AND (s.status, s.error_code) <> ('PENDING', 'DIVERGENT'))", " AND s.status <> 'FAILED')", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "(s.status = 'DONE' OR a.status = 'PENDING_KYC_VENDOR' AND s.status <>", "(s.status = 'DONE' OR s.status <>", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "NOT IN ('REFERENCE_LOST', 'DIVERGENT') AND a.status <> 'CLOSED')", "NOT IN ('REFERENCE_LOST', 'DIVERGENT'))", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "s.error_code = 'REFERENCE_LOST' AND a.status <> 'CLOSED')", "s.error_code = 'REFERENCE_LOST')", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "s.error_code = 'DIVERGENT' AND a.status <> 'CLOSED')::bigint", "s.error_code = 'DIVERGENT')::bigint", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "(s.error_code = 'DIVERGENT' OR a.status = 'CLOSED')))::bigint", "a.status = 'CLOSED'))::bigint", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "(s.error_code = 'DIVERGENT' OR a.status = 'CLOSED')))::bigint", "s.error_code = 'DIVERGENT'))::bigint", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "s.heard_at > a.status_at)", "s.heard_at IS NOT NULL)", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "a.uid = $2 AND a.status <> 'CLOSED' AND s.step", "a.uid = $2 AND s.step", "TestWalletReviewDisputed")
    probe(store, "kyc_channel.go", "\t\tif over {\n", "\t\tif false {\n", "TestWalletProviderEnded")
    probe(sql, "wallet_review.sql.go", "ORDER BY l.recorded DESC, l.due_at", "ORDER BY l.due_at", "TestWalletProviderQuestions")
    probe(sql, "wallet_review.sql.go", "AND l.due_at <= clock_timestamp()", "", "TestWalletProviderMessages")
    probe(sql, "wallet_review.sql.go", "(l.claimed_until IS NULL OR l.claimed_until <= clock_timestamp())", "true", "TestWalletProviderQuestions")
    probe(sql, "wallet_review.sql.go", "AND l.provider = $2 AND l.environment = $3", "AND $2::text <> '' AND l.environment = $3", "TestWalletProviderQuestions")
    probe(sql, "wallet_review.sql.go", "AND l.provider = $2 AND l.environment = $3", "AND l.provider = $2 AND $3::text <> ''", "TestWalletProviderQuestions")
    probe(sql, "wallet_review.sql.go", "s.status = 'DONE' AND a.applicant_type = ANY ($4::text[])", "s.status = 'DONE' AND $4::text[] IS NOT NULL", "TestWalletProviderQuestions")
    probe(sql, "wallet_review.sql.go", "AND s.step = 'KYC_SUBMIT' AND s.status = 'DONE' AND", "AND s.step = 'KYC_SUBMIT' AND", "TestWalletProviderMessages")
    probe(sql, "wallet_review.sql.go", "AND s.provider = $3::text AND s.environment = $4::text\n`", "AND $3::text <> '' AND $4::text <> ''\n`", "TestWalletProviderMessages")
    # An answer counts at the level of the request only, and what is not shown is not lost.
    probe(sql, "wallet_review.sql.go", "level = coalesce(level, $3::text)", "level = $3::text", "TestWalletProviderLevel")
    probe(sql, "wallet_review.sql.go", "s.level::text AS level, a.applicant_type", "''::text AS level, a.applicant_type", "TestWalletProviderLevel")
    probe(store, "kyc_channel.go", "if d.Level != job.Level {", "if false {", "TestWalletProviderLevel")
    probe(store, "kyc_channel.go", "&& level != \"\" && level != known.Level {", "&& level != \"\" && level != known.Level && false {", "TestWalletProviderLevel")
    probe(sql, "wallet_review.sql.go", "AND status = 'DONE' AND error_code NOT IN ('DIVERGENT', $1)", "AND status = 'DONE' AND error_code <> 'DIVERGENT'", "TestWalletProviderHidden")
    probe(sql, "ops_system.sql.go", " AND s.provider = h.provider AND", " AND", "TestWalletProviderHidden")
    probe(sql, "ops_system.sql.go", "s.error_code = 'REFERENCE_LOST'", "s.error_code IN ('APPLICANT_HIDDEN', 'REFERENCE_LOST')", "TestWalletProviderHidden")
    probe(sql, "ops_system.sql.go", "s.error_code = 'APPLICANT_HIDDEN'", "s.error_code IN ('APPLICANT_HIDDEN', 'REFERENCE_LOST')", "TestWalletProviderHidden")
    probe(sql, "ops_system.sql.go", "s.provider = h.provider AND a.status = 'PENDING_KYC_VENDOR'", "s.provider = h.provider", "TestWalletProviderHidden")
    # While the store is away nothing goes out, and everything else goes on.
    probe(sql, "wallet_review.sql.go", "($5::boolean OR s.status <> 'PENDING' OR s.heard_at IS NOT NULL)", "($5::boolean OR true)", "TestWalletProviderHidden")
    probe(sql, "wallet_review.sql.go", "($5::boolean OR s.status <> 'PENDING' OR s.heard_at IS NOT NULL)", "$5::boolean", "TestWalletProviderHidden")
    probe(sql, "wallet_review.sql.go", "($5::boolean OR s.status <> 'PENDING' OR s.heard_at IS NOT NULL)", "($5::boolean OR s.status <> 'PENDING')", "TestWalletProviderHeardAlone")
    probe(sql, "wallet_review.sql.go", " OR s.error_code = 'APPLICANT_HIDDEN') AND a.status", ") AND a.status", "TestWalletProviderHidden")
    asked = "lookups.sql.go"
    probe(sql, asked, "SELECT pg_advisory_xact_lock(hashtextextended(", "SELECT pg_try_advisory_xact_lock(hashtextextended(", "TestWalletProviderTurns")
    probe(sql, asked, "l.triggers + excluded.triggers", "l.triggers", "TestWalletProviderMessages")
    probe(sql, asked, "least(l.due_at, excluded.due_at)", "l.due_at", "TestWalletProviderMessages")
    probe(sql, asked, "l.recorded OR excluded.recorded", "l.recorded", "TestWalletInboxRoom")
    probe(sql, asked, "WHERE $6::boolean\n    OR EXISTS", "WHERE $6::boolean AND false\n    OR EXISTS", "TestWalletInboxRoom")
    probe(sql, asked, "AND o.reference = $5 AND o.ended_at IS NULL)", "AND o.reference = $5 AND false)", "TestWalletInboxRoom")
    probe(sql, asked, "AND NOT o.recorded AND o.ended_at IS NULL)", "AND o.ended_at IS NULL)", "TestWalletInboxRoom")
    probe(sql, asked, "AND NOT o.recorded AND o.ended_at IS NULL)", "AND NOT o.recorded)", "TestWalletInboxRoom")
    probe(sql, asked, "AND o.ended_at IS NULL) < $16::integer", "AND o.ended_at IS NULL) >= 0 * $16::integer", "TestWalletInboxRoom")
    probe(sql, asked, "ELSE greatest(clock_timestamp(), asked_at + $5::bigint * interval '1 microsecond') END", "ELSE greatest(clock_timestamp(), asked_at + $5::bigint * interval '1 microsecond') + $4::bigint * interval '1 microsecond' END", "TestWalletProviderMessages")
    probe(sql, asked, "asked_at + $5::bigint * interval", "asked_at + 0 * $5::bigint * interval", "TestWalletProviderQuestions")
    probe(sql, asked, "+ $10::bigint * interval", "+ 0 * $10::bigint * interval", "TestWalletProviderStorm")
    probe(sql, asked, "AND o.reference = $5) + $10", "AND o.reference = $5 AND o.ended_at IS NULL) + $10", "TestWalletProviderStorm")
    probe(sql, asked, "AND o.reference = $5) + $10", "AND $5::text <> '') + $10", "TestWalletProviderStorm")
    probe(sql, asked, "result = CASE WHEN triggers = claimed_triggers THEN $3::text END,", "claimed_triggers = triggers, result = $3::text,", "TestWalletProviderQuestions")
    probe(sql, asked, "AND claimed_by = $7::text", "AND $7::text <> ''", "TestWalletProviderQuestions")
    probe(sql, asked, "AND attempts = $8", "AND $8::integer > 0", "TestWalletProviderSteps")
    probe(sql, asked, "AND reference = $3 AND ended_at IS NULL", "AND reference = $3 AND false", "TestWalletProviderQuestions")
    # The next question of a worker, and an answer that comes too late or gets lost.
    probe(sql, asked, "ORDER BY recorded DESC, due_at, lookup_id", "ORDER BY due_at, lookup_id", "TestWalletQuestionsNext")
    probe(sql, asked, "ORDER BY recorded DESC, due_at, lookup_id", "ORDER BY recorded DESC, lookup_id DESC", "TestWalletQuestionsNext")
    probe(sql, asked, "FOR UPDATE SKIP LOCKED", "FOR UPDATE", "TestWalletQuestionsNext")
    probe(sql, asked, "AND due_at <= clock_timestamp()", "", "TestWalletQuestionsNext")
    probe(sql, asked, "(claimed_until IS NULL OR claimed_until <= clock_timestamp())", "true", "TestWalletQuestionsNext")
    probe(sql, asked, "AND recorded = coalesce($5::boolean, recorded)", "AND ($5::boolean IS NULL OR true)", "TestWalletQuestionsNext")
    probe(sql, asked, "WHERE entity_id = $1 AND provider = $2 AND environment = $3 AND kind = $4\n", "WHERE entity_id = $1 AND $2::text <> '' AND environment = $3 AND kind = $4\n", "TestWalletQuestionsNext")
    probe(sql, asked, "WHERE entity_id = $1 AND provider = $2 AND environment = $3 AND kind = $4\n", "WHERE entity_id = $1 AND provider = $2 AND $3::text <> '' AND kind = $4\n", "TestWalletQuestionsNext")
    probe(sql, asked, "WHERE entity_id = $1 AND provider = $2 AND environment = $3 AND kind = $4\n", "WHERE entity_id = $1 AND provider = $2 AND environment = $3 AND $4::text <> ''\n", "TestWalletQuestionsNext")
    probe(sql, asked, "AND attempts = $8", "AND $8::integer > 0", "TestWalletQuestionsTakenOver")
    probe(store, "lookups.go", "Attempt: q.attempt,", "Attempt: max(q.attempt, 2),", "TestWalletQuestionsTakenOver")
    probe(store, "inbox.go", "return s.transact(ctx, false, func(x *InboxTx) error { return do(ctx, x) })", "return s.transact(ctx, true, func(x *InboxTx) error { return do(ctx, x) })", "TestWalletQuestionsLostCommit")
    probe(sql, "wallet_review.sql.go", " AND s.error_code NOT IN ('REFERENCE_LOST', 'DIVERGENT')", "", "TestWalletProviderLimits")
    probe(sql, "wallet_review.sql.go", "AND s.error_code <> 'DIVERGENT') AND a.status", "AND true) AND a.status", "TestWalletProviderContradiction")
    probe(sql, "wallet_review.sql.go", "\n    AND provider = $4::text\n", "\n    AND provider = $4::text AND status IN ('SENDING', 'UNKNOWN', 'DONE')\n", "TestWalletProviderContradiction")
    probe(sql, "wallet_review.sql.go", "due_at = CASE WHEN status IN ('SENDING', 'UNKNOWN') THEN due_at END", "due_at = due_at", "TestWalletProviderContradiction")
    probe(sql, "wallet_review.sql.go", " OR s.error_code = 'DIVERGENT' AND a.status <> 'CLOSED'\n", " OR s.error_code = 'DIVERGENT'\n", "TestWalletProviderContradiction")
    probe(sql, "wallet_review.sql.go", "SET status = $1 WHERE entity_id = $2 AND uid = $3", "SET status = $1 WHERE entity_id = $2 AND $3::text <> ''", "TestWalletReviewAccounts")
    probe(sql, "wallet_review.sql.go", "AND w.uid = $2 AND v.status = 'ACTIVE')", "AND w.uid = $2)", "TestWalletReviewAccounts")
    probe(store, 'wallet_review.go', 'ok && slices.Contains(ownNumbers, refused.ConstraintName)', 'ok && false && slices.Contains(ownNumbers, refused.ConstraintName)', 'TestWalletReviewOrders')
    probe(store, 'wallet_review.go', 'err = withdrawn{refused} //', '_ = withdrawn{refused} //', 'TestWalletReviewDisputed')
    probe(store, "wallet_auth.go", "errors.Is(err, ErrCommitUnknown) || !*first {", "errors.Is(err, ErrCommitUnknown) {", "TestWalletReviewOrders")
    probe(store, "wallet_review.go", "if err == nil && n != 1 {", "if err == nil && n != 1 && false {", "TestWalletReviewAccounts")
    probe(store, "wallet_review.go", "if err != nil || bank && at.Purpose == \"OPENING\" {", "if err != nil || bank {", "TestWalletReviewAccounts")
    probe(store, "kyc_channel.go", "&& known.Disposition != inbox.Divergent\n", "&& known.Disposition == inbox.Applied\n", "TestWalletProviderMessages")
    probe(store, "kyc_channel.go", "\treturn inbox.Recorded, x.fail(err)", "\tif at, wrong := c.auth.application(ctx, x.Facts, e.Detail[\"application_id\"], 1); wrong == nil {\n\t\t_ = c.decided(ctx, x.Facts, &at, port.State(e.Fact.Outcome), \"\")\n\t}\n\treturn inbox.Recorded, x.fail(err)", "TestWalletProviderMessages")
    probe(store, "kyc_channel.go", "if err == nil && at.Purpose == \"RENEWAL\" {", "if err == nil && at.Purpose == \"RENEWAL\" && false {", "TestWalletRenewal")
    probe(store, "kyc_channel.go", "RefusalFinal: state == port.RejectedFinal", "RefusalFinal: false", "TestWalletFinalRefusal")


def wallet_deposits(probe):
    sql, store, app = "internal/gen/db", "internal/adapters/postgres", "internal/app/deposits"
    probe(app, 'route.go', 'if err := r.tx.Guard(ctx, t.ID.Lock()); err != nil {', 'if err := error(nil); err != nil {', 'TestWalletDepositsTogether')
    probe(app, 'route.go', 'r.tx.Guard(ctx, t.ID.Lock())', 'r.tx.Guard(ctx, t.ID.Key())', 'TestWalletDepositsTogether')
    probe(app, 'route.go', 'seen, err := r.confirm(ctx, &t)', 'if known.Listed {\n\t\treturn Settled, nil // It is known already.\n\t}\n\tseen, err := r.confirm(ctx, &t)', 'TestWalletDepositsWaiting')
    probe(app, 'route.go', 'if !placed && (known.Payer || t.Counterparty == (ports.Secret{})) {', 'if !placed {', 'TestWalletDepositsWaiting')
    probe(app, 'rules.go', 'return inbox.Expected, nil\n}', 'return inbox.Recorded, nil\n}', 'TestWalletDepositsMessages')
    probe(store, 'wallet_deposits.go', 'Network: d.Network, Owner: owner', 'Network: "TRC20", Owner: owner', 'TestWalletDepositsCredited')
    probe(store, 'wallet_deposits.go', 'if err == nil && (accounts.Pool == "" || accounts.Owner == "") {', 'if false {', 'TestWalletDepositsRefused')
    probe(store, 'wallet_deposits.go', 's.store.repeat(ctx, again,', 's.store.repeat(ctx, true,', 'TestWalletDepositsLostCommit')
    probe(store, 'wallet_deposits.go', 's.store.repeat(ctx, again,', 's.store.repeat(ctx, false,', 'TestWalletDepositsLostCommit')
    probe(store, 'wallet_deposits.go', 'review := x.vault.review', 'review := x.vault.kyc', 'TestWalletDepositsCredited')
    probe(store, 'wallet_deposits.go', 'out.Active = who.Status == "ACTIVE"', 'out.Active = who.Status != ""', 'TestWalletDepositsHeld')
    probe(store, 'wallet_deposits.go', 'out.Active = out.Active && !closed', '_ = closed', 'TestWalletDepositsHeld')
    probe(store, 'channel_cases.go', 'case row.Decision == "RECHECK":', 'case row.Decision != "":', 'TestWalletDepositsOwn')
    probe(sql, 'channel_cases.sql.go', 'AND c.content_hmac = ANY ($4::bytea[])', 'AND $4::bytea[] IS NOT NULL', 'TestWalletDepositsRefused')
    probe(sql, 'channel_cases.sql.go', 'seen = seen + 1', 'seen = seen', 'TestWalletDepositsContradicted')
    probe(sql, 'wallet_deposits.sql.go', 'wallet_account_id = $2 FOR NO KEY UPDATE', 'wallet_account_id = $2', 'TestWalletDepositsMeanwhile')
    probe(sql, 'wallet_deposits.sql.go', 'o.asset = \'USD\' AND', 'o.asset = \'USDT\' AND', 'TestWalletDepositsContradicted')
    probe(sql, 'wallet_deposits.sql.go', ')::boolean AS ours', ' AND r.ended_receiver_id IS NULL AND NOT EXISTS (SELECT FROM channel_own_receivers e WHERE e.ended_receiver_id = r.receiver_id))::boolean AS ours', 'TestWalletDepositsOwn')
    probe(sql, 'wallet_deposits.sql.go', '(own_receiver_id IS NOT NULL OR kind = \'PAYOUT\' AND payout_reference IS NULL)', 'own_receiver_id IS NOT NULL', 'TestWalletDepositsOwn')
    probe(sql, 'wallet_deposits.sql.go', 'OR kind = \'PAYOUT\' AND payout_reference IS NULL)', 'OR kind = \'PAYOUT\')', 'TestWalletDepositsOwn')
    probe(sql, 'wallet_deposits.sql.go', '$11::text::numeric,', '$11::text::numeric(38,6),', 'TestWalletDepositsOwn')
    probe(sql, 'wallet_deposits.sql.go', 'c.kind = \'SCREENING_DIVERGENT\' AND c.status <> \'CLOSED\'', 'c.kind = \'SCREENING_DIVERGENT\' AND false', 'TestWalletDepositsContradicted')
    probe(sql, 'wallet_deposits.sql.go', 'c.kind = \'TRANSFER_DIVERGENT\' AND c.status <> \'CLOSED\'', 'c.kind = \'TRANSFER_DIVERGENT\' AND false', 'TestWalletDepositsContradicted')
    probe(sql, 'wallet_deposits.sql.go', 'ORDER BY submitted_at DESC, version DESC LIMIT 1', 'ORDER BY submitted_at, version LIMIT 1', 'TestWalletDepositsHeld')
    probe(sql, 'wallet_deposits.sql.go', 'AND status IN (\'APPROVED_KYC_VENDOR\',', 'AND status IN (\'REJECTED_KYC_VENDOR\', \'APPROVED_KYC_VENDOR\',', 'TestWalletDepositsHeld')
    probe(sql, 'wallet_deposits.sql.go', 'ORDER BY version DESC LIMIT 1', 'ORDER BY version LIMIT 1', 'TestWalletDepositsWaiting')
    probe(sql, 'wallet_deposits.sql.go', 'WHEN d.wallet_account_id IS NULL AND d.journal_id IS NULL THEN', 'WHEN false THEN', 'TestWalletDepositsWaiting')
    probe(sql, 'wallet_deposits.sql.go', 'trim_scale(d.amount)::text AS amount', 'trim_scale(d.amount + t.deducted)::text AS amount', 'TestWalletDepositsCredited')
    probe(sql, 'wallet_deposits.sql.go', 'AND l.recorded AND l.ended_at IS NULL)', 'AND l.recorded)', 'TestWalletDepositsOwn')


def wallet_decisions(probe):
    sql, store, app = "internal/gen/db", "internal/adapters/postgres", "internal/app/deposits"
    probe(app, 'execute.go', 'r.Status == CaseApproved && r.Due', 'r.Due || r.Status == CaseClosed', 'TestWalletDecisionsAdopted')
    probe(app, 'execute.go', 'if !bytes.Equal(at.Digest, digest(at.facts())) {', 'if bytes.Equal(at.Digest, nil) {', 'TestWalletDecisionsChanged')
    probe(app, 'execute.go', 'r.known(ctx, key, known.Adopted)', 'r.known(ctx, key, known.Adopted*0)', 'TestWalletDecisionsAdopted')
    probe(app, 'route.go', 'r.merge(ctx, t, known.Adopted, seen)', 'r.merge(ctx, t, known.Adopted*0, seen)', 'TestWalletDecisionsAdopted')
    probe(app, 'decide.go', 'case !d.Active:', 'case !d.Active || d.Asset == "USDT" && d.Amount.String()[:1] == "0": // Less than the published minimum.', 'TestWalletDepositsCredited')
    probe(store, 'channel_cases.go', 'if was != (ports.Secret{}) {', 'if false {', 'TestWalletDecisionsAdopted')
    probe(store, 'channel_cases.go', 'casePlace("replaced", x.entity', 'casePlace("evidence", x.entity', 'TestWalletDecisionsAdopted')
    probe(store, 'channel_cases.go', 'refused.Code == "23505"', 'refused.Code == "00000"', 'TestWalletDecisionsRefused')
    probe(sql, 'channel_cases.sql.go', 'SET status = \'APPROVED\', approved_by', 'SET status = \'CLOSED\', approved_by', 'TestWalletDecisionsAdopted')
    probe(sql, 'channel_cases.sql.go', 'o.transfer_id = c.transfer_id AND o.case_id <> c.case_id', 'false', 'TestWalletDecisionsChanged')
    probe(sql, 'channel_cases.sql.go', 'UPDATE channel_cases SET attempts = attempts + 1, due_at = clock_timestamp() +', 'UPDATE channel_cases SET attempts = attempts + 1, due_at = clock_timestamp() + 0 *', 'TestWalletDecisionsFailed')
    probe(sql, 'channel_cases.sql.go', 'SELECT case_id FROM channel_cases WHERE entity_id = $1 AND status = \'APPROVED\' AND due_at <= clock_timestamp()', 'SELECT case_id FROM channel_cases WHERE entity_id = $1 AND status = \'APPROVED\'', 'TestWalletDecisionsFailed')
    probe(sql, 'channel_cases.sql.go', 'coalesce(execute_by < clock_timestamp(), false)', 'false', 'TestWalletDecisionsFailed')
    probe(sql, 'channel_cases.sql.go', 'last_seen_at = clock_timestamp(), confirmations = $1,', 'last_seen_at = clock_timestamp(), confirmations = coalesce(confirmations, $1),', 'TestWalletDecisionsAdopted')
    probe(sql, 'wallet_deposits.sql.go', 'coalesce(nullif($2::text, \'\')::numeric, amount)', 'coalesce(nullif($2::text, $2::text)::numeric, amount)', 'TestWalletDecisionsAdopted')


def wallet_reports(probe):
    """OC08 after its review: what several reports say about the same money, and what two people register."""
    sql, store, app = "internal/gen/db", "internal/adapters/postgres", "internal/app/deposits"
    probe(app, 'decide.go', 'if !final || seen == nil {\n\t\t\treturn', 'if !final {\n\t\t\treturn', 'TestWalletReportsRecede')
    probe(app, 'route.go', 'r.tell(Receded, key)', '_ = Receded', 'TestWalletReportsRecede')
    probe("internal/ports", 'statement.go', 'numbered.MatchString(id.ExternalTxID)', 'named.MatchString(id.ExternalTxID)', 'TestWalletReportsOddLines')
    probe("internal/ports", 'statement.go', 'len(t.Counterparty.Reveal()) <= longest && ', '', 'TestWalletReportsOddLines')
    probe("internal/ports", 'statement.go', ' && id.LineIndex <= math.MaxInt32', ' && id.LineIndex <= math.MaxUint32', 'TestWalletReportsOddLines')
    probe("internal/ports", 'statement.go', '{t.PayoutID, t.Destination}, func', '{t.PayoutID}, func', 'TestWalletReportsOddLines')
    probe(app, 'review.go', '} else if err == nil && !known.Final {', '} else if err == nil && false {', 'TestWalletReportsKept')
    probe(sql, 'wallet_deposits.sql.go', "AND f.stage = 'FINAL'", "AND f.stage <> 'NONE'", 'TestWalletReportsKept')
    probe(store, 'channel_cases.go', 'c.Final != nil && (!row.Final || row.Unbooked)', '(!row.Final || row.Unbooked)', 'TestWalletReportsKept')
    probe(store, 'channel_cases.go', 'c.Final != nil && (!row.Final || row.Unbooked)', 'c.Final != nil && row.Unbooked', 'TestWalletReportsKept')
    probe(sql, 'channel_cases.sql.go', "d.journal_id IS NULL AND d.status <> 'REVERSED')", "d.status <> 'REVERSED')", 'TestWalletDecisionsScreened')
    probe(sql, 'wallet_deposits.sql.go', 'wallet_high_risk(d.entity_id, d.transfer_id)::boolean', 'false', 'TestWalletReportsRisk')
    probe(sql, 'channel_cases.sql.go', "coalesce(s.outcome, '')::text AS risk", "''::text AS risk", 'TestWalletReportsRisk')
    probe(app, 'route.go', 'return at, Pending, final, nil\n}', 'return at, Pending, final || true, nil\n}', 'TestWalletReportsOwn')
    probe(sql, 'wallet_deposits.sql.go', "coalesce(nullif($3::text, '')::numeric, deducted)", "coalesce(deducted, nullif($3::text, '')::numeric)", 'TestWalletReportsOwn')
    probe(sql, 'lookups.sql.go', 'misses = misses + $1::boolean::integer', 'misses = misses + ($1::boolean OR true)::integer', 'TestWalletReportsNotFound')
    probe(sql, 'lookups.sql.go', 'case_ids = l.case_ids || excluded.case_ids', 'case_ids = l.case_ids', 'TestWalletReportsNotFound')
    probe(sql, 'lookups.sql.go', "WHERE c <> ALL (coalesce($2::bigint[], '{}'))", 'WHERE $2::bigint[] IS NULL OR true', 'TestWalletReportsNotFound')
    probe(store, 'lookups.go', 'Triggers: int32(min(len(cases), 1))', 'Triggers: 0*int32(min(len(cases), 1))', 'TestWalletReportsNotFound')
    probe(app, 'service.go', 's.patience.lost(q, found, end.Result) {', 'false {', 'TestWalletReportsNotFound')
    probe(sql, 'wallet_deposits.sql.go', "d.status IN ('COMPLIANCE_HOLD', 'RETURNING') AND d.kyt_result IS NULL", "d.status IN ('COMPLIANCE_HOLD', 'RETURNING') AND false", 'TestWalletReportsDone')
    probe(sql, 'wallet_deposits.sql.go', "d.status IN ('OBSERVED', 'CONFIRMING', 'KYT_PENDING') OR", "true OR", 'TestWalletReportsDone')
    probe(sql, 'channel_cases.sql.go', '= channel_place(r.network, r.provider, r.location) ORDER', 'IS NOT NULL ORDER', 'TestWalletReportsPlaces')
    probe(app, 'route.go', 'if err == nil && at.Ours {', 'if err == nil && at.Ours && false {', 'TestWalletReportsPlaces')
    probe(sql, 'wallet_deposits.sql.go', "pg_advisory_xact_lock_shared(hashtextextended('channel-place/'", "pg_advisory_xact_lock_shared(hashtextextended('elsewhere/'", 'TestWalletDepositsMeanwhile')
    probe(store, 'channel_cases.go', 'err = errors.Join(deposits.ErrSealed, err)', '_ = deposits.ErrSealed', 'TestWalletReportsRecalled')
    probe(app, 'review.go', 'if at.Attempts == 0 {', 'if at.Attempts < 0 {', 'TestWalletReportsRecalled')
    probe(app, 'review.go', 'replay, err = do(ctx, tx, at)', 'if _, err = tx.Case(ctx, id); err != nil {\n\t\t\treturn err\n\t\t}\n\t\treplay, err = do(ctx, tx, at)', 'TestWalletReportsRecalled')
    probe(app, 'route.go', 'return Settled, r.respelled(ctx, known.Other, t)', '_, err := r.about(ctx, secondSpelling, known.Other, t, nil)\n\t\treturn Settled, err', 'TestWalletReportsSpelled')
    probe(sql, 'channel_cases.sql.go', "o.kind IN ('TRANSFER_DIVERGENT', 'SECOND_SPELLING')", "o.kind = 'TRANSFER_DIVERGENT'", 'TestWalletReportsSpelled')
    probe(app, 'route.go', 'if divergent {\n\t\twhy = nil', 'if false && divergent {\n\t\twhy = nil', 'TestWalletReportsFinalByAnother')
    probe(app, 'service.go', 'if len(end.Returned) < len(q.Cases) {', 'if false {', 'TestWalletReportsUnreadable')
    probe(store, 'channel_cases.go', 'Evidence: ports.NewSecret(string(text))}, err', 'Evidence: ports.NewSecret(string(text))}, x.fail(err)', 'TestWalletReportsUnreadable')
    probe(app, 'service.go', 'if err := r.tx.Guard(ctx, q.Transfer.Lock()); err != nil {\n\t\treturn err\n', 'if err := error(nil); err != nil {\n\t\treturn err\n', 'TestWalletReportsReopened')
    probe(app, 'service.go', 'Missed: found != Unreachable && !r.ours}', 'Missed: found != Unreachable}', 'TestWalletReportsLost')
    probe(app, 'service.go', 'end.Result, end.Wait = Lost, 0', '_ = Lost', 'TestWalletReportsLost')
    probe("internal/ports", 'statement.go', ' && dated(t.At)', '', 'TestWalletReportsOddLines')
    probe(sql, 'channel_cases.sql.go', "WHERE entity_id = $1 AND status = 'PROPOSED' AND requested_at", 'WHERE entity_id = $1 AND requested_at', 'TestWalletReportsRecalled')
    probe(sql, 'channel_cases.sql.go', "AND requested_at < clock_timestamp() - $2::bigint", "AND requested_at < clock_timestamp() - 0 * $2::bigint", 'TestWalletReportsRecalled')
    probe(sql, 'channel_cases.sql.go', "AND first_seen_at < clock_timestamp() - $2::bigint * interval '1 microsecond'", "AND first_seen_at < clock_timestamp() - 0 * $2::bigint * interval '1 microsecond'", 'TestWalletReportsRecalled')
    probe(app, 'register.go', 'case to == CaseApproved && known.By == by:', 'case false:', 'TestWalletDecisionsReceivers')
    probe(sql, 'channel_cases.sql.go', '(content = $1::text::jsonb)::boolean AS same', '($1::text IS NOT NULL)::boolean AS same', 'TestWalletDecisionsReceivers')
    probe(sql, 'wallet_rekey.sql.go', 'least(content_hmac_key_version, evidence_key_version, replaced_key_version) < $3::integer', 'content_hmac_key_version < $3::integer', 'TestWalletNewKeyChannels')
    probe(sql, 'wallet_rekey.sql.go', 'least(content_hmac_key_version, evidence_key_version, replaced_key_version) < $3::integer', 'least(content_hmac_key_version, evidence_key_version) < $3::integer', 'TestWalletNewKeyChannels')
    probe(sql, 'wallet_rekey.sql.go', 'least(u.email_hmac_key_version, u.email_key_version) < $3::integer', 'u.email_hmac_key_version < $3::integer', 'TestWalletNewKeyHalves')
    probe(sql, 'wallet_rekey.sql.go', 'least(payload_hmac_key_version, payload_key_version) < $3::integer', 'payload_hmac_key_version < $3::integer', 'TestWalletNewKeyHalves')
    probe(sql, 'wallet_rekey.sql.go', 'least(a.payload_key_version, a.content_hmac_key_version) < $3', 'a.payload_key_version < $3', 'TestWalletNewKeyHalves')


def wallet_payees(probe):
    """OC09: what two processes, two keys and two customers do to the payout targets."""
    sql, store = "internal/gen/db", "internal/adapters/postgres"
    probe(sql, "wallet_payees.sql.go", "a.uid = $2 AND b.client_beneficiary_id", "$2::text <> '' AND b.client_beneficiary_id", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "a.uid = $2 AND b.saved AND b.deleted_at IS NULL", "$2::text <> '' AND b.saved AND b.deleted_at IS NULL", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "a.uid = $2 AND b.saved AND b.deleted_at IS NULL", "a.uid = $2 AND b.deleted_at IS NULL", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "a.uid = $2 AND b.saved AND b.deleted_at IS NULL", "a.uid = $2 AND b.saved", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "a.uid = $2\n    AND b.beneficiary_id", "$2::text <> ''\n    AND b.beneficiary_id", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "b.beneficiary_id = $3 AND b.saved AND", "b.beneficiary_id = $3 AND", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "b.wallet_account_id = $4 AND b.saved AND b.deleted_at IS NULL", "b.wallet_account_id = $4 AND b.deleted_at IS NULL", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "b.wallet_account_id = $4 AND b.saved AND b.deleted_at IS NULL", "b.wallet_account_id = $4 AND b.saved", "TestWalletPayees")
    probe(sql, "wallet_payees.sql.go", "interval '1 hour' > clock_timestamp())", "interval '1 hour' > clock_timestamp() + interval '1 day')", "TestWalletPayeeRefused")
    probe(sql, "wallet_payees.sql.go", "t.consumed_at IS NULL AND", "", "TestWalletPayeeRefused")
    probe(sql, "wallet_payees.sql.go", "t.expires_at > clock_timestamp()", "t.expires_at IS NOT NULL", "TestWalletPayeeRefused")
    probe(sql, "wallet_payees.sql.go", "last_step < $4", "last_step < 9000000000 + $4", "TestWalletPayeeRefused")
    probe(sql, "wallet_rekey.sql.go", "FROM wallet_beneficiaries WHERE entity_id = $1 AND beneficiary_id > $2", "FROM wallet_beneficiaries WHERE deleted_at IS NULL AND entity_id = $1 AND beneficiary_id > $2", "TestWalletPayeeKeys")
    probe(sql, "wallet_rekey.sql.go", "intent_hmac_key_version = CASE WHEN $4::bytea IS NOT NULL THEN $2::integer END", "intent_hmac_key_version = intent_hmac_key_version", "TestWalletPayeeKeys")
    probe(store, "wallet_payees.go", "return walletauth.ErrConflict, s.log(ctx, f, from, uid, n.event, \"NUMBER_REUSED\")", "return granted, withdrawn{walletauth.ErrConflict}", "TestWalletPayeeNumbers")
    probe(store, "wallet_payees.go", "walletauth.ErrToken, s.mistake(ctx, f, from, who.UID, wrong)", "walletauth.ErrToken, nil", "TestWalletPayeeNumbers")
    probe(store, "wallet_payees.go", "int(row.Failures) == c.allowed {", "int(row.Failures) > c.allowed {", "TestWalletPayeeNumbers")
    probe(store, "wallet_payees.go", "Digests: s.places(e.Content).all,", "Digests: [][]byte{s.places(e.Content).current},", "TestWalletPayeeKeys")
    probe(store, "wallet_payees.go", "Held: s.vault.versions()", "Held: append(s.vault.versions(), 2)", "TestWalletPayeeKeys")
    probe(store, "wallet_payees.go", "key, missing := s.vault.key(int32(number))", "key, missing := s.vault.key(s.vault.current)", "TestWalletPayeeKeys")
    probe(store, "wallet_payees.go", "\t\tif hmac.Equal([]byte(payeeLink(", "\t\tif true || hmac.Equal([]byte(payeeLink(", "TestWalletPayeeRefused")
    probe(store, "wallet_payees.go", "proof); err != nil || refusal != granted {\n\t\treturn reason,", "proof); err != nil || refusal != granted && errors.Is(e.Wrong, walletauth.ErrUnavailable) {\n\t\treturn reason,", "TestWalletPayeeRefused")
    probe(store, "wallet_payees.go", "\tif saved != \"\" {", "\tif saved != \"\" && false {", "TestWalletPayeeRefused")
    probe(store, "wallet_payees.go", "guardTarget + daily, s.rules.Targets,", "guardTarget + daily, 1000,", "TestWalletPayeeMail")
    probe(store, "wallet_auth.go", "errors.Is(err, ErrCommitUnknown) || !*first {", "!*first {", "TestWalletPayeeCommitLost")
    probe(store, "wallet_auth.go", "errors.Is(err, ErrCommitUnknown) || !*first {", "errors.Is(err, ErrCommitUnknown) {", "TestWalletPayeeWaits")


def wallet_withdrawals(probe):
    """OC09: what a withdrawal costs, what it freezes under which locks, and who sees it."""
    for case in [
        ("internal/gen/db", "wallet_withdrawals.sql.go", "control = 'WITHDRAWAL' AND NOT halted", "control = 'WITHDRAWAL'", "TestWithdrawalPreview"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "entity_id = $1 AND control = 'WITHDRAWAL'", "$1::text <> '' AND control = 'WITHDRAWAL'", "TestWithdrawalPreview"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "ORDER BY revision DESC", "ORDER BY revision", "TestWithdrawalPreview"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "WHERE entity_id = $1 AND rail = $2", "WHERE $1::text <> '' AND rail = $2", "TestWithdrawalPreview"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "AND charge_bearer IS NOT DISTINCT FROM $3::text", "AND ($3::text IS NULL OR true)", "TestWithdrawalPreview"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "AND a.uid = $2 AND", "AND $2::text <> '' AND", "TestWithdrawalReads"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "(w.withdrawal_id = $3::text OR", "($3::text IN (w.withdrawal_id, w.client_withdrawal_id) OR", "TestWithdrawalReads"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "OR w.client_withdrawal_id = $4::text)", "OR $4::text IN (w.withdrawal_id, w.client_withdrawal_id))", "TestWithdrawalReads"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "trim_scale(w.charged_fee)::text AS charged_fee", "trim_scale(w.fee)::text AS charged_fee", "TestWithdrawalReads"),
        ("internal/adapters/postgres", "wallet_auth.go", " && unseen && !quiet {", " && unseen {", "TestWalletSignIn"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "WHERE a.entity_id = $1 AND a.uid", "WHERE $1::text <> '' AND a.uid", "TestWithdrawalReads"),
        ("internal/adapters/postgres", "wallet_payees.go", "\tif e.Number != \"\" {", "\tif true {", "TestWithdrawalSubmit"),
        ("internal/adapters/postgres", "wallet_payees.go", "TargetHmac: payeeWhere(key, s.entity, e.Content), DisplayTarget", "TargetHmac: payeeWhere(key, s.entity+account, e.Content), DisplayTarget", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_payees.go", "WalletPlacesClosedParams{EntityID: entity, Digests: digests,", "WalletPlacesClosedParams{EntityID: entity, Digests: digests[:1],", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_payees.go", "return closed(of[n-1])", "return closed(nil)", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_payees.go", "of[i] = s.places(c).all", "of[i] = [][]byte{s.places(c).current}", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tp.renamed = old != typed.Full\n", "\tif old != typed.Full {\n\t\treturn \"SAVED_BEFORE\", payees.ErrSaved, nil\n\t}\n", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_payees.go", "places, s.vault.versions())", "places, append(s.vault.versions(), 2))", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_orders.go", "numbers{\"WITHDRAWAL_NUMBER\",", "numbers{guardNumber,", "TestWithdrawalNumbers"),
        ("internal/adapters/postgres", "wallet_orders.go", "p.aim, p.limits, p.hold}", "p.aim, p.hold, p.limits}", "TestWithdrawalLockOrder"),
        ("internal/adapters/postgres", "wallet_orders.go", "Entity: p.entity, Key: \"WITHDRAWAL\"}", "Entity: p.entity, Key: \"PAYOUT\"}", "TestWithdrawalLockOrder"),
        ("internal/adapters/postgres", "wallet_orders.go", "Kind: \"WITHDRAW_FEES\"", "Kind: \"RECON_LIMITS\"", "TestWithdrawalOvertaken"),
        ("internal/adapters/postgres", "wallet_orders.go", "Key: p.account + \"/\" + currency,", "Key: p.account,", "TestWithdrawalLockOrder"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif err = p.f.lockAccounts(ctx, []Journal{p.journal()}); err != nil {", "\tif false {", "TestWithdrawalOvertaken"),
        ("internal/adapters/postgres", "wallet_orders.go", "address.Spelling(network, p.e.Content.Target.Target.Number)", "address.Spelling(\"\", p.e.Content.Target.Target.Number)", "TestWithdrawalReasons"),
        ("internal/adapters/postgres", "wallet_orders.go", "\t\tnetwork = \"\"\n", "\t\t_ = network\n", "TestWithdrawalReasons"),
        ("internal/adapters/postgres", "wallet_orders.go", "err := f.bound(ctx, orderWait, orderWhole)\n\t\tif", "err := f.bound(ctx, orderWait, 0)\n\t\tif", "TestWithdrawalHangs"),
        ("internal/adapters/postgres", "wallet_orders.go", "err := f.bound(ctx, orderWait, orderWhole)\n\t\tif", "err := f.bound(ctx, 5*orderWait, 5*orderWait)\n\t\tif", "TestWithdrawalHangs"),
        ("internal/adapters/postgres", "wallet_orders.go", "if err := f.bound(ctx, orderWait, orderWhole); err", "if err := f.bound(ctx, 5*orderWait, orderWhole); err", "TestWithdrawalHangs"),
        ("internal/adapters/postgres", "wallet_orders.go", "if err := f.bound(ctx, orderWait, orderWhole); err", "if err := f.bound(ctx, orderWait, 0); err", "TestWithdrawalHangs"),
        ("internal/adapters/postgres", "wallet_policy.go", "f.bound(ctx, stopWait, 0)", "f.bound(ctx, 0, 0)", "TestPolicyStopHeld"),
        ("internal/adapters/postgres", "wallet_orders.go", "[]int64{int64(target.TargetHmacKeyVersion)}", "[]int64{1, 2}", "TestWithdrawalClosedPlace"),
        ("internal/adapters/postgres", "wallet_orders.go", "controls = []string{\"WITHDRAWAL\", \"PAYOUT\"}", "controls = []string{\"PAYOUT\", \"WITHDRAWAL\"}", "TestWithdrawalLockOrder"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "b.beneficiary_id = $3 AND b.saved AND b.deleted_at IS NULL", "b.beneficiary_id = $3 AND b.deleted_at IS NULL", "TestWithdrawalSubmit"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "b.wallet_account_id = $2 AND b.beneficiary_id = $3", "$2::text <> '' AND b.beneficiary_id = $3", "TestWithdrawalRefused"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "clock_timestamp() - make_interval(hours => $1::integer)", "clock_timestamp() - 0 * make_interval(hours => $1::integer)", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "a.wallet_account_id = $2 FOR NO KEY UPDATE", "a.wallet_account_id = $2", "TestWithdrawalOvertaken"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "a.entity_id = $1 AND a.network = $2::text", "$1::text <> '' AND a.network = $2::text", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "THEN lower(a.address)", "THEN a.address", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "OR EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place", "OR false AND EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "OR EXISTS (SELECT FROM channel_own_receivers r WHERE r.network IS NULL", "OR false AND EXISTS (SELECT FROM channel_own_receivers r WHERE r.network IS NULL", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "wallet_virtual_accounts v WHERE v.entity_id = $1 AND", "wallet_virtual_accounts v WHERE", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "AND v.provider_reference = $3::text)", "AND v.virtual_account_id = $3::text)", "TestWithdrawalReasons"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "AND NOT c.halted) <", ") <", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "c.entity_id = a.entity_id AND c.control", "c.control", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "c.entity_id = a.entity_id AND c.uid = a.uid AND", "c.entity_id = a.entity_id AND", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "c.hours * interval '1 hour' > clock", "c.hours * interval '2 hours' > clock", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_payees.sql.go", "ORDER BY b.beneficiary_id FOR SHARE", "ORDER BY b.beneficiary_id", "TestWithdrawalLockOrder"),
        ("internal/gen/db", "wallet_payees.sql.go", "ORDER BY b.beneficiary_id FOR SHARE", "ORDER BY b.beneficiary_id DESC FOR SHARE", "TestWithdrawalLockOrder"),
        ("internal/gen/db", "wallet_withdrawals.sql.go", "withdrawal_id = $2 FOR NO KEY UPDATE", "withdrawal_id = $2", "TestWithdrawalLockOrder"),
        ("internal/gen/db", "wallet_payees.sql.go", " OR b.beneficiary_id = $3::text)", " OR false AND b.beneficiary_id = $3::text)", "TestWithdrawalBlocks"),
        ("internal/adapters/postgres", "wallet_orders.go", "\tif now.TargetHmacKeyVersion != target.TargetHmacKeyVersion {", "\tif false {", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_payees.sql.go", "b.entity_id = $3 AND b.revoked_at IS NOT NULL", "b.entity_id = $3", "TestWithdrawalBlocks"),
        ("internal/gen/db", "wallet_payees.sql.go", "b.entity_id = $3 AND b.wallet_account_id = $4 AND", "b.entity_id = $3 AND $4::text <> '' AND", "TestWithdrawalClosedPlace"),
        ("internal/gen/db", "wallet_rekey.sql.go", "least(intent_hmac_key_version, request_key_version) < $3::integer", "intent_hmac_key_version < $3::integer", "TestWithdrawalNewKey"),
        ("internal/gen/db", "wallet_rekey.sql.go", "least(intent_hmac_key_version, request_key_version) < $3::integer", "request_key_version < $3::integer", "TestWithdrawalNewKey"),
        ("internal/gen/db", "wallet_rekey.sql.go", "wallet_withdrawals WHERE intent_hmac_key_version <> $1::integer OR request_key_version <> $1::integer", "wallet_withdrawals WHERE intent_hmac_key_version <> $1::integer", "TestWithdrawalNewKey"),
        ("internal/gen/db", "wallet_rekey.sql.go", "wallet_withdrawals WHERE intent_hmac_key_version <> $1::integer OR request_key_version <> $1::integer", "wallet_withdrawals WHERE request_key_version <> $1::integer", "TestWithdrawalNewKey"),
        ("internal/adapters/postgres", "wallet_orders.go", "IntentHmac: intent(s.vault.keys[s.vault.current].digest)", "IntentHmac: row.IntentHmac", "TestWithdrawalNewKey"),
    ]:
        probe(*case)


def wallet_console(probe):
    """OC07: the list, one application, and a decision with everything that belongs to it."""
    store, ops, sql = "internal/adapters/postgres", "internal/app/operations", "internal/gen/db"
    for case in [
        (store, 'permission.go', 'if r.Surface == identity.Operations {\n\t\terr = retry', 'if false {\n\t\terr = retry', 'TestWalletConsoleDeadlock/goes_on'),
        (store, 'ops_wallet.go', 'Content: ops.ContentNone, Email', 'Content: ops.ContentLocked, Email', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', "coalesce(d.application_id, '')", "coalesce(a.application_id, '')", 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', "coalesce(a.applicant_type, d.applicant_type, '')", "coalesce(a.applicant_type, '')", 'TestWalletConsoleList'),
        (store, 'ops_wallet.go', 'Balances: s.Has("BALANCE_READ")', 'Balances: true', 'TestWalletConsoleList'),
        (store, 'ops_wallet.go', 'if d.keys == nil {\n\t\treturn ops.ContentLocked', 'if d.keys == nil {\n\t\treturn ops.ContentShown', 'TestWalletConsoleKeys'),
        (store, 'ops_wallet.go', 'intent = intent.Proposal()', '_ = intent.Proposal()', 'TestWalletConsolePairs'),
        (store, 'ops_wallet.go', 'was == nil || *was != in {', 'was == nil {', 'TestWalletConsoleReview'),
        (store, 'ops.go', 'read = cmp.Or(ops.WalletGrant(row.Action), read)', '_ = cmp.Or(read)', 'TestWalletConsoleReview'),
        (ops, 'access.go', 'a.Resource = id.WalletCompliance', '_ = id.WalletCompliance', 'TestWalletConsoleRoles'),
        (store, 'ops_wallet.go', 'if in.Action == kyc.Approve && !d.Preview {', 'if false {', 'TestWalletConsoleApproval'),
        (store, 'ops_wallet.go', 'return len(left) == 0, err', 'return len(left) >= 0, err', 'TestWalletConsoleApproval'),
        (store, 'permission.go', 'cmp.Or(f.opened, ev.Resource)', 'cmp.Or(ev.Resource, f.opened)', 'TestWalletConsoleApproval'),
        # Who looks at what, how often, and what counts as seen.
        (store, 'ops_views.go', 'view.ApplicationID, view.Version = at.ApplicationID, at.Version', '_ = view', 'TestWalletRecoveryViews'),
        (store, 'ops_views.go', 'if !at.Bound {', 'if false {', 'TestWalletPaperViews'),
        (store, 'ops_views.go', 'if at.content != ops.ContentShown {', 'if false {', 'TestWalletFieldViews'),
        (sql, 'ops_wallet.sql.go', "pg_advisory_xact_lock(hashtextextended('kyc-views:'", "abs(hashtextextended('kyc-views:'", 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', 'count(DISTINCT v.page) >= max', 'count(v.page) >= max', 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "v.viewer = $4 AND v.shown_at IS NOT NULL", "$4::text <> '' AND v.shown_at IS NOT NULL", 'TestWalletConsoleApproval'),
        (sql, 'ops_wallet.sql.go', "v.viewer = $4 AND v.shown_at IS NOT NULL", "v.viewer = $4", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "AND v.version = $7::bigint\n", "AND $7::bigint > 0\n", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "THEN v.purpose = 'INITIAL_REVIEW' AND v.application_id", "THEN v.application_id", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "ELSE v.recovery_id = $5::text END", "ELSE v.recovery_id IS NOT NULL END", 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', "AND (v.shown_at IS NOT NULL OR v.created_at > clock_timestamp() - interval '1 minute')", "", 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', "(v.shown_at IS NOT NULL OR v.created_at > clock_timestamp() - interval '1 minute')", "v.shown_at IS NOT NULL", 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', 'SELECT max(p.hour) AS hour, max(p.day) AS day', 'SELECT sum(p.hour) AS hour, sum(p.day) AS day', 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', 'FROM pages p GROUP BY p.attachment_id\n', 'FROM pages p\n', 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', "UNION ALL SELECT count(*) FILTER (WHERE v.created_at > clock_timestamp() - interval '1 hour')", 'UNION ALL SELECT count(*)', 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', "v.viewer = $2 AND v.created_at > clock_timestamp() - interval '24 hours'\n)", 'v.viewer = $2\n)', 'TestWalletViewLimits'),
        (sql, 'ops_wallet.sql.go', "WHERE entity_id = $2 AND view_id = $3 AND shown_at IS NULL", "WHERE $2::text <> '' AND view_id = $3 AND shown_at IS NULL", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "view_id = $3 AND shown_at IS NULL", "view_id = $3", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "b.version = a.version\n    AND b.attachment_id = $1::text", "b.version = a.version\n    AND $1::text <> ''", 'TestWalletPaperViews'),
        (sql, 'ops_wallet.sql.go', "a.attachment_id = $3 AND a.scan_status = 'CLEAN' AND a.purged_at IS NULL FOR SHARE", "a.attachment_id = $3 AND a.scan_status = 'CLEAN' FOR SHARE", 'TestWalletPaperViews'),
        (store, 'ops_views.go', '"REVIEW:"+r.ReviewID+":DECISION", r.DecisionKeyVersion', '"REVIEW:"+r.ReviewID+":REASON", r.DecisionKeyVersion', 'TestWalletConsolePairs'),
        (sql, 'ops_wallet.sql.go', "AND version = $3 AND status <> 'PENDING' ORDER BY created_at", 'AND version = $3 ORDER BY created_at', 'TestWalletConsolePairs'),
        (ops, 'views.go', 'errors.As(err, &refused)', 'errors.As(err, &refused) && false', 'TestWalletPage'),
        ('internal/app/kyc', 'viewer.go', 'if err = v.Shown(ctx, in.View, out.Pages); err != nil {', 'if false {', 'TestWalletPage'),
        ('internal/app/kyc', 'viewer.go', '\tif !ok {', '\tif !ok && false {', 'TestWalletPage'),
        (ops, 'access.go', 'q.Resource + ":" + q.ID}', 'q.Resource}', 'TestWalletConsoleApproval'),
        (sql, 'ops_wallet.sql.go', "v.purpose = 'OPENING'", "v.purpose <> ''", 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY v.version DESC LIMIT 1) a', 'ORDER BY v.version LIMIT 1) a', 'TestWalletConsoleReview'),
        (sql, 'ops_wallet.sql.go', 'w.uid IS NOT NULL THEN trim_scale', 'true THEN trim_scale', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'coalesce(-b.balance, 0)', 'coalesce(b.balance, 0)', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'trim_scale(coalesce(-b.balance, 0))', 'coalesce(-b.balance, 0)', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', '::bigint, u.uid) < ($8::bigint, $9::text)', "::bigint, '') < ($8::bigint, $9::text)", 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY registered_us DESC, u.uid DESC', 'ORDER BY registered_us, u.uid DESC', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY registered_us DESC, u.uid DESC', 'ORDER BY registered_us DESC, u.uid', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', ' OR d.application_id = $5::text)', ')', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'FROM u.registered_at) * 1000000)::bigint < $7::bigint', 'FROM u.registered_at) * 1000000)::bigint <= $7::bigint', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', 'coalesce(a.applicant_type, d.applicant_type) = $4::text', 'a.applicant_type = $4::text', 'TestWalletConsoleList'),
        (sql, 'ops_wallet.sql.go', "'Code', CASE WHEN p.status = 'PENDING' THEN '' ELSE p.reason_code END", "'Code', p.reason_code", 'TestWalletConsolePairs'),
        (sql, 'ops_wallet.sql.go', "'Reference', CASE WHEN p.status = 'PENDING' THEN '' ELSE p.reference END", "'Reference', p.reference", 'TestWalletConsolePairs'),
        (sql, 'ops_wallet.sql.go', "AND now.at >= p.created_at + interval '168 hours' THEN", 'AND false THEN', 'TestWalletConsolePairs'),
        (sql, 'ops_wallet.sql.go', '(a.version = $3::bigint OR $3::bigint = 0)', '($3::bigint >= 0)', 'TestWalletConsoleReview'),
        (sql, 'ops_wallet.sql.go', 'AND e.version = a.version)', 'AND e.version <= a.version)', 'TestWalletConsoleReview'),
        (sql, 'ops_wallet.sql.go', "'Note', e.note_cipher IS NOT NULL", "'Note', false", 'TestWalletConsoleReview'),
        (sql, 'wallet_review.sql.go', "clock_timestamp() >= created_at + interval '168 hours'", 'clock_timestamp() < created_at', 'TestWalletConsolePairs'),
        (sql, 'wallet_review.sql.go', '(p.review_id = $2::text OR p.decision_request = $2::text)', 'p.review_id = $2::text', 'TestWalletConsolePairs'),
        # The review of a request for recovery.
        (store, 'ops_recovery.go', 'if at.ReviewedBy == "" {\n\t\tfirst :=', 'if false {\n\t\tfirst :=', 'TestWalletRecoveryFund'),
        (store, 'ops_recovery.go', 'case !d.Preview:', 'case false:', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', 'case at.ApplicationID == "":', 'case false:', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', 'err != nil || len(left) == 0 {', 'err != nil || len(left) >= 0 {', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', ' || !at.Current:', ':', 'TestWalletRecoveryRaces'),
        (store, 'ops_recovery.go', 'if c.Seen() != agreement(at) {', 'if false {', 'TestWalletRecoveryRaces'),
        (store, 'ops_recovery.go', 'if c.Seen() != agreement(at) {', 'if false {', 'TestWalletRecoveryConsole'),
        (sql, 'ops_wallet.sql.go', ' + (r.reviewed_by IS NOT NULL)::integer)::bigint AS agreements', ')::bigint AS agreements', 'TestWalletRecoveryConsole'),
        (sql, 'ops_wallet.sql.go', '((SELECT count(*) FROM wallet_recovery_lapses l WHERE l.entity_id = r.entity_id AND l.recovery_id = r.recovery_id) + ', '(', 'TestWalletReviewerLeaves'),
        (store, 'ops_recovery.go', 'if _, err = f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.Entity, Uid: uid}); err != nil {', 'if err != nil {', 'TestWalletRecoveryRaces'),
        (sql, 'ops_wallet.sql.go', 'CASE WHEN r.review_request = $1::text THEN', 'CASE WHEN true THEN', 'TestWalletRecoveryConsole'),
        (sql, 'ops_wallet.sql.go', 'coalesce(l.review_reason, CASE', 'coalesce(NULL, CASE', 'TestWalletReviewerLeaves'),
        (store, 'ops_recovery.go', 'err == nil && !same {', 'err == nil && !same && false {', 'TestWalletRecoveryConsole'),
        (store, 'ops_recovery.go', 'recoveryRules.Cooldown', 'walletauth.Day/2', 'TestWalletRecoveryConsole'),
        (store, 'ops_recovery.go', 'FundRevision: at.FundRevision}', '}', 'TestWalletRecoveryFund'),
        (store, 'ops_recovery.go', 'c.Last, c.At = rows[size-1].RecoveryID, rows[size-1].SubmittedUs', 'c.Last, c.At = "0", rows[size-1].SubmittedUs', 'TestWalletRecoveryList'),
        (store, 'hedge_resume.go', 'return cmp.Or(ops.WalletGrant(action), action)', 'return cmp.Or(action)', 'TestWalletRecoveryConsole'),
        (store, 'wallet_auth.go', 'Valid: who.sources[0].current != nil', 'Valid: true', 'TestWalletRecoveryDeadline'),
        (ops, 'access.go', ' || q.Resource == "wallet-recovery"', '', 'TestWalletRecoveryConsole'),
        (sql, 'ops_wallet.sql.go', "CASE WHEN r.status = 'PENDING_REVIEW' THEN '' ELSE r.review_reason END::text", 'r.review_reason::text', 'TestWalletRecoveryConsole'),
        (sql, 'ops_wallet.sql.go', "AND e.version = v.version AND e.to_status = 'APPROVED_INTERNAL')", 'AND e.version = v.version)', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'AND e.version = v.version AND e.to_status', 'AND e.to_status', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', ' AND p.purged_at IS NULL', '', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', ' && at.ReviewVersion == at.Version {', ' {', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', 'first.Approvals = at.ApplicationID, at.Version, at.Approvals', 'first.Approvals = at.ApplicationID, 1, at.Approvals', 'TestWalletRecoveryGuards'),
        (store, 'ops_recovery.go', 'at.ReviewApprovals == at.Approvals && ', '', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', "v.uid = r.uid AND e.to_status = 'APPROVED_INTERNAL')::bigint AS approvals", "v.uid = r.uid AND v.status = 'APPROVED_INTERNAL' AND e.to_status = v.status)::bigint AS approvals", 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', "AND shown_at IS NULL AND created_at > clock_timestamp() - interval '1 minute'", 'AND shown_at IS NULL', 'TestWalletViewLimits'),
        (store, 'ops_recovery.go', 'if _, err = f.lapse(ctx, s.Entity, &at); err != nil {', 'if err != nil {', 'TestWalletReviewerLeaves'),
        (store, 'ops_recovery.go', 'return !lapsed, err', 'return !lapsed || true, err', 'TestWalletReviewerLeaves'),
        (store, 'ops_wallet.go', 'if contradicted {', 'if false {', 'TestWalletReviewerLeaves'),
        (sql, 'identity.sql.go', 'NOT (v.enabled AND coalesce(', 'NOT (true AND coalesce(', 'TestWalletReviewerLeaves'),
        (sql, 'identity.sql.go', "coalesce(v.profile->'Grants' @> to_jsonb($4::text),false)", '$4::text IS NOT NULL', 'TestWalletReviewerLeaves'),
        (sql, 'identity.sql.go', 'SELECT (NOT EXISTS(SELECT FROM ops_commands c', 'SELECT (false AND NOT EXISTS(SELECT FROM ops_commands c', 'TestWalletReviewerLeaves'),
        (store, 'wallet_review.go', 'err != nil || !there {', 'err != nil || !there && false {', 'TestWalletReviewerLeaves'),
        (store, 'wallet_review.go', 'row.ProposedBy, identity.WalletCompliance', 'row.ProposedBy, identity.WalletPolicies', 'TestWalletReviewerLeaves'),
        (sql, 'identity.sql.go', 'SELECT FROM access_users WHERE entity_id=$1 AND principal=$2 FOR SHARE', 'SELECT FROM access_users WHERE entity_id=$1 AND principal=$2', 'TestWalletReviewerLeaves'),
        (sql, 'ops_wallet.sql.go', "SELECT e.to_status = 'APPROVED_KYC_VENDOR' AS good", 'SELECT true AS good', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'd.content_sha256 = p.content_sha256', 'd.attachment_id = p.attachment_id', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY c.decided_at DESC, c.good', 'ORDER BY c.decided_at, c.good', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY c.decided_at DESC, c.good', 'ORDER BY c.good, c.decided_at DESC', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', "s.step = 'KYC_SUBMIT' AND s.error_code = 'DIVERGENT') c", "s.step = 'KYC_SUBMIT' AND false) c", 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'UNION ALL SELECT false, s.status_at', 'UNION ALL SELECT false, s.created_at', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', ' AND p.papers IS NOT NULL', '', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'p.slot = ANY ($2::text[])', '$2::text[] IS NOT NULL', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', ' AND v.uid = r.uid AND p.papers', ' AND p.papers', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', ' AND v.uid = r.uid AND e.to_status', ' AND e.to_status', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY v.submitted_at DESC, v.version DESC', 'ORDER BY v.submitted_at, v.version', 'TestWalletRecoveryGuards'),
        (sql, 'ops_wallet.sql.go', "clock_timestamp() THEN 'EXPIRED'\n    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS progress", "clock_timestamp() AND false THEN 'EXPIRED'\n    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS progress", 'TestWalletRecoveryDeadline'),
        (sql, 'ops_wallet.sql.go', "clock_timestamp() THEN 'EXPIRED'\n    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS state", "clock_timestamp() AND false THEN 'EXPIRED'\n    WHEN r.decided_by = 'system:identity-change' THEN 'SUPERSEDED' ELSE r.status END::text AS state", 'TestWalletRecoveryDeadline'),
        (sql, 'ops_wallet.sql.go', '(r.reviewed_by IS NOT NULL)::boolean AS agreed', '(r.decided_by IS NOT NULL)::boolean AS agreed', 'TestWalletRecoveryList'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY submitted_us DESC, r.recovery_id DESC', 'ORDER BY submitted_us, r.recovery_id DESC', 'TestWalletRecoveryList'),
        (sql, 'ops_wallet.sql.go', 'ORDER BY submitted_us DESC, r.recovery_id DESC', 'ORDER BY submitted_us DESC, r.recovery_id', 'TestWalletRecoveryList'),
        (sql, 'ops_wallet.sql.go', ' OR r.recovery_id = $5::text)', ')', 'TestWalletRecoveryList'),
        (sql, 'ops_wallet.sql.go', '(extract(epoch FROM r.created_at) * 1000000)::bigint < $7::bigint', '(extract(epoch FROM r.created_at) * 1000000)::bigint <= $7::bigint', 'TestWalletRecoveryList'),
        (sql, 'wallet_rekey.sql.go', 'reason_cipher = coalesce($1, reason_cipher), reason_key_version = CASE', 'reason_key_version = CASE', 'TestWalletFinalRefusal'),
        (store, "wallet_policy.go", "Alone: alone}", "Alone: false}", "TestPolicyStale"),
        (store, "wallet_policy.go", "f.q.LockWalletPolicy(ctx, db", "func(context.Context, db.LockWalletPolicyParams) error { return nil }(ctx, db", "TestPolicyStale"),
        (store, "wallet_policy.go", "f.heldPolicy(ctx, s.Entity, series.Kind, series.Key, true)", "f.currentPolicy(ctx, s.Entity, series.Kind, series.Key)", "TestPolicyStale"),
        (store, "wallet_policy.go", "f.heldPolicy(ctx, s.Entity, c.Kind, c.Key, true)", "f.currentPolicy(ctx, s.Entity, c.Kind, c.Key)", "TestPolicyStop"),
        (store, "wallet_policy.go", "f.heldPolicy(ctx, s.Entity, c.Kind, c.Key, false)", "f.currentPolicy(ctx, s.Entity, c.Kind, c.Key)", "TestPolicyStopMeets"),
        (store, "wallet_policy.go", "plan.Status == ops.PolicyStale && c.Consent == ops.Agree", "plan.Status == ops.PolicyStale && false", "TestPolicyStopEnds"),
        (store, "wallet_policy.go", "if err = f.q.EndWalletProposals(ctx, db.EndWalletProposalsParams{Entity: s.Entity, Kind: c.Kind, Key: c.Key,", "if err = f.q.EndWalletProposals(ctx, db.EndWalletProposalsParams{Entity: s.Entity, Kind: c.Kind, Key: \"\",", "TestPolicyStopEnds"),
        (store, "wallet_policy.go", "now.version != plan.ExpectedVersion {", "now.version != plan.ExpectedVersion && false {", "TestPolicyStale"),
        (store, "wallet_policy.go", "if plan.RequestedBy == s.Actor {", "if plan.RequestedBy == s.Actor && false {", "TestPolicyPeople"),
        (store, "wallet_policy.go", "err != nil || !there {", "err != nil || !there && false {", "TestPolicyProposerGone"),
        (store, "wallet_policy.go", "identity.WalletPolicies, proposal)", "identity.WalletStops, proposal)", "TestPolicyProposerGone"),
        (store, "wallet_policy.go", "if !intime {", "if !intime && false {", "TestPolicyStale"),
        (store, "wallet_policy.go", "now.version > 0 && content.Equal(now.content)", "content.Equal(now.content) && false", "TestPolicyPeople"),
        (store, "ops.go", "read = cmp.Or(ops.WalletGrant(row.Action), read)", "_ = cmp.Or(read)", "TestPolicyReplay"),
        (store, "ops_system.go", "|[A-Z][A-Z_]{0,39}:[A-Z][A-Z0-9_]{0,31}(?:/[A-Z][A-Z0-9_]{0,31}){0,2})$", "|[A-Z][A-Z_]{0,39}:[A-Z][A-Z0-9_]{0,31})$", "TestPolicyAudit"),
        (ops, "access.go", "case PolicyProposal, PolicyDecision:\n\t\ta.Resource = id.WalletPolicies", "case PolicyProposal, PolicyDecision:\n\t\ta.Resource = id.WalletStops", "TestPolicyRoles"),
        (ops, "access.go", "a.Resource = id.WalletStops", "a.Resource = id.WalletPolicies", "TestPolicyRoles"),
        (sql, "ops_system.sql.go", ",'PROPOSED'", "", "TestPolicyAudit"),
        (sql, "ops_system.sql.go", ",'PUBLISHED'", "", "TestPolicyAudit"),
        (sql, "ops_system.sql.go", ",'REJECTED'", "", "TestPolicyAudit"),
        (sql, "ops_system.sql.go", ",'UNCHANGED'", "", "TestPolicyAudit"),
        (sql, "wallet_policy.sql.go", "WHEN now.version <> p.expected_version THEN 'STALE' ", "", "TestPolicyStale"),
        (sql, "wallet_policy.sql.go", "kind = $5 AND key = $6 AND status = 'PROPOSED'", "kind = $5 AND $6 <> '' AND status = 'PROPOSED'", "TestPolicyStopEnds"),
        (sql, "wallet_policy.sql.go", "kind = $5 AND key = $6 AND status = 'PROPOSED'", "kind = $5 AND key = $6", "TestPolicyStopEnds"),
        (sql, "wallet_policy.sql.go", "WHEN p.expires_at <= clock_timestamp() THEN 'EXPIRED' ", "", "TestPolicyStale"),
        (sql, "wallet_policy.sql.go", "WHEN p.status = 'REJECTED' AND p.decided_by = p.requested_by THEN 'WITHDRAWN' ", "", "TestPolicyStale"),
        (sql, "wallet_policy.sql.go", "(expires_at > decided_at)::boolean", "(expires_at IS NOT NULL)::boolean", "TestPolicyStale"),
        (sql, "wallet_policy.sql.go", "(SELECT coalesce(max(f.revision), 0) + 1 FROM withdraw_fee_policies f WHERE f.entity_id = p.entity_id)", "p.expected_version + 1", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "p.content->>'cost_listed_seconds'", "p.content->>'payout_listed_seconds'", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "p.content->>'booked_ahead_seconds'", "p.content->>'platform_unclaimed_seconds'", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "to_jsonb(r), 'version', '{scope}'", "to_jsonb(r), 'version', '{zone}'", "TestPolicyPeople"),
        (store, "wallet_policy.go", "kind == walletpolicy.Recon", "kind == walletpolicy.Recon && first", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "x.key = $3::text", "$3::text <> ''", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "ORDER BY x.kind, x.key, x.version DESC", "ORDER BY x.kind, x.key, x.version", "TestPolicyStale"),
        (sql, "wallet_policy.sql.go", "p.key = $3)", "$3 <> '')", "TestPolicyPeople"),
        (sql, "wallet_policy.sql.go", "x.state = $4)", "$4 <> '')", "TestPolicyStop"),
        (sql, "wallet_policy.sql.go", "(x.requested_us, x.proposal_id) <", "(x.requested_us, x.proposal_id) <=", "TestPolicyReplay"),
        (sql, "wallet_policy.sql.go", "ORDER BY x.requested_us DESC", "ORDER BY x.requested_us", "TestPolicyReplay"),
        (sql, "wallet_policy.sql.go", "CASE WHEN NOT p.stop THEN p.decided_by END\nFROM", "p.decided_by\nFROM", "TestPolicyStop"),
        (sql, "wallet_policy.sql.go", "approved_by = CASE WHEN NOT p.stop THEN p.decided_by END", "approved_by = p.decided_by", "TestPolicyStop"),
    ]:
        probe(*case)


def register(probe):
    wallet_ledger(probe)
    wallet_tables(probe)
    wallet_signin(probe)
    wallet_security(probe)
    wallet_kyc(probe)
    kyc_review(probe)
    wallet_deposits(probe)
    wallet_decisions(probe)
    wallet_reports(probe)
    wallet_payees(probe)
    wallet_withdrawals(probe)
    wallet_console(probe)
    position_lots(probe)
    probe("internal/adapters/postgres", "market_lease.go", "ON leader.pid=p.pid", "ON true", "TestOrderLeaseOwnership")
    probe("internal/adapters/postgres", "market_lease.go", "= -h.generation", "< 0", "TestOrderLeaseOwnership")
    lease = "internal/adapters/postgres", "market_lease.go"
    probe(*lease, "h.peg_until > ", "0 < ", "TestPegLease")
    probe(*lease, "h.peg_bid>=", "h.peg_bid>=0*", "TestPegLease")
    probe(*lease, "h.peg_ask<=", "h.peg_ask<=9*", "TestPegLease")
    probe(*lease, "IN ('binance','bitstamp','kraken','testnet')", "IS DISTINCT FROM 'x'", "TestPegLease")
    leased = "(quote || in.Task == desk.Place) && d.LeasedFeed"
    for task in ("LadderView", "Override"):
        probe("internal/adapters/postgres", "desk.go", leased, f"(quote && in.Task != desk.{task} || in.Task == desk.Place) && d.LeasedFeed", "TestPegLease")
    probe("internal/gen/db", "orders.sql.go", "'FILLED' FROM saved", "'QUOTED' FROM saved", "TestOrderReceiptAuditRollback")
    pg_window_uses(probe)
    stable_settlement(probe)
    client_ledger(probe)
    trading_ledger(probe)
    obligation_review(probe)
    monitor_facts(probe)
    books_rebook(probe)
    board_stock(probe)
    exchange_ledgers(probe)
    movement_fee_currency(probe)
    risk_boundaries(probe)
    fiat_legs(probe)
    credit_settlement(probe)
    expiry_matrix(probe)
    pending_payments(probe)
    preview_fiat(probe)
    approved_pair(probe)
    customer_to_ledger(probe)
    bank_privacy(probe)
    trade_audit(probe)
    quote_audit_journey(probe)
    dollar_warnings(probe)
    deposit_details(probe)
    dual_venue(probe)
    anchor_settlement(probe)
    pair_and_expiry(probe)
    deposit_opening(probe)
    lifecycle_funds(probe)
    lifecycle_credit(probe)
    lifecycle_late(probe)
    trace_delivery(probe)
    trace_fx(probe)
    risk_fx(probe)
    books_fx(probe)
    recon_fx_ack(probe)
    probe("internal/gen/db", "ops_recon_board.sql.go", "c.client_order_id,'FX'", "c.client_order_id,'SPOT'", "TestReconBoardOrderOrigin")
    probe("internal/gen/db", "ops_recon_board.sql.go", "WHERE f.id=ANY(", "WHERE false AND f.id=ANY(", "TestReconBoardOrderOrigin")
    probe("internal/gen/db", "operations.sql.go", "((n.finding_id-1)::integer)", "(n.finding_id::integer)", "TestReconBoardOrderOrigin/numeric-identifiers")
    simultaneous_rules(probe)
    funding_races(probe)
    open_probes(probe)
    currency_net_checks(probe)
    probe("internal/adapters/postgres", "ops_catalogue.go", "resource.Options = []string{}", "", "TestPolicySameNameReplacement")
    trader_risk_times(probe)
    checkup_anchors(probe)
    book_review_operations(probe)
    board_book_checks(probe)
    board_depth(probe)
    item_stamps(probe)
    stop_stamps(probe)
    calendar_stamps(probe)
    db = "internal/gen/db"
    probe(db, "hedge_reports.sql.go", "i.revision<>c.stock_revision", "false", "TestHedgeStockSnapshotOverlapsReport")
    probe(db, "hedges.sql.go", "refresh_required=false", "refresh_required=true", "TestHedgeStockSnapshotOverlapsReport")
    probe("internal/adapters/postgres", "risk_control.go", "ConfigRevision: p.ConfigRevision,", "ConfigRevision: 1,", "TestRiskStopAndApproval")
    probe("internal/adapters/postgres", "risk_control.go", "RouteBlocked: d.RouteBlocked,", "RouteBlocked: false,", "TestHedgeBlockedAtDeadline")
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
    probe('internal/adapters/simvenue', 'match.go', 'OrderID: e.OrderID, TradeID:',
          'OrderID: "wrong", TradeID:', 'TestSpotContract/simulator/V02')
    probe('internal/adapters/cex', 'trading.go', '"timeInForce": {"IOC"}',
          '"timeInForce": {"GTC"}', 'TestSpotContract/loopback/V01')
    probe('internal/adapters/cex', 'trading.go', 'id = raw.OrigClientOrderID',
          'id = raw.ClientOrderID', 'TestSpotContract/loopback/V03')
    probe('internal/adapters/cex', 'trading.go', 'raw.OrderID == nil',
          'raw.OrderID != nil', 'TestSpotContract/loopback/V02')
    probe('internal/adapters/cex', 'client.go', 'args.Set("recvWindow", strconv.FormatInt(signedWindow.Milliseconds(), 10))',
          'args.Set("recvWindow", "9000")', 'TestSpotContract/loopback/V01')
    probe('internal/app/spot', 'route.go', 'return r.Enabled &&',
          'return true &&', 'TestSpotContract/simulator/V09')
    probe('internal/app/spot', 'route.go', '!now.Before(r.SendAfter)',
          '!now.Before(r.ReadAfter)', 'TestSpotContract/simulator/V07')
    probe('internal/app/spot', 'route.go', 'age < r.MaxAge',
          'age <= r.MaxAge', 'TestSpotContract/loopback/V08')
    probe('internal/app/spot', 'route.go', 'cost.Cmp(r.MinNotional) >= 0',
          'cost.Cmp(r.MinNotional) >= -1', 'TestSpotContract/simulator/V05')
    probe('internal/app/spot', 'route.go', 'free[balance.Asset] = balance.Available',
          'free[balance.Asset],_ = balance.Available.Add(balance.Frozen)', 'TestSpotContract/simulator/V06')
    probe('internal/adapters/cex', 'client.go', 'now < c.blockedUntil.Load()',
          'now > c.blockedUntil.Load()', 'TestLoopbackThrottle')
    probe(db, "capacity.sql.go", "AND NOT EXISTS(SELECT FROM journals r", "AND EXISTS(SELECT FROM journals r", "TestSharedPolicy")
    probe(db, "capacity.sql.go", "trim_scale(l.paid)::text", "'0'", "TestSharedPolicy")
    probe(db, "capacity.sql.go", "daily_limits.consumed+excluded.consumed", "excluded.consumed",
          "TestIndependentCustomersCompete")
    probe(pg, "capacity.go", "zone = b.Limits.Zone", 'zone = "UTC"', "TestBudgetRecheckAfterWait")
    probe(pg, "capacity.go", "signed = signed.Neg()", "signed = d.Quantity", "TestBudgetRecheckAfterWait")

    for before,after in [
     ("AND c.definition #>> '{Hours,Always}' = 'false'","AND true"),
     ('AND fx_receive_heads.sender=excluded.sender', 'AND true'),
     ('AND m.generation=$6', 'AND m.generation>=$6'),
     ('AND h.next_in=$1::bigint', 'AND true'),
     ('AND h.target=$9', "AND $9::text<>''"),
     ("AND h.logged_on=($2::text NOT IN ('A','4'))",'AND true'),
     ('AND opened_us<=$3::bigint','AND true'),
     ('AND $3::bigint<=extract(epoch FROM clock_timestamp())*1000000','AND true'),
    ]:
     probe('internal/gen/db','fx.sql.go',before,after,'TestFXAuthorityAndAtomicity')

    probe("internal/adapters/postgres","risk_control.go","if !authorized ||","if false && !authorized ||","TestRiskStopAndApproval")
    probe("internal/adapters/postgres","risk_control.go","wake := optionalMicros(d.DueAt)","wake := optionalMicros(d.DueAt.Add(time.Microsecond))","TestRiskWakeRecovery")
    probe("internal/adapters/postgres","risk.go","FeeCurrency: x.FeeCurrency","FeeCurrency: \"USD\"","TestRiskCrossReplayAndRebuild")
    for before,after,test in [
     ('trim_scale(LEAST(i.available,a.balance)-','trim_scale(i.available-', 'TestHedgeLedgerAuthority'),
     ("AND t.category='TRADING' AND", "AND", "TestHedgeLedgerAuthority"),
     ("AND t.category='FEE' AND", "AND", "TestHedgeLedgerAuthority"),
     ("AND h.plan_id<>$1::bigint","AND h.plan_id=$1::bigint","TestHedgeSharedStockAndRollback"),
     ("sum(pending) FILTER(WHERE side='SELL')","sum(pending) FILTER(WHERE side='BUY')","TestHedgeDuplicateAndReversal"),
     ("hedge_inventory.changed_us<excluded.observed_us","hedge_inventory.changed_us<=excluded.observed_us","TestHedgeDuplicateAndReversal"),
    ]:
     probe('internal/gen/db','hedges.sql.go',before,after,test)

    for module, file, before, after, test in [
        ('internal/gen/db', 'dispatch.sql.go', 'hedge_send_slots.next_us<=$4::bigint', 'hedge_send_slots.next_us>=$4::bigint', 'TestHedgeDispatchQuota'),
        ('internal/gen/db', 'dispatch.sql.go', 'SET held=0', 'SET held=h.held', 'TestHedgeStaleBeforeWrite'),
        ('internal/gen/db', 'hedge_reports.sql.go', 'h.id DESC LIMIT 1', 'h.id ASC LIMIT 1', 'TestHedgeReportOrderAndFees'),
        ('internal/gen/db', 'hedge_reports.sql.go', 'i.available-m.debit', 'i.available+m.debit', 'TestHedgeReportOrderAndFees'),
        ('internal/gen/db', 'hedge_reports.sql.go', 'h.spent-b.spent AS debit', 'h.spent AS debit', 'TestHedgeReportOrderAndFees'),
        ('internal/gen/db', 'hedge_reports.sql.go', 'order_id<>$5', 'order_id=$5', 'TestHedgeTradeScope'),
        ('internal/adapters/postgres', 'hedge_reports.go', '{p.Expense, x.FeeAsset, "D",', '{p.Trading, x.FeeAsset, "D",', 'TestHedgeReportOrderAndFees'),
        ('internal/adapters/postgres', 'hedge_reports.go', 'p.Order.Side == venue.Sell {', 'p.Order.Side == venue.Buy {', 'TestHedgeReportOrderAndFees'),
        ('internal/adapters/postgres', 'hedge_reports.go', 'r.ExpectedVersion != prior.Version', 'r.ExpectedVersion == prior.Version', 'TestHedgeReportOrderAndFees'),
    ]:
        probe(module, file, before, after, test)

    # Authentication and session integrity under PostgreSQL contention
    for case in [
        (pg, "identity.go", "x.Step <= row.LastStep", "x.Step < row.LastStep", "TestIdentityOneFactorAndLock"),
        (pg, "identity.go", "|| x.Revision != row.Revision", "|| false", "TestIdentityOneFactorAndLock"),
        (db, "identity.sql.go", "'CLIENT',$5::text", "'USER',$5::text", "TestIdentityMeterAndExpiry"),
        (db, "identity.sql.go", "WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked\n    FOR SHARE OF a,s", "WHERE s.digest=$1 AND s.entity_id=$2 AND s.site=$3 AND a.enabled AND NOT a.locked\n    FOR SHARE OF s", "TestIdentityTransactionBoundary"),
        # A halt outlives a silent line, its page and its session, and is over after its minute.
        (db, "identity.sql.go", "(s.digest=$1 OR s.previous=$1) AND s.entity_id=$2", "s.digest=$1 AND s.entity_id=$2", "TestHaltOutlivesItsSession"),
        (db, "identity.sql.go", "coalesce(s.principal,'')", "''", "TestHaltGivenUp"),
        (pg, "permission.go", "row, err = f.haltSession(ctx, a, db.HaltSessionParams(input))", "var now db.ReadSessionRow\n\t\tnow, err = f.q.ReadSession(ctx, input)\n\t\trow = now", "TestHaltOutlivesItsSession"),
        (pg, "permission.go", "WaitedUs: a.waited().Microseconds()", "WaitedUs: 0", "TestHaltAfterThePage"),
        (pg, "halts.go", "ShouldPingParams) bool { return true }", "ShouldPingParams) bool { return false }", "TestHaltOnSilentLine"),
        (pg, "halts.go", 'c.RuntimeParams["transaction_timeout"] = halts.Expiry.String()', 'c.RuntimeParams["transaction_timeout"] = "60s"', "TestHaltGivenUp"),
        ("internal/app/halts", "halts.go", "\tTrusted   = 12", "\tTrusted   = 4", "TestHaltsTakeTurns"),
        ("internal/app/halts", "halts.go", "\t\t\troom = 0\n", "\t\t\troom += 0\n", "TestHaltsTakeTurns"),
        ("internal/app/halts", "halts.go", "context.WithTimeout(r.base, Attempt)\n\t\tout, err", "context.WithTimeout(r.base, 3*Attempt)\n\t\tout, err", "TestHaltOnSilentLine"),
        (pg, "permission.go", "once := func() error { return s.withDecisionSlot(ctx, x.Action, t, business) }", "once := func() error {\n\t\tdefer func() { a.request.Arrived = time.Time{} }()\n\t\treturn s.withDecisionSlot(ctx, x.Action, t, business)\n\t}", "TestHaltOnDeadlock"),
        (db, "identity.sql.go", "access_limits.used<$5", "access_limits.used<=$5", "TestIdentityConcurrentBudget"),
        (db, "identity.sql.go", "access_limits.used<$4", "access_limits.used<=$4", "TestIdentityConcurrentBudget"),
        (db, "identity.sql.go", "access_limits.used<$6", "access_limits.used<=$6", "TestIdentityConcurrentBudget"),
        (db, "identity.sql.go", "::bigint < $10::bigint", "::bigint < $10::bigint + 10000", "TestIdentityTransactionBoundary"),
        (db, "identity.sql.go", "last_step=$3,failures=0", "last_step=$3-1,failures=0", "TestIdentityOneFactorAndLock"),
    ]:
        probe(*case)

    for case in [
        ('internal/gen/db', 'write_gate.sql.go', 'i.refresh_required OR cut.stock_revision', 'false OR cut.stock_revision', 'TestHedgeGateRejectsUnverifiedBalance'),
        ('internal/gen/db', 'write_gate.sql.go', 'cut.stock_revision IS DISTINCT FROM i.revision', 'false', 'TestHedgeGateRejectsUnverifiedBalance'),
        ('internal/gen/db', 'write_gate.sql.go', 'p.planned_us>c.changed_us', 'p.planned_us>0', 'TestHedgeResumeRejectsOldQueue'),
        ('internal/gen/db', 'write_gate.sql.go', 'n.revision>c.revision', 'n.revision+1<c.revision', 'TestHedgeResumeRejectsOldQueue'),
        ('internal/gen/db', 'control.sql.go', 'cardinality(x.required)<>', 'cardinality(x.required)<', 'TestHedgeControlEpoch'),
        ('internal/gen/db', 'control.sql.go', '$5::text=(SELECT x.writer', '$5::text<>(SELECT x.writer', 'TestHedgeControlEpoch'),
        ('internal/gen/db', 'control.sql.go', 'AND $1::text=ANY(c.required)', 'AND $1::text IS NOT NULL', 'TestHedgeControlEpoch'),
        ('internal/gen/db', 'recovery.sql.go', 'x.worker=$7', 'x.worker<>$7', 'TestHedgeProbeLeaseAndRollback'),
        ('internal/gen/db', 'recovery.sql.go', 'q.manual OR $5::boolean', 'q.manual AND $5::boolean', 'TestHedgeRecoveryAfterKill'),
        ('internal/gen/db', 'recovery.sql.go', 'x.lease_us>(extract', 'x.lease_us<(extract', 'TestHedgeProbeLeaseAndRollback'),
        ('internal/adapters/postgres', 'orders_gate.go', 'if control.Halted {', 'if false && control.Halted {', 'TestOrderLinkGenerationAndEmergencyStop'),
        ('internal/adapters/postgres', 'orders_place.go', 'r.QuoteID != x.QuoteID || r.Quantity != qty.String()', 'false && (r.QuoteID != x.QuoteID || r.Quantity != qty.String())', 'TestOrderPricingReplayAndScopes'),
        ('internal/adapters/postgres', 'orders_place.go', 'at.Add(o.gate.Policy.SettleWithin)', 'at.Add(-o.gate.Policy.SettleWithin)', 'TestOrderDisconnectAndLostReply'),
        ('internal/adapters/postgres', 'funding.go', 'p.Account, p.Statement, p.Detail', 'p.Account, p.Statement, p.Operation', 'TestCashIdentityAndCorrections'),
        ('internal/adapters/postgres', 'funding.go', 'if p.Kind == funding.Deposit', 'if false && p.Kind == funding.Deposit', 'TestCashDepositLocksAndEligibility'),
        ('internal/adapters/postgres', 'settlement.go', 'if !a.approved {', 'if false && !a.approved {', 'TestSettlementDepositNotCashTwice'),
        ('internal/adapters/postgres', 'settlement.go', 'rem.Cmp(a.change.Delta) < 0', 'rem.Cmp(a.change.Delta) < -1', 'TestSettlementConcurrency'),
        ('internal/adapters/postgres', 'settlement.go', 'if !x.Authorized ||', 'if false && !x.Authorized ||', 'TestSettlementHKDTwoReceiptsAndReturn'),
        ('internal/adapters/postgres', 'settlement.go', 'Delta: q.Neg()', 'Delta: q', 'TestSettlementHKDTwoReceiptsAndReturn'),
        ('internal/adapters/postgres', 'settlement.go', 'if !batch && a.Expected != s.Revision', 'if false && !batch && a.Expected != s.Revision', 'TestSettlementConcurrency'),
    ]:
        probe(*case)

    for case in [
        ('internal/adapters/postgres', 'recon.go', 'bytes.Equal(actual, rebuilt)', '(true || bytes.Equal(actual, rebuilt))', 'TestReconAllDiscrepancies'),
        ('internal/adapters/postgres', 'recon.go', 'f.Version++', 'f.Version += 2', 'TestReconMatchingAndNotes'),
        ('internal/adapters/postgres', 'recon.go', 'f.Notes = append(f.Notes, n)', 'f.Notes = append(f.Notes, n, n)', 'TestReconMatchingAndNotes'),
        ('internal/adapters/postgres', 'statements.go', 'ObservedUs: p.ObservedUS', 'ObservedUs: p.CutUS', 'TestStatementPagesAndAmendments'),
        ('internal/adapters/postgres', 'statements.go', 'CutID: b.CutID, Source: ref.Source', 'CutID: b.CutID + 1, Source: ref.Source', 'TestStatementLateTradeIndependentSource'),
        ('internal/adapters/postgres', 'statements.go', 'if !item.MatchesCut(s.CutUS)', 'if false', 'TestStatementSnapshotCut'),
        ('internal/adapters/postgres', 'statements.go', 'if !item.MatchesCut(s.CutUS)', 'if i == 0 && !item.MatchesCut(s.CutUS)', 'TestStatementSnapshotCut'),
        ('internal/adapters/postgres', 'statements.go', 'Cursor: v.PageCursor', 'Cursor: v.Previous', 'TestStatementPagesAndAmendments'),
    ]:
        probe(*case)

    for case in [
        ('internal/adapters/postgres', 'risk.go', 'Quantity: x.NetBase().String()', 'Quantity: x.Quantity.String()', 'TestBinanceCommission/BTC'),
        ('internal/adapters/postgres', 'hedge_reports.go', 'DeltaText: movement.NetBase().String()', 'DeltaText: signed.String()', 'TestBinanceCommission/BTC'),
        ('internal/gen/db', 'hedges.sql.go', 'FROM hedge_review_accounts a WHERE', 'FROM hedge_review_accounts a WHERE false AND', 'TestBinanceFeeStopsAccount/claimed_false'),
        ('internal/gen/db', 'write_gate.sql.go', 'FROM hedge_review_accounts a WHERE', 'FROM hedge_review_accounts a WHERE false AND', 'TestBinanceFeeStopsAccount/claimed_false'),
        ('internal/adapters/postgres', 'hedge_reports.go', '!r.Valid() || r.Channel == hedge.Manual', '!r.Valid()', 'TestHedgeReportOrderAndFees'),
        ('internal/gen/db', 'external_proofs.sql.go', 'AND x.observed_version=$3 ORDER BY', 'AND x.observed_version<=$3 ORDER BY', 'TestExternalProofRace'),
        ('internal/gen/db', 'external_proofs.sql.go', 'AND verifier=$4 AND evidence=$5', 'AND verifier<>$4 AND evidence=$5', 'TestExternalProofRace'),
    ]:
        probe(*case)

    for case in [
        ('internal/adapters/cex', 'bitstamp.go', '"ioc_order": {"true"}', '"ioc_order": {"false"}', 'TestBitstampContract/V01'),
        ('internal/adapters/cex', 'bitstamp.go', '+ content + nonce + ts', '+ content + ts + nonce', 'TestBitstampContract/V01'),
        ('internal/adapters/cex', 'bitstamp.go', 'case "Canceled":', 'case "Expired":', 'TestBitstampContract/V03'),
        ('internal/adapters/cex', 'bitstamp.go', 'row[strings.ToLower(b.base)]', 'row["btc"]', 'TestBitstampPairScope'),
        ('internal/gen/db', 'direct_decline.sql.go', 'AND d.action_id=$6', 'AND d.action_id<=$6', 'TestDirectDecline/before_recovery'),
        ('internal/gen/db', 'direct_decline.sql.go', 'WHERE entity_id=$1 AND venue=$2', 'WHERE entity_id<>$1 AND venue=$2', 'TestBitstampOriginalOrder'),
        ('internal/adapters/cex', 'kraken.go', '"timeinforce": {"IOC"}', '"timeinforce": {"GTC"}', 'TestKrakenContract/V01'),
        ('internal/adapters/cex', 'kraken.go', 'sha256.Sum256([]byte(nonce + body))', 'sha256.Sum256([]byte(body + nonce))', 'TestKrakenContract/V01'),
        ('internal/adapters/cex', 'kraken.go', '"fciq"', '"fcib"', 'TestKrakenContract/V01'),
        ('internal/adapters/cex', 'kraken.go', '"ETHUSDT", "XETH"', '"XBTUSDT","XXBT"', 'TestKrakenPairScope'),
    ]:
        probe(*case)
    probe("internal/adapters/postgres","hedge_reports.go","r.ExpectedVersion != prior.Version","r.ExpectedVersion == prior.Version","TestExternalProofRace")
    probe("internal/adapters/postgres", "orders_place.go", "o.gate.product.Resolve(at, o.gate.stable)", "o.gate.product.Resolve(o.gate.At, o.gate.stable)", "TestOrderDecisionAtClose")

    for case in [
        ('internal/adapters/postgres', 'ops.go', '!s.Within(row.Party, row.AccountKey)', '!s.Within(row.Party, "")', 'TestOpsFunding'),
        ('internal/app/operations', 'command.go', 'return s.TradingLead', 'return true', 'TestOpsCatalogue'),
        ('internal/adapters/postgres', 'ops_policy.go', ' || len(tiers) > 4', '', 'TestOpsPolicyTemplates'),
        ('internal/adapters/postgres', 'ops_trace.go', 'ExternalRead: s.Has("EXTERNAL_READ")', 'ExternalRead: true', 'TestOpsTrace'),
        ('internal/adapters/postgres', 'ops_settlement.go', 'o.CashVersion != x.CashVersion', 'false', 'TestOpsAllocation'),
        ('internal/adapters/postgres', 'ops_settlement.go', 't.Source.Purpose == "DEPOSIT" && !s.Has("DEPOSIT_ALLOCATE")', 'false', 'TestOpsCollateral'),
        ('internal/adapters/postgres', 'ops_cash.go', 'if t.Verifier == s.Actor {', 'if false {', 'TestOpsFunding'),
        ('internal/adapters/postgres', 'ops_recon.go', 'n.OperationID), Actor: n.Actor', 'n.OperationID + "x"), Actor: n.Actor', 'TestOpsTrace'),
    ]:
        probe(*case)

    for case in [
        ('internal/adapters/postgres', 'orders_gate.go', 'r.Disabled || gen <= 0', 'gen <= 0', 'TestOpsPolicyChannel'),
        ('internal/adapters/postgres', 'ops_catalogue.go', 'account: o.Account,', 'account: "",', 'TestOpsPolicyChannel'),
        ('internal/adapters/postgres', 'ops_policy.go', 'p.Tiers = choices[value]', 'p.Tiers = nil', 'TestOpsPolicyTemplates'),
        ('internal/adapters/postgres', 'ops_policy.go', 'p.Near = value', 'p.Near = "1"', 'TestOpsPolicyRatings'),
        ('internal/adapters/postgres', 'ops_policy.go', 'p.Multiplier = value, choices[value]', 'p.Multiplier = value, "5"', 'TestOpsPolicyRatings'),
    ]:
        probe(*case)

    for case in [
        ('internal/adapters/postgres', 'broker_reports.go', 'prev.SeqMatch || prev.Same', 'false', 'TestBrokerDisconnectReplay'),
        ('internal/adapters/postgres', 'broker_reports.go', 'h.NextIn + 1', 'h.NextIn + 2', 'TestBrokerDisconnectReplay'),
        ('internal/adapters/postgres', 'broker_reports.go', 'if conflict {', 'if conflict && false {', 'TestBrokerEvidenceAndRollback/missing_fill'),
        ('internal/adapters/postgres', 'broker_reports.go', 'x.Type == "F" {', 'x.Type == "X" {', 'TestBrokerContract/V02'),
        ('internal/gen/db', 'broker.sql.go', 'AND x.matched AND x.cut_us>h.changed_us AND x.until_us', 'AND true AND x.cut_us>h.changed_us AND x.until_us', 'TestBrokerContract/V06'),
        ('internal/gen/db', 'broker.sql.go', 'h.generation=d.generation AND h.revision=d.revision', 'h.generation>=d.generation AND h.revision=d.revision', 'TestBrokerEvidenceAndRollback/writer_fenced'),
    ]:
        probe(*case)
    probe("internal/gen/db", "recon.sql.go", "recon_spot_net($1,recon_material($1,$6))", "recon_material($1,$6)", "TestBinanceNetReconciliation")

    for case in [
        ('internal/adapters/postgres', 'ops_system.go', 'p.Grants = nil','p.Grants = []string{"RISK_READ"}', 'TestOpsStaffAudit'),
        ('internal/adapters/postgres', 'ops_system.go', 'q.Resource == "staff" && (!s.Has("STAFF_READ") || !s.EntityWide())', 'false', 'TestOpsHealth'),
        ("internal/gen/db", "ops_system.sql.go", "THEN r.receipt->>'status'", "THEN 'SUCCESS'", "TestOpsAuditOutcome"),
        ('internal/gen/db', 'ops_system.sql.go', 'OR e.actor=$6', 'OR true', 'TestOpsStaffAudit'),
        ('internal/gen/db', 'ops_system.sql.go', 'AND a.outcome<>\'ADMITTED\'', 'AND a.outcome=\'ADMITTED\'', 'TestOpsStaffAudit'),
        ('internal/gen/db', 'external_proofs.sql.go', 'ORDER BY x.id DESC LIMIT 1) v ON TRUE', 'ORDER BY x.id LIMIT 1) v ON TRUE', 'TestOpsExternalPreview'),
        ('internal/gen/db', 'external_proofs.sql.go', 'x.observed_version=$1', 'x.observed_version<=$1', 'TestOpsExternalPreview'),
        ('internal/adapters/postgres', 'ops_access.go', 'return reviewDelivery(actor, query, data)', 'return reviewDelivery(ops.Operator{}, query, data)', 'TestOpsReviewLarge'),
        ('internal/adapters/postgres', 'ops_system.go', 's.Has("HEALTH_DETAIL")','true', 'TestOpsHealth'),
    ]:
        probe(*case)

    for case in [
        ("d.session_ref=$12", "length($12::text)>0", "TestRegistryPayments"),
        ("d.amount_text=$15", "length($15::text)>0", "TestRegistryPayments"),
        ("d.actor=$10", "length($10::text)>0", "TestRegistryPayments"),
        ("d.auth_revision=$11", "$11::bigint>0", "TestRegistryPayments"),
        ("r.party=$5", "length($5::text)>0", "TestRegistryPayments"),
        ("r.target_ref=$8", "length($8::text)>0", "TestRegistryPayments"),
        ("d.expires_at>clock_timestamp()", "true", "TestRegistryPayments"),
        ("r.id=$2 AND r.active", "r.id=$2", "TestRegistryOwnTransfer"),
        ("e.id=$19 AND e.revision=$20", "e.id=$19 AND $20::bigint>0", "TestRegistryOwnTransfer"),
    ]:
        probe("internal/gen/db", "recipients.sql.go", *case)
    probe("internal/gen/db", "client_opening.sql.go", "AND (NOT c.registry_active OR NOT (", "AND false AND (NOT c.registry_active OR NOT (", "TestClientOpeningLegacy")
    probe("internal/adapters/postgres", "client_opening.go", "if prior == \"\" {", "if true {", "TestClientOpeningReplayAndAuthority")
    probe("internal/adapters/postgres", "client_opening.go", "Settlement: accounts[0].LedgerKey", "Settlement: accounts[1].LedgerKey", "TestClientOpeningTradeAndAllocation")
    probe("internal/adapters/postgres", "registry.go", 'r.AccountKey, r.ResourceID = key, key+', 'r.AccountKey, r.ResourceID = a.LedgerKey, key+', "TestRegistryLegacyManualClose")
    probe("internal/gen/db", "registry.sql.go", "p.account_key=a.account_key AND p.currency=a.currency", "p.account_key=a.account_key", "TestRegistryCurrencyScope")
    probe("internal/adapters/postgres", "ops.go", "x.Reason(), x.Fingerprint()", 'x.Reason(), "constant"', "TestRegistryConsole")
    probe("internal/app/registry", "prepare.go", "p.payload, p.bank.Index, p.session", 'p.payload, p.bank.Index, "ignored"', "TestRegistryConsole")
    probe("internal/adapters/postgres", "ops_registry.go", "Disclosure: disclosure}", 'Disclosure: func()*registry.Disclosure{if disclosure==nil{return &registry.Disclosure{}};return disclosure}()}', "TestRegistryConsole")

    for old, new, test in [
        ("p.entity_id=s.entity_id AND p.net<>0", "false", "TestBoardRuleWakesOpenPosition"),
        ("p.entity_id=s.entity_id AND p.net<>0", "p.net<>0", "TestBoardRuleWakesOpenPosition"),
        ("p.wake_us=0 OR p.wake_us>s.changed_us", "true", "TestBoardRuleWakesOpenPosition"),
        ("m.captured_us>=(extract(epoch FROM e.created_at)*1000000)::bigint", "true", "TestBoardVenueMarket"),
        ("m.captured_us<(extract(epoch FROM e.disabled_at)*1000000)::bigint", "true", "TestBoardVenueMarket"),
        ("m.captured_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint", "true", "TestBoardVenueMarket"),
        ("x->>'Pair'=m.pair", "true", "TestBoardVenueMarket"),
        ("x->>'Venue'=m.venue", "true", "TestBoardVenueMarket"),
        ("r.entity_id=e.entity_id AND x->>", "x->>", "TestBoardVenueSpot"),
        ("(o.entity_id,o.venue,o.venue_account)", "(e.entity_id,o.venue,o.venue_account)", "TestBoardVenueSpot"),
        ("r.channel IN ('PUSH','QUERY')", "true", "TestBoardVenueSpot"),
        ("a.observed<=statement_timestamp()", "true", "TestBoardVenueSpot"),
        ("r.applied_state IN ('ACCEPTED','PARTIAL','FILLED','CANCELED')", "true", "TestBoardVenueDeclined"),
        ("gap.kind='2'", "false", "TestBoardVenueBroker"),
        ("r.state IN ('ACCEPTED','PARTIAL','FILLED','CANCELED')", "true", "TestBoardVenueBrokerDeclined"),
        ("(h.entity_id,h.venue,h.venue_account)", "(h.entity_id,h.venue,e.account_alias)", "TestBoardVenueBrokerWindow"),
        ("a.observed<e.disabled_at", "true", "TestBoardVenueBrokerWindow"),
        ("ops_resume_hash(x.facts,$6::bigint)=$8::text", "true", "TestBoardResumeEvidence"),
        ("x.verified_after<=$6::bigint", "true", "TestBoardResumeEvidence"),
        ("$7::bigint<=(extract(epoch FROM clock_timestamp())*1000000)::bigint", "true", "TestBoardResumeEvidence"),
        ("p.proof=$3", "$3::text<>''", "TestBoardStopAndIndependentResume"),
        ("p.verifier<>$4::text", "$4::text<>''", "TestBoardStopAndIndependentResume"),
        ("ops_resume_hash(x.facts,p.captured_us)=p.fingerprint", "true", "TestBoardResumeLateAcknowledgement"),
        ("pg_advisory_xact_lock(hashtextextended", "pg_advisory_xact_lock_shared(hashtextextended", "TestBoardResumePositionRace"),
    ]:
        probe("internal/gen/db", "policy_board.sql.go", old, new, test)
    probe("internal/adapters/postgres","policy_fields.go","pair.Value = p.PairBPS","pair.Value = o.Raw","TestBoardPairSpreadSource")
    probe('internal/adapters/postgres', 'policy_apply.go', 'v.Detail.Fingerprint != x.DetailFingerprint', 'false', 'TestPolicyRatingReplacement')
    probe('internal/adapters/postgres', 'policy_detail.go', 'revision := f.original.Version', 'revision := int64(1)', 'TestPolicySameNameReplacement')
    probe("internal/adapters/postgres","policy_frame.go",'!b.ladder(policy, o.Symbol, "")','false',"TestBoardCheckMissingCeiling")
    probe("internal/gen/db", "ops_system.sql.go", "'positions','venues','registry'", "'positions','registry'", "TestBoardConsole")
    probe("internal/gen/db", "ops_system.sql.go", "e.kind<>'BANK_REVEAL' AND e.section IN", "e.section IN", "TestRegistryConsole")
    probe("internal/adapters/postgres","ops_board.go","Currency: v.Currency","Currency: v.Party","TestBoardConsole")
    # A cash fact can commit after the original bank cut. Visibility and
    # reversals must be evaluated against that cut, including on replay.
    probe(db, "ops_books.sql.go", "SELECT DISTINCT l.kind,l.ref,l.party", "SELECT l.kind,l.ref,l.party", "TestBooksLinkPages")
    probe(db, "ops_books.sql.go", "v.pos>$16::bigint", "v.pos>=$16::bigint", "TestBooksLinkPages")
    probe(db, "ops_books.sql.go", 'ORDER BY u.kind COLLATE "C",', 'ORDER BY u.kind COLLATE "C" DESC,', "TestBooksLinkPages")
    probe(db, "ops_books.sql.go", "h.position_key=a.account_key", "h.collateral_key=a.account_key", "TestBooksLegacyBrokerPosition")
    for old, new, test in [
        ("NOT pg_visible_in_snapshot(p.recon_xid,t.snapshot::pg_snapshot)", "extract(epoch FROM p.recorded_at)*1000000>t.captured_us", "TestReconBoardConcurrentRegistration"),
        ("NOT pg_visible_in_snapshot(p.recon_xid,t.snapshot::pg_snapshot)", "true", "TestReconBoardReversedExplanation"),
        ("FROM ops_live_recon_explanations x WHERE", "FROM ops_recon_explanations x WHERE", "TestReconBoardReversedExplanation"),
        ("x.verifier<>c.actor", "true", "TestReconBoardBankContentionAndEvidence"),
        ("old.observed_us<=t.captured_us", "true", "TestReconBoardCashCutoff"),
        ("pg_visible_in_snapshot(prior.recon_xid,t.snapshot::pg_snapshot)", "true", "TestReconBoardCorrectionCutoff"),
        ("v.occurred_us<=t.captured_us","true","TestReconBoardMovementCutoff"),
    ]:
        probe(db, "ops_recon_board.sql.go", old, new, test)
    probe(pg, "ops_finance.go", "Download: payload", "Download: func()*ops.Download{if payload==nil{return &ops.Download{}};return payload}()", "TestFinanceConsoleConcurrentExport")
    probe(pg, "ops_finance.go", "RowCount: int64(file.Rows)", "RowCount: 1", "TestFinanceConsoleExport")

    # Registered payments, legacy receipts and correction authority.
    probe("internal/gen/db", "ops_recon_board.sql.go", "AND v.account_key=$3::text", "AND true", "TestReconBoardMovementEvidence")
    probe("internal/gen/db", "ops_recon_board.sql.go", "SELECT sum(CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END)", "SELECT max(CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END)", "TestReconBoardMovementEvidence")
    probe("internal/gen/db", "ops_recon_board.sql.go", "AND v.proof=c.proof", "AND true", "TestReconBoardMovementEvidence")
    probe("internal/gen/db", "ops_cash.sql.go", "to_regclass('ops_payment_aliases') IS NULL OR c.original > 0", "true", "TestMovementConsole")
    probe("internal/gen/db", "operations.sql.go", "to_regclass('ops_payment_aliases') IS NOT NULL)::boolean AS payment_book\n`", "false)::boolean AS payment_book\n`", "TestMovementConsoleUpgrade")
    probe("internal/adapters/postgres", "books.go", " && s.Has(\"REGISTRY_READ\")", "", "TestMovementConsoleUpgrade")

    # T63 source and allocation pagination must neither skip nor repeat.
    probe("internal/gen/db", "ops_settlement.sql.go", "a.revision=$6", "$6::bigint>0", "TestOpsAllocationArchiveMissingSource")
    probe("internal/gen/db", "ops_settlement.sql.go", "p.account_key=$7", "$7::text<>''", "TestOpsAllocationArchiveMissingSource")
    probe("internal/gen/db", "ops_settlement.sql.go", "x.id)<($13::bigint,$10::bigint)", "x.id)<=($13::bigint,$10::bigint)", "TestOpsAllocationHistory")
    probe("internal/gen/db", "ops_cash.sql.go", "ORDER BY c.observed_us DESC,c.event_id DESC", "ORDER BY c.observed_us ASC,c.event_id ASC", "TestOpsCashGroups")

    probe("internal/gen/db", "ops_users.sql.go", "ORDER BY r.recorded_at DESC,u.principal DESC LIMIT", "ORDER BY r.recorded_at ASC,u.principal ASC LIMIT", "TestOpsCustomerSnapshot")
    probe("internal/adapters/postgres", "ops_access.go", "page.Items[size-1].Principal, rows.LastUs", "page.Items[size-1].Principal, c.At", "TestOpsCustomerSnapshot")
    probe("internal/gen/db", "operations.sql.go", "r.recorded_at AT TIME ZONE 'UTC'", "statement_timestamp() AT TIME ZONE 'UTC'", "TestOpsReviewReceiptTime")
    probe("internal/gen/db", "operations.sql.go", "ORDER BY changed_us DESC,r.resource_id", "ORDER BY changed_us ASC,r.resource_id", "TestOpsCatalogue")
    probe("internal/adapters/postgres", "ops_batch.go", "s.Actor, opNumber(s.Revision)", "s.Actor, opNumber(1)", "TestOpsBatchHistory")
    probe("internal/adapters/postgres", "ops_batch.go", "dst.Notes = append(dst.Notes, notes[len(notes)-1-i])", "dst.Notes = append(dst.Notes, notes[i])", "TestOpsBatchHistory")
    probe("internal/adapters/postgres", "ops_recon.go", "if e != nil || !s.Has(\"RECON_READ\")", "if e != nil", "TestOpsRiskManyFindings")
    probe("internal/adapters/postgres", "ops_settlement.go", "Account: v.Account, Direction:", "Account: \"\", Direction:", "TestOpsAllocationHistory")
    probe("internal/adapters/postgres", "ops_settlement.go", "amount.CashScale(t.Source.Asset)", "o.Sources[0].Scale", "TestOpsCashPrecision")
    probe("internal/adapters/postgres", "settlement.go", "funding.ValidFact(o.Receivable", "funding.ValidCash(o.Receivable", "TestTradeUsesConfiguredPrecision")
    probe("internal/adapters/postgres", "funding.go", "funding.ValidFact(src.Currency", "funding.ValidCash(src.Currency", "TestDepositFreezePrecision")
    probe("internal/adapters/postgres", "reconboard.go", " || a.Frozen", "", "TestReconBoardSeparateFrozen")
    probe("internal/gen/db", "ops_recon_board.sql.go", " ORDER BY x.id)", " ORDER BY x.id DESC)", "TestReconBoardSeparateFrozen")
    probe("internal/gen/db", "ops_recon_board.sql.go", " OR NOT $1::boolean", " OR $1::boolean", "TestReconBoardSeparateFrozen")
    probe("internal/adapters/postgres", "rule_history.go", 'Actor: q.Actor, OperationID: q.ID', 'Actor: s.Actor, OperationID: q.ID', "TestRuleHistory")
    probe("internal/adapters/postgres", "rule_history.go", 'slices.Index(v.Options, value)', 'slices.Index(v.Options, v.Options[0])', "TestRuleHistory")
    probe("internal/adapters/postgres", "rule_history.go", 'len(response) > boardByteLimit', 'len(response) > 64<<10', "TestRuleHistoryAtomicLimit")
    probe("internal/adapters/postgres", "ops.go", 'cmp.Or(result.changedUS, v.StartedUs)', 'cmp.Or(v.StartedUs, result.changedUS)', "TestRuleHistory")
    probe("internal/gen/db", "ops_system.sql.go", "WHEN c.action='RULE_MANAGE'", "WHEN false", "TestRuleHistory")
    probe("internal/adapters/postgres", "ops_system.go", 'c.Mark != records[0].Mark', 'false', "TestRuleHistoryLateCommit")
    probe("internal/adapters/postgres", "ops_system.go", 'last := records[n-1]', 'last := records[n]', "TestRuleHistoryAuditPages")
    # One confirmation speaks for one end of one order, until a newer report.
    # The rules about the receipt itself are mutated in probe_budget.
    probe('internal/gen/db', 'hedge_reports.sql.go', 'm.order_id=e.order_id AND m.channel=\'MANUAL\'', 'm.order_id=e.order_id AND false', 'TestHedgeResumeSecondReviewer')
    probe('internal/gen/db', 'hedge_reports.sql.go', 'm.order_id=e.order_id AND m.channel=\'MANUAL\'', 'm.order_id=e.order_id AND m.id=r.id AND m.channel=\'MANUAL\'', 'TestHedgeResumeProbeInFlight')
    probe('internal/app/hedge', 'report.go', 'prev.Terminal.Terminal() && !e.State.Terminal()', 'false && !e.State.Terminal()', 'TestHedgeResumeProbeInFlight')
    probe('internal/app/hedge', 'report.go', 'late := r.Channel == Manual && ', 'late := false && ', 'TestHedgeResumeLateFills')
    probe('internal/app/hedge', 'report.go', 'prev.Announced = seen.Max(e.Filled)', '', 'TestHedgeResumeLateFills')
    probe('internal/app/hedge', 'report.go', 'if same {', 'if same && prev.Remote != "" {', 'TestHedgeRefusedThenFilled')
    probe('internal/gen/db', 'hedge_reports.sql.go', 'OR o.state=\'FILLED\' AND EXISTS', 'OR false AND EXISTS', 'TestHedgeEndingRestore/completed_late')
    probe('internal/gen/db', 'hedge_reports.sql.go', 'r.applied_state IN (\'CANCELED\',\'REJECTED\')', 'r.applied_state<>\'\'', 'TestHedgeEndingRestore/filled')
    probe('internal/gen/db', 'hedge_reports.sql.go', 'WHERE o.entity_id=$1 AND o.plan_id IS NOT NULL', 'WHERE $1<>\'\' AND o.plan_id IS NOT NULL', 'TestHedgeEndingRestore/canceled')
    probe('internal/adapters/postgres', 'hedge_reports.go', 'if !prior.Terminal() && (', 'if (', 'TestHedgeResumeLateFills')
    probe('internal/gen/db', 'execution.sql.go', ' OR to_jsonb(o)->>\'plan_id\' IS NOT NULL AND o.state IN (\'CANCELED\',\'REJECTED\'))\nON CONFLICT', ')\nON CONFLICT', 'TestHedgeResumeLateFills')
    probe('internal/gen/db', 'execution.sql.go', 'IN (\'CANCELED\',\'REJECTED\') AND o.filled<$2', 'IN (\'CANCELED\') AND o.filled<$2', 'TestHedgeResumeLateFills/refusal')
    probe('internal/adapters/postgres', 'hedge_resume.go', 'Instrument: x.Instrument}', 'Instrument: x.Side}', 'TestHedgeResume')
    probe('internal/adapters/postgres', 'market_lease.go', 'q.entity_id=$4 AND NOT q.closed', 'q.entity_id=$4 AND false', 'TestHedgeResumeOrigins')
    probe('internal/app/hedge', 'plan.go', 'fixed.Mode != d.Mode || ', '', 'TestHedgeStopLiftedBeforeClaim')
    probe('internal/adapters/postgres', 'market_lease.go', 'FROM hedge_stalled s WHERE', 'FROM hedge_withdrawals s WHERE', 'TestHedgeResumeNeverSent')
    probe('internal/adapters/postgres', 'market_lease.go', 'FROM hedge_stalled s WHERE s.entity_id=$4', 'FROM hedge_stalled s WHERE s.entity_id=$4 AND false', 'TestHedgeStall')
    probe('internal/gen/db', 'dispatch.sql.go', 'o.plan_id=p.id)\n ON CONFLICT DO NOTHING RETURNING entity_id,plan_id', 'o.plan_id=-p.id)\n ON CONFLICT DO NOTHING RETURNING entity_id,plan_id', 'TestHedgeResumeNeverSent')
    probe('internal/adapters/postgres', 'market_lease.go', ' AND e.command_id IS NULL AND ', ' AND false AND ', 'TestHedgeResumeOrigins')
    probe('internal/adapters/postgres', 'market_lease.go', ' AND e.command_id IS NULL AND ', ' AND ', 'TestHedgeResumeOrigins')
    probe('internal/adapters/postgres', 'market_lease.go', 'EXISTS(SELECT FROM hedge_endings e " + sentPlan("e")', 'EXISTS(SELECT FROM venue_orders o JOIN hedge_endings e ON (e.entity_id,e.order_id)=(o.entity_id,o.id) " + sentPlan("e")', 'TestHedgeResumeLongHistory')
    # What the other desk sent from another account is no obstacle and no work.
    lease = 'internal/adapters/postgres', 'market_lease.go'
    probe(*lease, 'ON (d.entity_id,d.order_id)=(" + of + ".entity_id," + of + ".order_id)', 'ON (d.entity_id,d.order_id+0)=(" + of + ".entity_id," + of + ".order_id)', 'TestHedgeResumeLongHistory')
    probe(*lease, '"(p.instrument<>\'" + market.StableDollar + "\' OR "', '"(\'" + market.StableDollar + "\'=\'\' OR "', 'TestHedgeAccounts')
    probe(*lease, 'account + "=\'\' OR (p', 'account + "=\'-\' OR (p', 'TestHedgeAccounts')
    probe(*lease, '(p.venue,p.venue_account)=(" + venue + "," + account + "))"', 'p.venue=" + venue + ")"', 'TestHedgeAccounts')
    probe(*lease, '(p.venue,p.venue_account)=(" + venue + "," + account + "))"', 'false AND p.venue=" + venue + ")"', 'TestHedgeAccounts')
    probe(*lease, "AND s.instrument<>'` + market.StableDollar + `'", "AND s.instrument<>'` + market.SyntheticOrigin + `'", 'TestHedgeAccounts')
    queue = 'internal/gen/db', 'recovery.sql.go'
    probe(*queue, "((o.pair='USDT/USD')=$2::boolean OR o.venue||' '||o.venue_account=ANY($3::text[]))", "$2::boolean IS NOT NULL AND o.venue||' '||o.venue_account=ANY($3::text[])", 'TestHedgeAccounts')
    probe(*queue, "((o.pair='USDT/USD')=$2::boolean OR o.venue||' '||o.venue_account=ANY($3::text[]))", "(o.pair='USDT/USD')=$2::boolean AND $3::text[] IS NOT NULL", 'TestHedgeAccounts')
    probe(*queue, "((o.pair='USDT/USD')=$2::boolean OR o.venue||' '||o.venue_account=ANY($3::text[]))", "$2::boolean IS NOT NULL AND $3::text[] IS NOT NULL", 'TestHedgeAccounts')
    probe('internal/adapters/postgres', 'recovery.go', 'Conversion: scope.Desk == risk.ConversionDesk', 'Conversion: false', 'TestHedgeAccounts')
    probe('internal/gen/db', 'ops_risk.sql.go', "(o.pair<>'USDT/USD' OR EXISTS(", "(true OR EXISTS(", 'TestHedgeAccounts')
    probe('internal/gen/db', 'ops_risk.sql.go', "WHERE (r->>'Venue',r->>'Account')=(o.venue,o.venue_account)", "WHERE r->>'Venue'=o.venue", 'TestHedgeAccounts')
    probe('internal/gen/db', 'ops_risk.sql.go', "WHERE (r->>'Venue',r->>'Account')=(o.venue,o.venue_account)", "WHERE false", 'TestHedgeAccounts')
    probe(*queue, "WHERE q.entity_id=$1 AND o.venue||' '||o.venue_account=ANY($2::text[])", "WHERE q.entity_id=$1 AND $2::text[] IS NOT NULL", 'TestHedgeAccounts')
    probe(*queue, "p.venue||' '||p.venue_account=ANY($3::text[])", "$3::text[] IS NOT NULL", 'TestHedgeAccounts')
    probe('internal/adapters/postgres', 'market_lease.go', '(h.origin<>\'testnet\' OR h.sandbox_until > (extract(epoch FROM clock_timestamp())*1000000)::bigint)', 'true', 'TestHedgeResumeOrigins')
    probe('internal/adapters/postgres', 'market_lease.go', '(h.origin=\'` + market.SyntheticOrigin', '(h.origin<>\'` + market.SyntheticOrigin', 'TestHedgeResumeOrigins')
    probe('internal/gen/db', 'ops_risk.sql.go', 'e.entity_id=$1 AND e.command_id IS NULL', 'e.entity_id=$1', 'TestHedgeResume')
    probe('internal/gen/db', 'ops_risk.sql.go', 'e.entity_id=$1 AND e.command_id IS NULL', 'e.entity_id=$1 AND false', 'TestHedgeResume')
    probe('internal/gen/db', 'ops_risk.sql.go', 'FROM hedge_stalled s WHERE', 'FROM hedge_stalls s WHERE', 'TestHedgeStall')

    fence = 'internal/gen/db', 'wallet_convert.sql.go'
    probe(*fence, 'AND h.active AND (h.generation', 'AND (h.generation', 'TestConvertFence/new_session')
    probe(*fence, 'LIMIT 1) c ON NOT c.halted', 'LIMIT 1) c ON true', 'TestConvertPriceBeforeFence')
    probe(*fence, "\n    AND s.usable_until_us >", "\n    AND 9000000000000000 >", 'TestConvertPriceBeforeFence')
    probe('internal/adapters/postgres', 'market.go', 'err := f.q.LimitMarket(ctx, marketWait.String())', 'err := ctx.Err()', 'TestMarketWaits')
    probe('internal/adapters/postgres', 'market.go', 'marketWait = time.Second', 'marketWait = 5 * time.Second', 'TestMarketWaits')
    probe('internal/gen/db', 'market.sql.go', ' > 0 AS watched', ' < 0 AS watched', 'TestConvertLatePublish')
    probe(*fence, "$2::text, 'LATE')", "$2::text, NULL)", 'TestConvertLatePublish')
    probe('internal/adapters/postgres', 'wallet_convert.go', 's.late.Store(key, before+1)', '_ = key', 'TestConvertLatePublish')
    probe('internal/gen/db', 'policy_board.sql.go', "set_config('lock_timeout',", "set_config('application_name',", 'TestBoardResumeLimits')
    probe('internal/gen/db', 'policy_board.sql.go', "set_config('transaction_timeout',", "set_config('application_name',", 'TestBoardResumeLimits')
    probe('internal/gen/db', 'wallet_rekey.sql.go', "'wallet_convert_orders', count(*), 0", "'wallet_convert_orders', 0, count(*)", 'TestWalletNewKeyConversions')
    probe('internal/adapters/postgres', 'wallet_rekey.go', '\t{[]string{"wallet_convert_orders"}, []string{"wallet_convert_orders.intent_hmac_key_version"}, (*WalletAuth).rekeyConversion},\n', '', 'TestWalletNewKeyConversions')
    # The testnet's own price of the coin values nothing.
    probe('internal/adapters/postgres', 'ops_risk.go', '\t\t\tb = orders.DollarBook(b)\n', '\t\t\tif c.Route.Pair != market.StableDollar {\n\t\t\t\tb = orders.DollarBook(b)\n\t\t\t}\n', 'TestExposureTotal')


if __name__ == "__main__":
    register(probe)
