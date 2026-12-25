package postgres

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/jackc/pgx/v5"
)

func TestDeskAuthority(t *testing.T) {
	ctx := t.Context()
	tk := authn.Issue()
	n := 0
	var poll desk.Input
	stop := func() {}
	snapshot := func(entity string) desk.Inputs {
		if entity != "issuer" {
			t.Fatal(entity)
		}
		n++
		stop()
		return desk.Inputs{}
	}
	run := func(s *Store) error {
		d := Desk{Trading: s, Snapshot: snapshot}
		_, e := d.Run(ctx, authReq, authPolicy, tk, poll)
		return e
	}
	runAccess(t, nil, run, id.ErrDenied, 0)
	poll.Task = desk.Halt
	runAccess(t, nil, run, ErrInvalid, 0)
	profile := accessProfile
	steps := func() []sqlStep {
		a := sessionSQL("LockSession", profile, 320000)
		b := sessionSQL("ReadSession", profile, 320000)
		return []sqlStep{a, meterSQL, auditSQL, b}
	}
	poll = desk.Input{Task: desk.Lookup, Target: "ac", Reference: "C1"}
	runAccess(t, append(steps(), rowOf("FindReceipt", sampleReceipt()), activeSQL), run, nil, 2)
	if n != 0 {
		t.Fatal("read touched feed")
	}
	runAccess(t, append(steps(), sqlError("FindReceipt", pgx.ErrNoRows), auditSQL), run, orders.ErrMissing, 2)
	poll.Task = desk.Place
	poll.Intent = orders.Intent{ClientOrderID: "c1", QuoteID: "unknown"}
	miss := append(steps(), rowOf("ClaimOrderIntent", int64(7)), sqlError("LockQuoteUsage", pgx.ErrNoRows), auditSQL)
	runAccess(t, append(slices.Clone(miss), countOf("OrderAudit", 1)), run, orders.ErrMissing, 3)
	runAccess(t, append(slices.Clone(miss), sqlError("OrderAudit", io.EOF)), run, io.EOF, 2)
	// Nobody is told of a refusal after the time of the request, so none is recorded.
	before := ctx
	ctx, stop = context.WithCancel(before)
	runAccess(t, slices.Clone(miss), run, orders.ErrMissing, 2)
	ctx, stop = before, func() {}
	fail := append(steps(), sqlError("ClaimOrderIntent", ErrCommitUnknown))
	runAccess(t, fail, run, ErrCommitUnknown, 1)
	if n != 3 {
		t.Fatal(n)
	}
	poll.Task = desk.Quote
	poll.Quote = orders.Request{Pair: "BTC/USDT", Side: "BUY"}
	// Uncertainty wins even if a joined error also looks like a refusal.
	runAccess(t, append(steps(), sqlError("LockQuoteGuard", errors.Join(ErrCommitUnknown, orders.ErrClosed))), run, ErrCommitUnknown, 1)
	profile.Accounts = []id.Account{{ID: "ac", Name: "内部", Internal: true}}
	profile.Role = id.Trader
	profile.Account = ""
	poll.Task = desk.Override
	poll.Manual.QuoteID = "manual"
	runAccess(t, append(steps(), auditSQL, countOf("OrderAudit", 1)), run, orders.ErrForbidden, 3)
}

// Whatever is still noted about a refused order ends a second after its request.
func TestDeskEndsInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		due := time.Now().Add(500 * time.Millisecond)
		ctx, cancel := context.WithDeadline(t.Context(), due)
		defer cancel()
		steps := []sqlStep{sessionSQL("LockSession", accessProfile, 320000), meterSQL, auditSQL, sessionSQL("ReadSession", accessProfile, 320000),
			rowOf("ClaimOrderIntent", int64(7)), sqlError("LockQuoteUsage", pgx.ErrNoRows), auditSQL, countOf("OrderAudit", 1)}
		tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: steps}
		for _, s := range steps {
			tx.steps = append(tx.steps, s.step)
		}
		d := Desk{Trading: New(tx), Snapshot: func(string) desk.Inputs { return desk.Inputs{} }}
		_, err := d.Run(ctx, authReq, authPolicy, authn.Issue(), desk.Input{Task: desk.Place, Target: "ac", Intent: orders.Intent{ClientOrderID: "c1", QuoteID: "unknown"}})
		late := due.Add(time.Second)
		// Two transactions of the request, one rollback and two audits.
		if want := []time.Time{due, due, late, late, late}; !errors.Is(err, orders.ErrMissing) || len(tx.script) != 0 || !slices.EqualFunc(tx.ends, want, time.Time.Equal) {
			t.Fatal(err, len(tx.script), tx.ends, due)
		}
	})
}

func TestDeskReads(t *testing.T) {
	m := orderFixture(t)
	ctx := t.Context()
	g := Grant{Session: id.Session{Profile: id.Profile{Principal: "u", Organization: "desk", Role: id.Trader}, Revision: 1}}
	var out desk.Output
	check := func(task desk.Task, steps []sqlStep, want error) {
		t.Helper()
		orderRun(t, steps, func(f *Facts) error {
			var e error
			out, e = f.runDesk(ctx, g, m.scope, desk.Input{Task: task, Target: "client", Reference: "O3", Filter: orders.Filter{Limit: 1}})
			return e
		}, want)
	}
	check(99, nil, id.ErrDenied)
	check(desk.Order, []sqlStep{rowOf("FindReceipt", sampleReceipt())}, nil)
	check(desk.Confirmation, []sqlStep{rowOf("FindReceipt", sampleReceipt()), countOf("OrderAudit", 1)}, nil)
	check(desk.History, []sqlStep{rowOf("ListReceipts")}, nil)
	check(desk.Revisit, m.terms()[1:], nil)
	check(desk.Quote, nil, orders.ErrInvalid)
	check(desk.Positions, nil, id.ErrDenied)
	g.Grants = []string{"RISK_READ"}
	check(desk.Positions, []sqlStep{sqlError("RiskFrame", io.EOF)}, io.EOF)
	check(desk.Pairs, []sqlStep{sqlError("DeskPairs", io.EOF)}, io.EOF)
	check(desk.Pairs, []sqlStep{rowOf("DeskPairs", [][]any{{"BTC/USDT", []byte("?"), false}})}, ErrInvalid)
	rows := [][]any{{"BTC/USDT", asJSON(m.product), false}, {"ETH/USDT", asJSON(catalog.Product{}), false}}
	check(desk.Pairs, []sqlStep{rowOf("DeskPairs", rows)}, nil)
	if len(out.Pairs) != 1 || out.Pairs[0] != (desk.Pair{Base: "BTC", Counter: "USDT", Quantity: 8, Price: 2, Amount: 2}) {
		t.Fatal(out.Pairs)
	}
}

func TestDeskControlHistory(t *testing.T) {
	ctx := t.Context()
	g := Grant{Session: id.Session{Profile: id.Profile{Principal: "trader", Organization: "desk", Role: id.Trader}, Revision: 1}}
	check := func(task desk.Task, ref string, steps []sqlStep, want error) {
		t.Helper()
		orderRun(t, steps, func(f *Facts) error {
			o, e := f.runDesk(ctx, g, orders.Scope{}, desk.Input{Task: task, Reference: ref})
			if e == nil && (o.Progress.Revision != 1 || o.Progress.ID != ref || !o.Progress.AllStopped()) {
				t.Fatal(o.Progress)
			}
			return e
		}, want)
	}
	check(desk.Control, "", []sqlStep{sqlError("DeskControl", io.EOF)}, io.EOF)
	check(desk.Control, "", []sqlStep{sqlError("DeskControl", pgx.ErrNoRows)}, orders.ErrUnavailable)
	check(desk.Inspect, "older", []sqlStep{sqlError("DeskControl", pgx.ErrNoRows)}, orders.ErrMissing)
	check(desk.Control, "older", nil, ErrInvalid)
	check(desk.Halt, "", nil, ErrInvalid)
	check(desk.Halt, "bad id", nil, ErrInvalid)
	check(desk.Inspect, "", nil, ErrInvalid)
	cmd := func(key string) sqlStep {
		return rowOf("ExecutionCommand", "desk", int64(1), key, "trader", "TRADER_STOP", "", true, int64(0), []string{"fx"}, orderUS)
	}
	halt := rowOf("DeskControl", "older", int64(1), "", true, orderUS, []string{"fx"}, []string{"fx"}, []int64{orderUS + 1})
	check(desk.Inspect, "not-matching", []sqlStep{halt}, ErrInvalid)
	check(desk.Inspect, "older", []sqlStep{halt}, nil)
	check(desk.Halt, "older", []sqlStep{countOf("EnsureExecutionLock", 1), rowOf("LockExecution", "desk"), cmd("older"), stateStep(2, false), halt}, nil)
}

func TestDealerPreview(t *testing.T) {
	m := orderFixture(t)
	m.scope.CanAdjust = true
	m.scope.Channel = orders.Trader
	var current desk.Ladder
	run := func(f *Facts) error {
		o, e := f.runDesk(t.Context(), Grant{}, m.scope, desk.Input{Task: desk.LadderView, Quote: m.req})
		current = o.Ladder
		return e
	}
	orderRun(t, slices.Concat(m.gates(), m.gates()), run, nil)
	if current.Source != "kraken" || len(current.Buy) != 1 || len(current.Sell) != 1 || len(current.Serial) != 64 ||
		current.Buy[0].Price != "100" || current.Buy[0].Indicative != "100.1" || current.Sell[0].Price != "99" ||
		!current.ManualAllowed || current.MaxDeviationBPS != "30" || !current.Until.Equal(sampleTime.Add(time.Second)) {
		t.Fatal(current)
	}
	orderRun(t, []sqlStep{sqlError("LockQuoteGuard", io.EOF)}, run, io.EOF)
	unavailable := []sqlStep{sqlError("LockQuoteGuard", pgx.ErrNoRows)}
	orderRun(t, slices.Concat(unavailable, unavailable), run, orders.ErrUnavailable)
	m.policy.ManualBPS = ""
	orderRun(t, slices.Concat(unavailable, m.gates()), run, nil)
	if current.ManualAllowed || current.MaxDeviationBPS != "0" || len(current.Buy) != 0 || len(current.Sell) != 1 {
		t.Fatal(current)
	}
	m.policy.TTL = time.Millisecond
	m.policy.ManualBPS = "3.9"
	obs := m.scope.Observations["USDT"]
	obs.Until = sampleTime.Add(1 * time.Microsecond)
	m.scope.Observations["USDT"] = obs
	orderRun(t, slices.Concat(m.gates(), m.gates()), run, orders.ErrUnavailable)
	var v dealerView
	if e := v.merge(orderGate{}, pricing.Ladder{}, false); !errors.Is(e, orders.ErrUnavailable) {
		t.Fatal(e)
	}
}

func TestDealerPublicSource(t *testing.T) {
	m := orderFixture(t)
	m.scope.Channel = orders.Trader
	steps := slices.Concat(m.gates(), m.gates())
	for _, step := range steps {
		if step.name == "ReadMarketBook" {
			step.values[6] = asJSON(storedLevels{Origin: "bitstamp", OriginSince: 12, Bids: []priceLevel{{"99", "3"}}, Asks: []priceLevel{{"100", "3"}}})
		}
	}
	orderRun(t, steps, func(f *Facts) error {
		o, e := f.runDesk(t.Context(), Grant{}, m.scope, desk.Input{Task: desk.LadderView, Quote: m.req})
		if o.Ladder.Source != "bitstamp" {
			t.Fatal("internal alias on dealer ladder", o.Ladder.Source, e)
		}
		return e
	}, nil)
}

func TestDealerSource(t *testing.T) {
	if dealerSource(nil) != "结算基准" || dealerSource([]string{"b", "a", "b"}) != "a / b" ||
		dealerSource([]string{strings.Repeat("a", 64), strings.Repeat("b", 64)}) != "多来源合成" {
		t.Fatal("source attribution")
	}
}

func TestDealerLiveDepth(t *testing.T) {
	b, p, _ := marketExample()
	p.TTL = time.Minute
	key := b.Source
	book := func(origin string) sqlStep {
		since := int64(0)
		if origin == "bad epoch" {
			origin = "bitstamp"
			since = 31
		}
		if origin == "kraken" {
			since = 23
		}
		row := orderBook()
		row.values[5] = asJSON(p)
		row.values[6] = asJSON(storedLevels{OriginSince: since, Origin: origin, Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)})
		return row
	}
	head := rowOf("CurrentDealerBook", int64(7))
	for _, steps := range [][]sqlStep{
		{sqlError("CurrentDealerBook", pgx.ErrNoRows)},
		{head, book("invalid")}, {head, book("multi")}, {head, book("bad epoch")}, {head, sqlError("ReadMarketBook", io.EOF)},
		{head, book("testnet"), rowOf("HedgeClock", orderUS+5000000)},
		{head, book("binance"), sqlError("HedgeClock", io.EOF)},
	} {
		orderRun(t, steps, func(f *Facts) error {
			_, err := f.depth(t.Context(), &key)
			return err
		}, orders.ErrUnavailable)
	}
	for _, origin := range []string{"binance", "bitstamp", "kraken"} {
		run := func(s *Store) error {
			d := Desk{Trading: s, LeasedFeed: &key}
			out, err := d.Run(t.Context(), authReq, authPolicy, authn.Issue(), desk.Input{Task: desk.Depth})
			if err == nil && (out.Depth.Origin != origin || (origin == "kraken" && out.Depth.OriginSince != 23) || out.Depth.ValidUntil.Sub(out.ServerTime) != 5*time.Second || out.Depth.Version != 30) {
				t.Fatal(out.Depth)
			}
			return err
		}
		profile := accessProfile
		profile.Role, profile.Account = id.Trader, ""
		steps := []sqlStep{sessionSQL("LockSession", profile, 320000), meterSQL, auditSQL,
			sessionSQL("ReadSession", profile, 320000), head, book(origin), rowOf("HedgeClock", orderUS), activeSQL, rowOf("CheckMarketLease", true)}
		runAccess(t, steps, run, nil, 2)
	}
	orderRun(t, nil, func(f *Facts) error { _, err := f.depth(t.Context(), nil); return err }, orders.ErrUnavailable)
}
