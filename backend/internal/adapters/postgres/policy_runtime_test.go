package postgres

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestBoardSignedQuoteCut(t *testing.T) {
	b, _ := frameFixture(t)
	m := orderFixture(t)
	b.Profile.UntilUS = orderUS + 2000000
	enabled := func() []sqlStep {
		raw := string(asJSON(b.Profile))
		steps := m.gates()
		for i, x := range steps {
			if x.name == "LockRiskPosition" || x.name == "LockQuoteGuard" {
				steps[i].values[len(x.values)-1] = raw
			}
		}
		return steps
	}
	var q orders.Quote
	quote := func(f *Facts) error { var e error; q, e = f.RequestQuote(t.Context(), m.scope, m.req); return e }
	orderRun(t, append(enabled(), rowOf("CreateQuote", "Q"), countOf("OrderAudit", 1)), quote, nil)
	if q.ExpiresAt.UnixMicro() != b.Profile.UntilUS || q.Levels[0].Price != "100.21" {
		t.Fatal(q)
	}
	// The deepest tier is one unit, the single limit 105 and the buffer 5%.
	control := m.scope.Controls[m.source.Pair]
	narrow := func() []sqlStep {
		steps := enabled()
		for _, x := range steps {
			if x.name == "LockBudget" && x.values[0] == int64(3) {
				x.values[1] = asJSON(capacity.Global{Currency: "USD", Zone: "UTC", Single: "105", Day: "1000"})
			}
		}
		return steps
	}
	orderRun(t, append(narrow(), rowOf("CreateQuote", "Q"), countOf("OrderAudit", 1)), quote, nil)
	control.USDPerBase.Short = decimalValue(t, "100.01")
	m.scope.Controls[m.source.Pair] = control
	orderRun(t, narrow(), quote, orders.ErrUnavailable)
	control.USDPerBase = flat(t, "100")
	m.scope.Controls[m.source.Pair] = control
	b.Profile.Sources[0].Enabled = "false"
	orderRun(t, append(untilStep(enabled(), "HedgeFreeStock"), rowOf("OtherRiskPositions")), quote, orders.ErrUnavailable)
	b.Profile.Sources[0].Enabled = "true"
	b.Profile.Limits = nil
	orderRun(t, untilStep(enabled(), "ReadMarketBook"), quote, orders.ErrUnavailable)
	b, _ = frameFixture(t)
	b.Profile.Blocked = true
	orderRun(t, untilStep(enabled(), "ReadMarketBook"), quote, orders.ErrUnavailable)
	b.Profile.Blocked = false
	steps := enabled()
	steps[0].values[0] = "{}"
	orderRun(t, untilStep(steps, "ReadMarketBook"), quote, orders.ErrUnavailable)
	var g orderGate
	g.profile = string(asJSON(b.Profile))
	g.Plan.Entity = m.scope.Entity
	g.Plan.Pair = m.source.Pair
	g.Policy = m.policy
	g.At = sampleTime
	g.Limits.Single = "500"
	g.Limits.Currency = "USD"
	g.product.Product.Settlement.PermitAnchor = true
	f := &Facts{}
	if f.guardQuote(&g, nil) {
		t.Fatal("mismatched anchor")
	}
}
func TestBoardDispatchFilter(t *testing.T) {
	b, _ := frameFixture(t)
	raw := string(asJSON(b.Profile))
	ctx := t.Context()
	r := requestFixture(t)
	run := func(f *Facts) error { _, e := f.ReserveHedge(ctx, r); return e }
	tx := mockHedge(t, hedgeReserve...)
	tx.position[11] = raw
	tx.verify(t, nil, run)
	tx = mockHedge(t, hedgePrepare[:len(hedgePrepare)-len(hedgeEvaluation)]...)
	tx.position[11] = "{}"
	tx.verify(t, venue.ErrUnavailable, run)
	book, _, _ := marketExample()
	book.At = sampleTime
	book.ValidUntil = sampleTime.Add(time.Second)
	route := r.Routes[0]
	r.Routes[0].Revision++
	if offers, e := guardOffers(raw, &r, []hedge.Offer{{Route: r.Routes[0], Book: book}}, orderUS); e != nil || len(offers) != 0 {
		t.Fatal("stale route accepted")
	}
	route.FeeBasis = hedge.ReceiptFee
	if offers, e := guardOffers(raw, &r, []hedge.Offer{{Route: route, Book: book}}, orderUS); e != nil || len(offers) != 0 {
		t.Fatal("wrong fee basis accepted")
	}
	b.Profile.Limits = nil
	missing := string(asJSON(b.Profile))
	if _, e := guardOffers(missing, &r, nil, orderUS); !errors.Is(e, venue.ErrUnavailable) {
		t.Fatal(e)
	}
	for _, profile := range []string{"{}", missing} {
		riskTx := mockRisk(t, positionRead...)
		riskTx.position[11] = profile
		riskTx.check(t, risk.ErrPolicy, func(f *Facts) error { _, e := f.EvaluateRisk(ctx, r.Risk, nil); return e })
	}
}
func TestBoardFXFeeAndBinding(t *testing.T) {
	b, _ := frameFixture(t)
	x, r, _ := brokerSample(t)
	book, _, _ := marketExample()
	book.At = sampleTime
	book.ValidUntil = sampleTime.Add(time.Second)
	book.Source = x.Source
	tx := brokerTx(t, brokerPrepare[:slices.Index(brokerPrepare, "BrokerFunds")]...)
	tx.position[11] = "{}"
	if _, _, e := New(tx).AcquireBroker(t.Context(), x, r); !errors.Is(e, venue.ErrUnavailable) {
		t.Fatal(e)
	}
	b.Profile.Limits[0].Instrument = x.Pair
	src := &b.Profile.Sources[0]
	src.Venue, src.Instrument, src.Account, src.Inventory, src.Collateral = x.Venue, x.Pair, x.Alias, x.Position, x.Collateral
	src.FeePerBase, src.FeeBasis, src.Revision, src.FeeRate = "0.1", "PER_BASE", r.Revision, "0"
	raw := string(asJSON(b.Profile))
	if !guardBroker(raw, x, &r, &book, orderUS) || r.Risk.Config.Revision != 1 {
		t.Fatal("approved FX source denied")
	}
	r.FeePerBase = decimalValue(t, "0.2")
	if guardBroker(raw, x, &r, &book, orderUS) {
		t.Fatal("fee override")
	}
}

func TestBoardAnchorOnlyNeedsCurrentBank(t *testing.T) {
	b, s := frameFixture(t)
	b.Fiat[0].Enabled = false
	b.BankCurrencies = nil
	c := boardChange(t, b, s, "FIAT_ENABLED", "true")
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	m := orderFixture(t)
	m.req.Pair = "USDT/USD"
	m.product.Spot = ""
	m.product.Settlement.PermitAnchor = true
	m.product.Settlement.Rate, m.product.Settlement.Lower, m.product.Settlement.Upper = "1", "0.99", "1.01"
	m.policy.Valuation.From = "USD"
	b.Profile.Marks[0].Pair = m.req.Pair
	raw := string(asJSON(b.Profile))
	steps := untilStep(m.gates(), riskLock)
	steps[0].values[0] = raw
	steps[2].values[2] = int64(1)
	steps[2].values[3] = true
	steps[5].values[1] = bytes.ReplaceAll(steps[5].values[1].([]byte), []byte("BTC"), []byte("USDT"))
	quote := func(f *Facts) error { _, e := f.RequestQuote(t.Context(), m.scope, m.req); return e }
	orderRun(t, append(slices.Clone(steps), sqlError("AnchorOnlyPolicy", risk.ErrInvalid)), quote, risk.ErrInvalid)
	tail := []sqlStep{stateStep(1, false), rowOf("SettlementHeld", int64(0)), rowOf("CurrentUSD", "0")}
	orderRun(t, slices.Concat(steps, []sqlStep{rowOf("AnchorOnlyPolicy", raw)}, orderBudget()[4:], tail), quote, orders.ErrUnavailable)
}
