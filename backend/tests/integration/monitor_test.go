//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/monitor"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/jackc/pgx/v5"
)

func monitorSubject() id.Profile {
	return id.Profile{Organization: "issuer", Principal: "observer", Role: id.OpsReader,
		Grants: []string{"OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "OPS_CONTEXT", "AUDIT_READ", "STAFF_READ", "CASH_READ", "SETTLEMENT_READ", "RISK_READ"}}
}

func monitorLock(t *testing.T, user authFixture) {
	t.Helper()
	for range user.Rules.Failures {
		if _, err := user.Login(t.Context(), user.request, user.user.Principal, "deliberately-wrong", "123456"); !errors.Is(err, id.ErrLogin) {
			t.Fatal("expected rejected login", err)
		}
	}
}

func monitorOrder(t *testing.T, d *database) orders.Scope {
	t.Helper()
	ctx := t.Context()
	s, policy := configureOrders(t, d)
	key, product := anchorDefinition()
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, s.Entity, "USD", true, 0, "operator")
	}).check(t, nil, false)
	apply(ctx, d.a, instrumentWrite(key, product, 0, "operator")).check(t, nil, false)
	spot := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, spot, s.Live[spot], 2, "69900", [2]string{"70000", "1"})
	policy.GlobalBPS, policy.Valuation.From, policy.LongUSD = "0", "USD", "700"
	apply(ctx, d.a, tradingRule(s, key.Pair, policy, 0)).check(t, nil, false)
	line := credit("200000")
	line.Near = "700"
	apply(ctx, d.a, limitsFor("client", 1, line)).check(t, nil, false)
	for _, currency := range []string{"USD", "BTC"} {
		for _, a := range []postgres.Account{
			{Key: "cash", Category: "BANK", Owner: "bank", Subaccount: "main"},
			{Key: "suspense", Category: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED"},
		} {
			a.Entity, a.Currency = s.Entity, currency
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
	}
	return s
}

func TestMonitorFacts(t *testing.T) {
	ctx := t.Context()
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	s := monitorOrder(t, d)
	store := postgres.New(d.b)
	reader := consoleSubject(t, d, monitorSubject(), true)
	who := ops.Scope(reader.login(t).Session)
	client := consoleSubject(t, d, consoleClient(), true)
	other := consoleClient()
	other.Organization = "neighbor"
	monitorLock(t, consoleSubject(t, d, other, true))
	read := func(since int64) monitor.Frame {
		t.Helper()
		r, err := store.ReadMonitor(ctx, who, since)
		requireOK(t, err)
		return r
	}
	opaque := regexp.MustCompile("^[a-f0-9]{64}$")
	keys := map[string]string{}
	var entity string
	var original monitor.Fact
	var lines []string
	record := func(label string, frame monitor.Frame, changes monitor.Changes) {
		b, err := json.Marshal(struct {
			monitor.Frame
			Changes monitor.Changes `json:"changes"`
		}{frame, changes})
		requireOK(t, err)
		lines = append(lines, label+" "+string(b))
	}
	var checkpoint monitor.State
	check := func(label string, want ...string) {
		t.Helper()
		frame := read(0)
		if entity == "" {
			entity = frame.Entity
		}
		if !opaque.MatchString(entity) || frame.Entity != entity || frame.AtUS <= 0 || frame.Active == nil || frame.Locks == nil || len(frame.Active) != len(want) {
			t.Fatalf("%s: incomplete observation %v", label, frame)
		}
		seen := map[string]bool{}
		for _, fact := range frame.Active {
			if !slices.Contains(want, fact.Code) || seen[fact.Code] || seen[fact.Reference] || !opaque.MatchString(fact.Reference) ||
				fact.AtUS != frame.AtUS || (keys[fact.Code] != "" && keys[fact.Code] != fact.Reference) {
				t.Fatalf("%s: incorrect, repeated or unstable fact %v", label, fact)
			}
			keys[fact.Code] = fact.Reference
			seen[fact.Code], seen[fact.Reference] = true, true
		}
		if label == "active" {
			if len(frame.Locks) != 1 {
				t.Fatal("expected one lock event", frame.Locks)
			}
			original = frame.Locks[0]
			if original.Reference != keys["LOGIN_LOCK"] || original.Code != "LOGIN_LOCK" || original.AtUS <= 0 || original.AtUS >= frame.AtUS {
				t.Fatal("lock occurrence lost its time or reference")
			}
		}
		if original.Reference == "" && len(frame.Locks) != 0 || original.Reference != "" && !slices.Equal(frame.Locks, []monitor.Fact{original}) {
			t.Fatal("another entity leaked or original lock event changed")
		}
		next, changes, err := checkpoint.Advance(frame)
		requireOK(t, err)
		wantDelta := map[string][2]int{
			"clean": {}, "near": {2, 0}, "active": {5, 1},
			"repeat": {}, "received": {0, 1}, "recovered": {0, 5},
		}
		if [2]int{len(changes.Opened), len(changes.Cleared)} != wantDelta[label] || len(changes.Historical) != 0 {
			t.Fatal("wrong alert transitions", label, changes)
		}
		checkpoint = next
		record(label, frame, changes)
	}
	check("clean")
	key, _ := anchorDefinition()
	q := orderQuote(t, d, s, orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "0.01"}, nil)
	var fill orders.Receipt
	apply(ctx, d.a, executeOrder(s, orders.Intent{ClientOrderID: "sample", QuoteID: q.QuoteID, Quantity: "0.01", SeenPrice: q.Levels[0].Price}, &fill)).check(t, nil, false)
	k := settlement.Key{Entity: s.Entity, Institution: s.Institution}
	var due int64
	requireOK(t, d.a.QueryRow(ctx, "SELECT id,due_us FROM obligations WHERE entity_id=$1 AND client_order_id='sample'", s.Entity).Scan(&k.ObligationID, &due))
	execute(t, d.a, `CREATE TABLE order_clock(at_time timestamptz NOT NULL);
 INSERT INTO order_clock VALUES (clock_timestamp());
 CREATE OR REPLACE FUNCTION budget_now() RETURNS timestamptz LANGUAGE sql VOLATILE AS $$ SELECT at_time FROM order_clock; $$;`)
	tick := func(us int64) { execute(t, d.a, "UPDATE order_clock SET at_time=$1", time.UnixMicro(us)) }
	tick(due - 1)
	check("near", "NEAR_LIMIT", "USD_LIMIT")
	apply(ctx, d.a, limitsFor("client", 2, credit("600"))).check(t, nil, false)
	monitorLock(t, client)
	halted, err := store.ChangeExecution(ctx, stopExecution())
	requireOK(t, err)
	tick(due)
	active := []string{"DOWNGRADE_GAP", "USD_LIMIT", "HALTED", "LOGIN_LOCK", "LATE_DELIVER", "LATE_RECEIVE"}
	check("active", active...)
	if len(read(original.AtUS).Locks) != 1 || len(read(original.AtUS+1).Locks) != 0 || len(read(original.AtUS+1).Active) != len(active) {
		t.Fatal("history filter changed current lock or lost an inclusive boundary")
	}
	tick(due + 1)
	check("repeat", active...)
	apply(ctx, d.a, assignCash(allocateProof(t, d, k, "receipt", 0, funding.Receipt, "USD", fill.Amount))).check(t, nil, false)
	tick(due + 2)
	check("received", active[:5]...)
	apply(ctx, d.a, assignCash(allocateProof(t, d, k, "delivery", 1, funding.Delivery, "BTC", "0.01"))).check(t, nil, false)
	review := settlement.Review{Command: settlement.Command{Key: k, Actor: "manager", Operation: "resolve", Expected: 2}, Resolve: true, Authorized: true, Reason: "VALIDATED"}
	apply(ctx, d.a, reviewDebt(review)).check(t, nil, false)
	settledState(t, d, k, 3, "SETTLED", "0", "0")
	requireOK(t, client.update(t, postgres.IdentityChange{Profile: client.user, Expected: 1, Unlock: true, Enabled: true}))
	requireOK(t, store.AckHalt(ctx, halted, "spot-1", "session-1"))
	resume := startExecution()
	resume.ID, resume.Writer, resume.Expected, resume.Required = "resume", "session-2", halted.Revision, []string{"spot-1"}
	_, err = store.ChangeExecution(ctx, resume)
	requireOK(t, err)
	// Clear the USD alert through a posted, verified synthetic conversion.
	// Neither the long limit nor the downgraded credit is increased.
	riskCurrencies(t, d, s.Entity).check(t, "USD", "700", "700", "", "", "")
	apply(ctx, d.a, openAccount(postgres.Account{Entity: s.Entity, Key: "cash", Category: "BANK", Owner: "bank", Subaccount: "main", Currency: "EUR"})).check(t, nil, false)
	fx := receiptProof(t, "conversion", "USD", "100")
	fx.Kind, fx.Counter, fx.Institution = funding.Exchange, "desk", ""
	fx.Received = funding.Leg{Account: "cash", Counter: "desk", Currency: "EUR", Amount: units(t, "90")}
	apply(ctx, d.a, registerCash(fx)).check(t, nil, false)
	riskCurrencies(t, d, s.Entity).check(t, "USD", "600", "600", "", "", "")
	tick(due + 3)
	check("recovered")
	monitorLock(t, client)
	tick(due + 4)
	later := read(0)
	_, changes, err := checkpoint.Advance(later)
	requireOK(t, err)
	if len(changes.Opened) != 1 || changes.Opened[0].Code != "LOGIN_LOCK" || len(changes.Cleared)+len(changes.Historical) != 0 {
		t.Fatal("distinct lock wrongly suppressed")
	}
	// If the next poll missed both the lock and its unlock, the original
	// event is still observable, without reactivating an expired incident.
	requireOK(t, client.update(t, postgres.IdentityChange{Profile: client.user, Expected: 2, Unlock: true, Enabled: true}))
	tick(due + 5)
	missed := read(0)
	_, history, err := checkpoint.Advance(missed)
	requireOK(t, err)
	if len(history.Opened)+len(history.Cleared) != 0 || len(history.Historical) != 1 || len(later.Locks) != 2 || history.Historical[0] != later.Locks[1] {
		t.Fatal("lock not recovered from history")
	}
	if len(later.Active) != 1 || len(later.Locks) != 2 || later.Locks[0] != original || later.Locks[1].Reference == original.Reference || later.Locks[1].Reference != later.Active[0].Reference {
		t.Fatal("a second lock needs a new occurrence", later)
	}
	record("missed", missed, history)
	if os.Getenv("LPMM_TEST_MONITOR_FRAMES") == "1" && flag.Lookup("test.run").Value.String() == "^TestMonitorFacts$" {
		for _, line := range lines {
			fmt.Println("LOCAL_MONITOR", line)
		}
	}
}

// Force a second connection to commit after the real read-only snapshot was
// acquired. No goroutine scheduling or sleeps determine the interleaving.
type monitorConcurrent struct {
	*pgx.Conn
	commit func()
}

func (m monitorConcurrent) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := m.Conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, "SELECT 1 FROM access_users LIMIT 1"); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	m.commit()
	return tx, nil
}

func TestMonitorSnapshot(t *testing.T) {
	ctx := t.Context()
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	reader := consoleSubject(t, d, monitorSubject(), true)
	who := ops.Scope(reader.login(t).Session)
	user := consoleSubject(t, d, consoleClient(), true)
	client := ops.Scope(user.login(t).Session)
	primary := postgres.New(d.a)
	_, err := primary.ChangeExecution(ctx, startExecution())
	requireOK(t, err)
	interleaved := postgres.New(monitorConcurrent{d.b, func() {
		monitorLock(t, user)
		_, err = primary.ChangeExecution(ctx, stopExecution())
		requireOK(t, err)
	}})
	prior, err := interleaved.ReadMonitor(ctx, who, 0)
	requireOK(t, err)
	current, err := primary.ReadMonitor(ctx, who, 0)
	requireOK(t, err)
	if len(prior.Active) != 0 || len(prior.Locks) != 0 || len(current.Active) != 2 || len(current.Locks) != 1 ||
		current.Active[0].Code != "LOGIN_LOCK" || current.Active[1].Code != "HALTED" {
		t.Fatal("mixed snapshots", prior, current)
	}
	deny := func(s ops.Operator) {
		t.Helper()
		data, err := primary.ReadMonitor(ctx, s, 0)
		opsWant(t, err, "FORBIDDEN")
		if data.Entity != "" || data.Active != nil || data.Locks != nil {
			t.Fatal("denied read returned data")
		}
	}
	deny(client)
	low := monitorSubject()
	low.Principal, low.Grants = "risk", []string{"OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "OPS_CONTEXT", "RISK_READ"}
	limited := consoleSubject(t, d, low, true)
	plain := ops.Scope(limited.login(t).Session)
	deny(plain)
	plain.Grants = who.Grants
	deny(plain)
	missing := who
	missing.Entity = "neighbor"
	deny(missing)
	requireOK(t, reader.update(t, postgres.IdentityChange{Profile: reader.user, Expected: 1, Enabled: true}))
	deny(who)
	who.Revision = 2
	_, err = primary.ReadMonitor(ctx, who, 0)
	requireOK(t, err)
	monitorLock(t, reader)
	deny(who)
	requireOK(t, reader.update(t, postgres.IdentityChange{Profile: reader.user, Expected: 2, Unlock: true, Enabled: false}))
	who.Revision = 3
	deny(who)
}

func TestMonitorDeposit(t *testing.T) {
	ctx := t.Context()
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	reader := consoleSubject(t, d, monitorSubject(), true)
	who := ops.Scope(reader.login(t).Session)
	store := postgres.New(d.b)
	_, err := store.ChangeExecution(ctx, startExecution())
	requireOK(t, err)
	cashAccounts(t, d, "client", "USD")
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, depositPolicy())).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, grant("BTC"))).check(t, nil, false)
	check := func(want string) {
		t.Helper()
		frame, err := store.ReadMonitor(ctx, who, 0)
		requireOK(t, err)
		if (want == "" && len(frame.Active) != 0) || (want != "" && (len(frame.Active) != 1 || frame.Active[0].Code != want)) {
			t.Fatal("incorrect net deposit limit", want, frame.Active)
		}
	}
	check("")
	p := receiptProof(t, "verified", "USD", "25")
	p.Kind, p.Counter = funding.Deposit, "margin"
	cash := apply(ctx, d.a, registerCash(p)).check(t, nil, false)
	apply(ctx, d.a, charge(admission(t, "client", "deposit", "BTC", "100"))).check(t, nil, false)
	check("NEAR_LIMIT")
	freeze := funding.Freeze{Entity: "issuer", Institution: "client", Operation: "lock", Actor: "finance", EvidenceID: cash, Delta: units(t, "0.01")}
	apply(ctx, d.a, collateralLock(freeze)).check(t, nil, false)
	check("DOWNGRADE_GAP")
	freeze.Operation, freeze.Delta = "unfreeze", freeze.Delta.Neg()
	apply(ctx, d.a, collateralLock(freeze)).check(t, nil, false)
	check("NEAR_LIMIT")
	reversal := funding.Correction{Entity: "issuer", Institution: "client", Operation: "correction", Actor: "lead", EvidenceID: cash, Reason: "RETURNED"}
	apply(ctx, d.a, cashCorrection(reversal)).check(t, nil, false)
	check("DOWNGRADE_GAP")
}

func TestMonitorOverflow(t *testing.T) {
	ctx := t.Context()
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	reader := consoleSubject(t, d, monitorSubject(), true)
	who := ops.Scope(reader.login(t).Session)
	store := postgres.New(d.b)
	// Historical volume only. The event lifecycle itself uses login and
	// unlock operations in TestMonitorFacts.
	const history = `INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome)
 SELECT 'issuer','volume','platform','127.0.0.1','historical',1,'LOGIN','','','LOCKED' FROM generate_series(1,$1::int)`
	execute(t, d.a, history, 500)
	frame, err := store.ReadMonitor(ctx, who, 0)
	requireOK(t, err)
	if len(frame.Locks) != 500 || len(frame.Active) != 1 || frame.Active[0].Code != "HALTED" {
		t.Fatal("complete batch, no live locks and no execution writer expected")
	}
	seen := map[string]bool{}
	for _, e := range frame.Locks {
		if seen[e.Reference] {
			t.Fatal("merged distinct lock events")
		}
		seen[e.Reference] = true
	}
	execute(t, d.a, history, 1)
	frame, err = store.ReadMonitor(ctx, who, 0)
	if !errors.Is(err, postgres.ErrInvalid) || frame.Entity != "" || frame.Active != nil || frame.Locks != nil {
		t.Fatal("published an incomplete frame", err)
	}
}
