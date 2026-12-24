//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Install nothing in the target pair. The independently imported material
// is the only input that contains executable terms for either subject.
type setupSite struct {
	*fiatSite
	seed           *board.PairSetup
	resource, gate string
	permissions    []string
}

func setupInputs(t *testing.T, ccy string, closed bool, clearing ...string) *setupSite {
	t.Helper()
	x := emptyFiatSite(t, time.Hour, clearing...)
	key, product, client := x.fiatInputs(t, ccy)
	client.PairBPS, client.GlobalBPS = "11", "12"
	client.CustomerBPS = map[string]string{client.Routes[0].Venue: "10"}
	dealer := client
	dealer.CustomerBPS = nil
	dealer.PairBPS = "14"
	dealer.SingleUse = true
	a := &x.approval
	a.PairSetups = []board.PairSetup{{
		ID: "local-set", Party: "client", Pair: key.Pair, Currency: ccy, BankID: "b", Product: product,
		Policies: []board.SetupPolicy{{Subject: "client", Policy: client}, {Subject: "dealer", Policy: dealer}},
	}}
	d := &setupSite{fiatSite: x, seed: &a.PairSetups[0],
		resource: ops.ResourceID("issuer", "PAIR_SETUP", "client", "", key.Pair),
		gate:     ops.ResourceID("issuer", "FIAT_ENABLED", "", "", ccy)}
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT account_key FROM registry_bindings
 WHERE entity_id='issuer' AND external_id='b' AND role='BANK' AND currency=$1`, ccy).Scan(&d.seed.BankKey))
	a.Choices[d.resource] = []string{d.seed.ID}
	a.Choices[d.gate] = []string{"false"}
	// Enumerate the required grants independently of the import and write paths.
	d.permissions = []string{d.resource, ops.ResourceID("issuer", "PAIR_ENABLED", "client", "", key.Pair)}
	for _, sub := range []string{"client", "dealer"} {
		for _, kind := range []string{"PAIR_BPS", "GLOBAL_BPS", "MANUAL_BPS", "QUOTE_TEMPLATE", "QUOTE_TTL", "USD_LONG", "USD_SHORT"} {
			d.permissions = append(d.permissions, ops.ResourceID("issuer", kind, "client", sub, key.Pair))
		}
		for _, route := range client.Routes {
			d.permissions = append(d.permissions, ops.VenueResourceID("issuer", "client", sub, key.Pair, route.Venue, route.Pair, route.Account, route.Inventory))
		}
	}
	sp := client.Routes[0]
	d.permissions = append(d.permissions, ops.ResourceID("issuer", "CUSTOMER_BPS", "client", "client", key.Pair+"@"+sp.Venue+"@"+sp.Account))
	if closed {
		apply(t.Context(), d.a, d.switchFiat(false, 0)).check(t, nil, false)
	} else {
		d.permissions = append(d.permissions, d.gate)
	}
	d.op.Grants = append(d.op.Grants, d.permissions...)
	return d
}

// endCredit keeps the client's credit line and moves its end.
func (d *setupSite) endCredit(t *testing.T, until int64) {
	t.Helper()
	var revision int64
	var line capacity.Policy
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT revision,policy FROM budget_heads WHERE entity_id='issuer' AND institution_id='client' AND asset=''").Scan(&revision, &line))
	line.UntilUS = until
	apply(t.Context(), d.a, limitsFor("client", revision, line)).check(t, nil, false)
}

func (d *setupSite) switchFiat(enabled bool, rev int64) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, "issuer", d.seed.Currency, enabled, rev, "other-operator")
	}
}

func setupProfile(name string, grants ...string) id.Profile {
	return id.Profile{Organization: "issuer", Principal: name, Role: id.Operator, TradingLead: true,
		Grants: append([]string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "RULE_MANAGE", "CONFIG_READ", "REGISTRY_READ", "AUDIT_READ", "CHECKS_READ", "BENEFICIARY_READ"}, grants...)}
}

// A new principal and ticket per writer. RunOperations rechecks the current
// grant and captures both admissions and the result on the actual database.
func (d *setupSite) session(t *testing.T, conn postgres.Beginner, p id.Profile) financeConsole {
	t.Helper()
	return d.login(t, p)(conn)
}
func (d *setupSite) login(t *testing.T, p id.Profile) func(postgres.Beginner) financeConsole {
	t.Helper()
	u := consoleSubject(t, d.database, p, true)
	ticket := u.login(t)
	ctx := t.Context()
	return func(conn postgres.Beginner) financeConsole {
		store := postgres.NewProtected(conn, d.key)
		return func(req ops.Request) (any, error) {
			r := u.request
			r.RequestID = rand.Text()
			call, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			return store.RunOperations(call, r, u.Rules, ticket, req)
		}
	}
}

func (d *setupSite) review(t *testing.T, run financeConsole) board.Rule {
	t.Helper()
	p := run.get(t, ops.Query{Resource: "rules", ID: d.resource}).(board.Page)
	rows := p.Items.([]board.Rule)
	if len(rows) != 1 || p.NextCursor != "" {
		t.Fatal("missing approved setup")
	}
	r := rows[0]
	if !r.Editable || r.Detail == nil || len(r.Detail.Fingerprint) != 64 || r.ResourceID != d.resource || r.Kind != "PAIR_SETUP" || r.Section != "pairs" ||
		r.Party != "client" || r.Pair != d.seed.Pair || r.Value != "UNCONFIGURED" || !slices.Equal(r.Options, []string{d.seed.ID}) ||
		r.Detail.Current.Value != r.Value || len(r.Detail.Options) != 1 || r.Detail.Options[0].Value != d.seed.ID || r.Detail.Options[0].Setup == nil {
		t.Fatal("wrong reviewed setup or no permission", r.Kind, r.Editable, r.Options)
	}
	return r
}

func (d *setupSite) redacted(t *testing.T, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	requireOK(t, err)
	for _, private := range []string{d.seed.BankKey, regBank().Bank.Number, "test-stock", "verified-local", "ClientAccount", "TradingAccount", "PairSetups", "_ruleHistory", "_setupGrants"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private import, account or receipt fields in a public result")
		}
	}
}

func (d *setupSite) installed(t *testing.T, actor, op string) {
	t.Helper()
	pair := d.seed.Pair
	product, e := json.Marshal(d.seed.Product)
	requireOK(t, e)
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(revision=1 AND definition=$2::jsonb AND actor=$3)
 FROM instrument_versions WHERE entity_id='issuer' AND institution_id='client' AND pair=$1)
 AND (SELECT count(*)=2 FROM trading_policies WHERE entity_id='issuer' AND institution_id='client' AND pair=$1)
 AND (SELECT count(*)=1 AND bool_and(revision=1 AND NOT enabled) FROM fiat_versions WHERE entity_id='issuer' AND currency=$4)
 AND (SELECT count(*)=1 FROM ops_commands c JOIN ops_receipts r ON r.entity_id=c.entity_id AND r.command_id=c.id
  JOIN access_events a ON a.entity_id=c.entity_id AND a.request_id=c.request_id AND a.principal=c.actor
  WHERE c.operation_id=$5 AND c.actor=$3 AND c.action='RULE_MANAGE' AND a.outcome='OK' AND r.receipt ? '_ruleHistory')`, pair, product, actor, d.seed.Currency, op)
	for _, s := range d.seed.Policies {
		raw, err := json.Marshal(s.Policy)
		requireOK(t, err)
		expect(t, d.b, `(SELECT count(*)=1 AND bool_and(revision=1 AND definition=$3::jsonb AND actor=$4) FROM trading_policies
 WHERE entity_id='issuer' AND institution_id='client' AND pair=$1 AND subject_id=$2)`, pair, s.Subject, raw, actor)
	}
}

func (d *setupSite) history(t *testing.T, run financeConsole, r board.Rule, c board.Change, receipt ops.Receipt) ops.RuleHistory {
	t.Helper()
	a := receipt.Audit
	if receipt.Status != "APPLIED" || receipt.OperationID != c.OperationID || a == nil || a.Kind != "RULE_MANAGE" || a.Actor != "installer" || a.ResourceID != d.resource ||
		a.Section != "pairs" || a.OldValue != "UNCONFIGURED" || a.NewValue != d.seed.ID || a.Version != "2" || a.Reason != c.Reason {
		t.Fatal("wrong setup audit")
	}
	h := run.get(t, ops.Query{Resource: "rule-history", ID: c.OperationID, Actor: a.Actor, ResourceID: d.resource}).(ops.RuleHistory)
	x := h.Detail
	if h.Status != "RECORDED" || h.Audit != *a || x == nil || x.Kind != "PAIR_SETUP" || x.ResourceID != d.resource || x.Party != "client" || x.Pair != d.seed.Pair ||
		x.SourceBefore != "0" || x.SourceAfter != "1" || x.BoardBefore != "1" || x.BoardAfter != "2" || x.DetailFingerprint != c.DetailFingerprint ||
		!reflect.DeepEqual(x.Current, r.Detail.Current) || !reflect.DeepEqual(x.Selected, r.Detail.Options[0]) {
		t.Fatal("historical setup did not preserve the original selected terms")
	}
	d.redacted(t, []any{h, receipt})
	return h
}

func TestPairSetup(t *testing.T) {
	// Exact, independent price witnesses at 10 bps. The second ask is
	// 72,800. USD has no FX leg, EUR divides by 1.12 and JPY multiplies by 150.
	for _, tc := range []struct {
		ccy, fx, op, qty, price, total, bid, payout, next, prior string
		scale, windows                                           int
	}{
		{"USD", "", "NONE", "0.1", "70070", "7007", "69924", "6992.4", "72872.8", "0", 2, 0},
		{"EUR", "EUR/USD", "DIVIDE", "0.2", "62562.5", "12512.5", "62376.45", "12475.29", "65065", "1", 2, 1},
		{"JPY", "USD/JPY", "MULTIPLY", "0.1", "10510500", "1051050", "10487901.65", "1048790", "10930920", "0", 0, 1},
	} {
		t.Run(tc.ccy, func(t *testing.T) {
			d := setupInputs(t, tc.ccy, tc.prior == "1")
			// The client's credit ends before the approval does. The displayed
			// cutoff has to be the earlier of the two.
			until := orderClock(t, d.database).Add(30 * time.Minute)
			d.endCredit(t, until.UnixMicro())
			requireOK(t, d.importPolicy(t, d.approval))
			lead := d.session(t, d.a, setupProfile("installer", d.permissions...))
			switcher := d.session(t, d.a, setupProfile("activator", d.gate))
			buyer := lifecycleBuyer(t, d.database, d.scope)
			target := d.seed.Pair
			expect(t, d.b, `NOT EXISTS(SELECT FROM instrument_versions WHERE pair=$1)
 AND NOT EXISTS(SELECT FROM trading_policies WHERE pair=$1)
 AND (SELECT count(*)=$2::bigint FROM fiat_versions WHERE currency=$3)
 AND (SELECT profile ? 'PairSetups' AND NOT (payload ? 'PairSetups') FROM ops_policy_versions WHERE imported AND revision=1)
 AND (SELECT NOT (ops_policy ? 'PairSetups') FROM risk_books WHERE entity_id='issuer')`, target, tc.prior, tc.ccy)
			list := lead.get(t, ops.Query{Resource: "rules", Section: "pairs"}).(board.Page)
			if !slices.ContainsFunc(list.Items.([]board.Rule), func(v board.Rule) bool { return v.ResourceID == d.resource && v.Detail == nil && v.Editable }) {
				t.Fatal("setup was not listed in pairs")
			}
			r := d.review(t, lead)
			m := r.Detail.Options[0].Setup
			if r.Version != "1" || m.Currency != tc.ccy || m.FiatVersion != tc.prior || m.Spot != "BTC/USDT" || m.FX != tc.fx || m.FXOp != tc.op ||
				m.PriceScale != 2 || m.QuantityScale != 8 || m.AmountScale != tc.scale ||
				m.AnchorAsset != "USDT" || m.AnchorRate != "1" || m.DepegLower != "0.99" || m.DepegUpper != "1.01" || m.HoldingLimit != "300000" ||
				m.Always != (tc.ccy == "USD") || m.Sessions == nil || len(m.Sessions) != tc.windows || m.Until != until.UTC().Format("2006-01-02T15:04:05.000000Z") || len(m.Subjects) != 2 {
				t.Fatal("review lost a settlement, conversion, schedule or approval term", m)
			}
			if tc.fx != "" {
				start, err := time.Parse(time.RFC3339Nano, m.Sessions[0].Start)
				requireOK(t, err)
				end, err := time.Parse(time.RFC3339Nano, m.Sessions[0].End)
				requireOK(t, err)
				if !start.Equal(d.closeAt.Add(-time.Hour)) || !end.Equal(d.closeAt) {
					t.Fatal("different FX opening window")
				}
			}
			for i, s := range m.Subjects {
				if tc.fx != "" && !slices.Contains(s.Routes, board.SetupRoute{Venue: "fx-" + tc.ccy, Account: "paper-fx-" + tc.ccy, Instrument: tc.fx}) {
					t.Fatal("wrong FX account or direction", s.Routes)
				}
				if s.Subject != []string{"client", "dealer"}[i] || s.PairBPS != []string{"11", "14"}[i] || s.GlobalBPS != "12" || s.ManualBPS != "30" || s.LongUSD != "200000" || s.ShortUSD != "200000" ||
					s.SingleUse != (i == 1) || s.TTLMS != "30000" || s.SettleWithinUS != "86400000000" || len(s.Tiers) != 3 || s.Tiers[2].Through != "0.2" || len(s.Routes) != len(d.seed.Policies[i].Policy.Routes) ||
					!slices.ContainsFunc(s.Routes, func(x board.SetupRoute) bool {
						return x.Instrument == "BTC/USDT" && x.Venue == d.spot.Routes[0].Venue && x.Account == d.spot.Routes[0].Account && x.CustomerBPS == []string{"10", ""}[i]
					}) {
					t.Fatal("missing subject terms or route", s)
				}
			}
			d.redacted(t, []any{list, r})
			direct := orders.Request{Pair: "BTC/USDT", Side: "BUY", Quantity: "0.05"}
			old := orderQuote(t, d.database, d.scope, direct, nil)
			before := lifecycleMoney(t, d.database)
			cmd := reviewedChange(r, d.seed.ID)
			receipt := lead.write(t, cmd).(ops.Receipt)
			d.installed(t, "installer", cmd.OperationID)
			history := d.history(t, lead, r, cmd, receipt)
			sameReceipt(t, receipt, lead.write(t, cmd).(ops.Receipt))
			changed := cmd
			changed.Reason = "different intent"
			_, err := lead(ops.Request{Command: changed})
			opsWant(t, err, "OPERATION_MISMATCH")
			if got := buyer(desk.Input{Task: desk.Pairs}).Pairs; len(got) != 1 || got[0].Counter != "USDT" {
				t.Fatal("unopened fiat visible to the client", got)
			}
			for _, side := range []string{"BUY", "SELL"} {
				orderQuote(t, d.database, d.scope, orders.Request{Pair: target, Side: side, Quantity: tc.qty}, orders.ErrUnavailable)
			}
			var fill orders.Receipt
			apply(t.Context(), d.a, executeOrder(d.scope, orders.Intent{ClientOrderID: "stale-direct", QuoteID: old.QuoteID, Quantity: "0.05", SeenPrice: "70070"}, &fill)).check(t, orders.ErrUnavailable, false)
			if !old.ExpiresAt.After(orderClock(t, d.database)) || !slices.Contains(old.Levels, orders.Level{Quantity: "0.05", Price: "70070"}) {
				t.Fatal("stale quote must still be within its TTL at the reviewed price")
			}
			orderQuote(t, d.database, d.scope, direct, nil)
			live := lead.get(t, ops.Query{Resource: "checkup"}).(checkup.Report)
			preview := lead.get(t, ops.Query{Resource: "checkup", Currency: tc.ccy}).(checkup.Report)
			if live.Complete || live.Red != 1 || len(live.Items) != 1 || live.Items[0].Code != "ANCHOR_RATE" || live.Items[0].Currency != tc.ccy || !preview.Complete || preview.SimulatedCurrency != tc.ccy {
				t.Fatal("simulation and actual switch conflated", live.Items, preview.Items)
			}
			// Even a user granted the switch cannot open it with the setup approval.
			open := board.Change{OperationID: "review-open", ResourceID: d.gate, Value: "true", OldValue: "false", ExpectedVersion: "2", Reason: "local separate review"}
			_, err = switcher(ops.Request{Command: open})
			opsWant(t, err, "INVALID_CONFIG")
			d.installed(t, "installer", cmd.OperationID)
			if lifecycleMoney(t, d.database) != before {
				t.Fatal("setup, replay or inspection changed budgets or financial facts")
			}
			// Independently import synthetic activation terms. No setup material
			// remains on the active board, but the archived result is still exact.
			d.approval.Expected, d.approval.Proof, d.approval.PairSetups = 2, "local-activation", nil
			delete(d.approval.Choices, d.resource)
			d.approval.Choices[d.gate] = []string{"false", "true"}
			requireOK(t, d.importPolicy(t, d.approval))
			open.OperationID, open.ExpectedVersion = "open-now", "3"
			switcher.write(t, open)
			sameReceipt(t, receipt, lead.get(t, ops.Query{Resource: "operations", ID: cmd.OperationID}).(ops.Receipt))
			sameReceipt(t, receipt, lead.write(t, cmd).(ops.Receipt))
			if !reflect.DeepEqual(history, d.history(t, lead, r, cmd, receipt)) {
				t.Fatal("historical selection followed today's authority")
			}
			expect(t, d.b, `(SELECT count(*)=2 AND bool_and(enabled=(revision=2)) FROM fiat_versions WHERE currency=$1)
 AND (SELECT count(*)=4 AND count(*) FILTER(WHERE imported)=2 FROM ops_policy_versions)
 AND (SELECT count(*)=2 FROM ops_commands) AND NOT EXISTS(SELECT FROM order_receipts)`, tc.ccy)
			if pairs := buyer(desk.Input{Task: desk.Pairs}).Pairs; len(pairs) != 2 || !slices.Contains(pairs, desk.Pair{Base: "BTC", Counter: tc.ccy, Quantity: 8, Price: 2, Amount: uint32(tc.scale)}) {
				t.Fatal("activated pair or precision missing", pairs)
			}
			if tc.ccy == "JPY" {
				orderQuote(t, d.database, d.scope, orders.Request{Pair: target, Side: "BUY", Amount: "1051050.01"}, orders.ErrInvalid)
			}
			request := orders.Request{Pair: target, Side: "BUY", Quantity: tc.qty}
			// Customer sells at the 69,994 bid less 10 bps, dividing by
			// 1.121 for EUR or multiplying by 149.99 for JPY. Floor the
			// price first, then the payment at the cash currency precision.
			level := func(side, price, cash string) orders.Quote {
				t.Helper()
				q := orderQuote(t, d.database, d.scope, orders.Request{Pair: target, Side: side, Quantity: tc.qty}, nil)
				if !slices.Contains(q.Levels, orders.Level{Quantity: tc.qty, Price: price}) {
					t.Fatal("missing reviewed quote level", side, q.Levels)
				}
				expect(t, d.b, `EXISTS(SELECT FROM order_quotes q,jsonb_array_elements(q.snapshot->'Levels') l WHERE q.quote_id=$1 AND q.pair=$2
 AND l->>'Quantity'=$3 AND l->>'Price'=$4 AND l->>'Amount'=$5 AND q.side=$6 AND q.fiat_revision=2 AND q.product_revision=1 AND q.policy_revision=1)`,
					q.QuoteID, target, tc.qty, price, cash, side)
				return q
			}
			q := level("BUY", tc.price, tc.total)
			level("SELL", tc.bid, tc.payout)
			spot := market.Source{Venue: d.spot.Routes[0].Venue, Pair: "BTC/USDT"}
			publishOrderBook(t, d.database, spot, d.scope.Live[spot], 3, "69994", [2]string{"72800", "1"})
			fresh := orderQuote(t, d.database, d.scope, request, nil)
			if q.QuoteID == fresh.QuoteID || !slices.Contains(q.Levels, orders.Level{Quantity: tc.qty, Price: tc.price}) || !slices.Contains(fresh.Levels, orders.Level{Quantity: tc.qty, Price: tc.next}) {
				t.Fatal("expected distinct original and refreshed market quotes", q.Levels, fresh.Levels)
			}
		})
	}
}
