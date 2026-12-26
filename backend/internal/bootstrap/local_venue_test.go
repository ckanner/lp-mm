//go:build simulation

package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const orderTrigger = `{"ClientOrderID":"demo-only"}`

// Public test vector for issuer, BTC/USDT and demo-only (first 17 SHA-256 bytes).
const expectedVenueClientID = "H-fdc53ef863c3cbfe1fb29b7721baae3b1c"

func venueOrder() venue.Order {
	return venue.Order{Key: venue.Key{Venue: "alpha", Account: "demo", Pair: "BTC/USDT", ClientID: expectedVenueClientID}, Side: venue.Buy, Quantity: fixed("0.05"), Limit: fixed("70000")}
}

// The store double supplies only the primary facts. Keep the real sender,
// gate, order and fill readers, and the per-transaction service boundaries.
type venueStoreTrace struct {
	*seedTrace
	control              hedge.Control
	dueList              []postgres.RiskWake
	receipt              orders.Receipt
	position             risk.Position
	plan                 postgres.HedgeResult
	permit               hedge.Permit
	current              postgres.ExternalSnapshot
	imported             postgres.Result
	evidence             venue.Evidence
	fill                 venue.Fill
	balances             books.BalancePage
	fail                 string
	history              []string
	inTx                 bool
	looked, locked, read bool
}

func (s *venueStoreTrace) hit(step string, inTx bool) error {
	s.t.Helper()
	if s.inTx != inTx {
		s.t.Fatalf("%s transaction boundary", step)
	}
	s.history = append(s.history, step)
	if step == s.fail {
		return errStep
	}
	return nil
}
func (s *venueStoreTrace) change(ctx context.Context, run func(context.Context, localFacts) error) error {
	if s.inTx {
		s.t.Fatal("nested transaction")
	}
	s.inTx = true
	s.looked, s.locked, s.read = false, false, false
	err := run(ctx, s)
	s.inTx = false
	if err == nil && s.fail == "commit" {
		return postgres.ErrCommitUnknown
	}
	return err
}
func (s *venueStoreTrace) DueRisk(_ context.Context, entity string, desk risk.Desk, through time.Time, after postgres.RiskWake, limit int32) ([]postgres.RiskWake, error) {
	if entity != "issuer" || desk != risk.TradingDesk || through.IsZero() || after != (postgres.RiskWake{}) || limit != 2 {
		s.t.Fatal("sweep failed to exclude a second instrument")
	}
	return s.dueList, s.hit("due", false)
}
func (s *venueStoreTrace) LookupOrder(_ context.Context, scope orders.Scope, clientID string) (orders.Receipt, error) {
	expected := orders.Scope{Entity: "issuer", Actor: "local-venue", Institution: "client", Subject: "client", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true}
	if clientID != "demo-only" || !scope.Valid() || !reflect.DeepEqual(scope, expected) {
		s.t.Fatal("customer receipt outside authorized scope")
	}
	s.looked = true
	if s.fail == "missing" {
		return orders.Receipt{}, orders.ErrMissing
	}
	return s.receipt, s.hit("receipt", true)
}
func (s *venueStoreTrace) LockPosition(_ context.Context, k risk.Key) (risk.Position, error) {
	if k != (risk.Key{Entity: "issuer", Instrument: "BTC/USDT"}) {
		s.t.Fatal("foreign position")
	}
	s.locked = true
	return s.position, s.hit("lock", true)
}
func (s *venueStoreTrace) verifyRequest(r postgres.HedgeRequest) {
	s.t.Helper()
	if r.Intent.Trigger != "demo-only" || r.Intent.Key != s.position.Key || r.Intent.ClientID() != expectedVenueClientID || r.Risk.USDPerBase.Short != fixed("70007") ||
		r.Risk.USDPerBase.Long != fixed("69983.001") || r.Risk.USDPerQuote != fixed("1.0001") || r.Risk.Ask != fixed("70000") || r.Risk.Bid != fixed("69990") || !r.Risk.VenueAvailable ||
		!r.Risk.Config.Approved() || r.Marks["BTC/USDT"] != r.Risk.USDPerBase || len(r.Routes) != 1 {
		s.t.Fatal("unapproved risk inputs")
	}
	x := r.Routes[0]
	if !x.Valid(r.Intent.Key) || x.Venue != "alpha" || x.Account != "demo" || x.Inventory != "inventory" || x.Expense != "expense" || x.Trading != "desk" ||
		x.Session != 42 || x.Revision != 1 || !x.Enabled || !x.AuthoritativeHistory || x.MaxAge != time.Minute || x.FeeBasis != "QUOTE" || x.FeeRate.Sign() != 0 ||
		x.Now().Before(x.Starts) || !x.Now().Before(x.Ends) || !x.Rules.Accepts(venueOrder()) {
		s.t.Fatal("unapproved venue route")
	}
}
func (s *venueStoreTrace) ReserveHedge(_ context.Context, r postgres.HedgeRequest) (postgres.HedgeResult, error) {
	if !s.looked || !s.locked {
		s.t.Fatal("unlocked position")
	}
	s.verifyRequest(r)
	return s.plan, s.hit("reserve", true)
}
func (s *venueStoreTrace) acquire(_ context.Context, r postgres.HedgeRequest) (hedge.Permit, error) {
	s.verifyRequest(r)
	return s.permit, s.hit("acquire", false)
}
func (s *venueStoreTrace) check(_ context.Context, c hedge.Control, node string, p hedge.Permit) error {
	if c != s.control || node != "executor-1" || p.Intent != s.permit.Intent {
		s.t.Fatal("unfenced generation")
	}
	if p.OrderID == 0 {
		return s.hit("admit", false)
	}
	if p != s.permit {
		s.t.Fatal("changed permit")
	}
	return s.hit("write", false)
}
func (s *venueStoreTrace) ExternalReview(_ context.Context, entity, external string) (postgres.ExternalSnapshot, error) {
	if entity != "issuer" || external != "H-23" {
		s.t.Fatal("wrong order")
	}
	s.read = true
	current := s.current
	current.AsOf = time.Now().UTC()
	return current, s.hit("snapshot", true)
}
func (s *venueStoreTrace) VerifyExternal(_ context.Context, entity, actor, external, proof string, e venue.Evidence, fills []venue.Fill) (postgres.Result, error) {
	if !s.read || entity != "issuer" || actor != "local-venue" || external != "H-23" || proof != "verified-partial" || e.Order != venueOrder() ||
		e.OrderID != "sim-39-1" || e.State != venue.Partial || e.Filled != fixed("0.02") || len(fills) != 1 ||
		fills[0] != (venue.Fill{Key: e.Order.Key, OrderID: e.OrderID, TradeID: "sim-39-1-1", Quantity: fixed("0.02"), Price: fixed("70000"), At: e.At, FeeAsset: "USDT"}) {
		s.t.Fatal("unbound external proof")
	}
	s.evidence, s.fill = e, fills[0]
	return s.imported, s.hit("import", true)
}
func (s *venueStoreTrace) ReadBalances(_ context.Context, op ops.Operator, q books.BalanceQuery) (books.BalancePage, error) {
	if !s.read || !op.Valid() || !op.EntityWide() || op.Entity != "issuer" || op.Actor != "local-venue" || op.Role != "ops-reader" || !slices.Equal(op.Grants, []string{"BALANCE_READ"}) ||
		q != (books.BalanceQuery{Tab: "balances", Category: "VENUE"}) {
		s.t.Fatal("unexpected ledger scope")
	}
	return s.balances, s.hit("balances", true)
}

func venueFixture(t *testing.T) (*localSites, *venueStoreTrace) {
	t.Helper()
	seed := &seedTrace{t: t}
	r := demoSites(t, seed)
	r.peer = &materialPeer{venue: newVenuePeer(), run: strings.Repeat("c", 64)}
	r.inputs = r.snapshot(42)
	at := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
	i := hedge.Intent{Key: risk.Key{Entity: "issuer", Instrument: "BTC/USDT"}, Trigger: "demo-only"}
	s := &venueStoreTrace{seedTrace: seed, control: hedge.Control{Entity: "issuer", ID: "initialize", Writer: r.writer, Revision: 1, ChangedAt: at.Add(-time.Second)},
		dueList:  []postgres.RiskWake{{Key: i.Key, At: at}},
		receipt:  orders.Receipt{ClientOrderID: "demo-only", OrderID: "O11", FillID: "F17", Pair: symbol, Side: "BUY", Quantity: "0.05", Price: "70070", Amount: "3503.5", FilledAt: at},
		position: risk.Position{Key: i.Key, Revision: 1, Net: fixed("0.05").Neg(), Lots: []risk.Lot{{EventID: 17, Quantity: fixed("0.05"), OpenedAt: at, DueAt: at}}},
		plan:     postgres.HedgeResult{Result: postgres.Result{ID: 13}, Decision: risk.Decision{Sendable: fixed("0.05")}},
		permit:   hedge.Permit{Intent: i, Order: venueOrder(), OrderID: 23, ControlID: 7, RouteRevision: 1, Claimed: at.Add(time.Millisecond), Deadline: at.Add(time.Minute)},
		current: postgres.ExternalSnapshot{OrderID: "H-23", ClientID: expectedVenueClientID, Venue: "alpha", Account: "demo", Instrument: symbol, Side: "BUY", Quantity: "0.05", LimitPrice: "70000",
			Version: 1, State: "SENDING", Pending: "0.05", Filled: "0", Holds: []hedge.Usage{{Asset: "USDT", Held: fixed("3500")}}},
		imported: postgres.Result{ID: 29},
		balances: books.BalancePage{Entity: "issuer", Tab: "balances", Items: []books.Balance{
			{Category: "VENUE", Venue: "alpha", LedgerKey: "another", Currency: "BTC", Amount: "0"},
			{Category: "VENUE", Venue: "alpha", LedgerKey: "inventory", Currency: "USDT", Amount: "198600"},
			{Category: "VENUE", Venue: "alpha", LedgerKey: "inventory", Currency: "BTC", Amount: "2.02"},
		}},
	}
	r.source = s
	r.syncSource = &handoffSource{c: s.control}
	v := r.peer.venue
	v.gate = hedge.NewGate(issuer, worker, r.writer)
	t.Cleanup(v.gate.Revoke)
	checkLocal(t, v.gate.Sync(t.Context(), r.syncSource))
	v.acquire, v.check = s.acquire, s.check
	checkLocal(t, r.publish(t.Context(), at))
	return r, s
}
func (s *venueStoreTrace) reviewed() {
	f := s.fill
	f.FeeAsset = ""
	s.current.Version = 2
	s.current.Filled, s.current.Pending, s.current.State = "0.02", "0.03", "PARTIAL"
	s.current.Fills = []venue.Fill{f}
	s.current.Holds = []hedge.Usage{{Asset: "USDT", Held: fixed("2100"), Spent: fixed("1400")}}
	s.current.FillProof = map[string]string{f.TradeID: "verified-partial"}
	s.current.LastReportAt = time.Now().UTC().Truncate(time.Microsecond)
}

func venueEnvelope(r *localSites, purpose, document string) materialNote {
	return materialNote{Run: r.peer.run, Sequence: 1, Entity: "issuer", IssuedMS: time.Now().UnixMilli(), Purpose: purpose, Document: document}
}
func venueAnswer(t *testing.T, r *localSites, purpose, doc, prefix string) string {
	t.Helper()
	got, err := r.acceptMaterial(t.Context(), venueEnvelope(r, purpose, doc))
	checkLocal(t, err)
	suffix, ok := strings.CutPrefix(got, prefix)
	if !ok || strings.HasSuffix(prefix, " ") != (suffix != "") {
		t.Fatalf("%s expected %q got %q", purpose, prefix, got)
	}
	return suffix
}

func TestVenueRoles(t *testing.T) {
	key, statement, _ := exampleNote(t)
	run := fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/venue/v1\n"), key...)))
	for _, binding := range []string{run, statement.Run, policyCommitment(key)} {
		r := demoSites(t, &seedTrace{t: t})
		c := &scriptedMaterial{in: bytes.NewReader(key)}
		r.peer = &materialPeer{Conn: c, run: binding}
		defer r.peer.release()
		users, want := profiles(), profiles()
		size := len(r.directory)
		checkLocal(t, r.materialSetup(t.Context(), users))
		if binding != run {
			if r.peer.venue != nil || slices.Contains(users[4].Grants, "EXTERNAL_REVIEW") {
				t.Fatal("other role enrolled as venue")
			}
			venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "DENIED")
			continue
		}
		want[4].TradingLead = false
		want[4].Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "EXTERNAL_READ", "EXTERNAL_REVIEW", "AUDIT_READ"}
		if !reflect.DeepEqual(users, want) || !users[4].Valid() || r.peer.venue == nil || r.peer.policy != nil || len(r.directory) != size {
			t.Fatal("venue authority leaked or enlarged")
		}
		statement.Run = run
		venueAnswer(t, r, statement.Purpose, statement.Document, "DENIED")
		venueAnswer(t, r, "RESUME_PROOF", "{}", "DENIED")
		r.syncSource = localControl{err: errStep}
		if err := r.run(t.Context(), nil); err != errStep || r.peer.venue.gate == nil || r.peer.venue.acquire == nil || r.peer.venue.check == nil {
			t.Fatal("heartbeat and venue not wired together")
		}
	}
}

func TestVenueRehearsal(t *testing.T) {
	r, s := venueFixture(t)
	v := r.peer.venue
	sending := venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "SENDING ")
	var order sendingNote
	checkLocal(t, json.Unmarshal([]byte(sending), &order))
	stats := simvenue.Stats{Sends: 1, Writes: 1, Lookups: 1}
	want := sendingNote{ClientOrderID: "demo-only", OrderID: "O11", FillID: "F17", FilledUS: s.receipt.FilledAt.UnixMicro(), ExternalID: "H-23", ClientID: expectedVenueClientID, Venue: "alpha", Account: "demo",
		Pair: "BTC/USDT", Side: "BUY", Quantity: "0.05", Limit: "70000", Version: 1, State: "SENDING", Pending: "0.05", ClaimedUS: s.permit.Claimed.UnixMicro(), WriteUS: order.WriteUS, EmptyUS: order.WriteUS + 6000, Stats: stats}
	if order != want || order.WriteUS < order.ClaimedUS || order.EmptyUS > time.Now().UnixMicro() || sending != textJSON(t, want) ||
		!slices.Equal(s.history, []string{"due", "receipt", "lock", "reserve", "admit", "acquire", "write", "snapshot"}) || v.sim.Stats() != stats {
		t.Fatal("missing claim, write or empty original-ID lookup", order, s.history)
	}
	venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "DENIED")
	venueAnswer(t, r, "VENUE_PROOF", sending, "DENIED")
	venueAnswer(t, r, "VENUE_LOOKUP", strings.Replace(sending, "H-23", "H-33", 1), "DENIED")
	for range 2 {
		checkLocal(t, r.publish(t.Context(), time.Now()))
		checkLocal(t, v.gate.Sync(t.Context(), r.syncSource))
	}
	if len(s.stocks) != 2 || len(s.books) != 3 || r.syncSource.(*handoffSource).reads != 3 || v.sim.Stats() != stats {
		t.Fatal("pending claim changed by scheduler")
	}
	found := venueAnswer(t, r, "VENUE_LOOKUP", sending, "FOUND ")
	stats.Lookups, stats.FillQueries = 2, 1
	at := order.WriteUS + 2000
	expect := foundNote{Sending: order, Proof: "verified-partial", Remote: "sim-39-1", Status: "PARTIAL", Filled: "0.02", AtUS: at, TradeID: "sim-39-1-1",
		Quantity: "0.02", Price: "70000", Fee: "0", FeeAsset: "USDT", TradeUS: at, LookupUS: order.EmptyUS + 1000, FillsUS: order.EmptyUS + 2000, Stats: stats}
	if found != textJSON(t, expect) || expect.FillsUS > time.Now().UnixMicro() || s.evidence.OrderID != "" || v.sim.Stats() != stats {
		t.Fatal("incomplete or pre-applied observation", found)
	}
	venueAnswer(t, r, "VENUE_LOOKUP", sending, "DENIED")
	for _, bad := range [][2]string{{"sim-39-1-1", "another"}, {"H-23", "H-24"}, {"sim-39-1", "wrong"}, {"0.02", "0.05"}, {`"Version":1`, `"Version":2`}, {"verified-partial", "another"}} {
		venueAnswer(t, r, "VENUE_PROOF", strings.Replace(found, bad[0], bad[1], 1), "DENIED")
	}
	venueAnswer(t, r, "VENUE_PROOF", found, "VERIFIED")
	venueAnswer(t, r, "VENUE_PROOF", found, "DENIED")
	venueAnswer(t, r, "VENUE_CHECK", found, "DENIED")
	if s.current.State != "SENDING" || s.fill.At.UnixMicro() != at || len(s.stocks) != 2 || !v.stock.frozen || v.sim.Stats() != stats {
		t.Fatal("material writer crossed review boundary")
	}
	s.reviewed()
	checkLocal(t, r.publish(t.Context(), time.Now()))
	if len(s.stocks) != 2 {
		t.Fatal("premature stock observation")
	}
	venueAnswer(t, r, "VENUE_CHECK", found, "CHECKED")
	venueAnswer(t, r, "", found, "DENIED")
	venueAnswer(t, r, "VENUE_CHECK", found, "DENIED")
	checkLocal(t, r.publish(t.Context(), time.Now()))
	if v.sim.Stats() != stats || !slices.Equal(s.expected, []int64{0, 0, 1, 1, 2, 2}) || r.version != 5 || v.stock.revision != 3 || v.stock.frozen {
		t.Fatal("resend, stock conflict or duplicate observation")
	}
	for i, row := range s.stocks[2:] {
		if row.Asset != []string{"BTC", "USDT"}[i%2] || row.Available.String() != []string{"2.02", "198600"}[i%2] ||
			row.Observed.Before(s.current.LastReportAt) || row.Expires.Sub(row.Observed) != time.Minute {
			t.Fatal("stale or twice-deducted wallet", row)
		}
	}
	if !slices.Equal(s.history[8:], []string{"snapshot", "import", "snapshot", "snapshot", "balances"}) {
		t.Fatal("duplicate proof, release, or no ledger check", s.history)
	}
}

func TestVenueReplyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	v := newVenuePeer()
	if _, err := v.reply(ctx, time.Now().Add(time.Minute), "x", "y", nil); !errors.Is(err, context.Canceled) || v.next != "VENUE_DISPATCH" {
		t.Fatal("future event published")
	}
}

// Cross-check the store double's expected decision with the actual risk,
// route-selection and manual-review domain operations. No Query is applied.
func TestVenuePlanAssessment(t *testing.T) {
	r, s, document := venueFound(t)
	req := r.venueRequest()
	at := s.receipt.FilledAt
	p, err := (risk.Position{Key: req.Intent.Key}).Apply(17, risk.Movement{Quantity: fixed("0.05").Neg(), Value: fixed("3503.5"), At: at})
	checkLocal(t, err)
	in := req.Risk
	in.At, in.Position = at.Add(time.Millisecond), p
	d, err := risk.Decide(in)
	checkLocal(t, err)
	b := s.books[0]
	b.PolicyRevision, b.ValidUntil = 1, at.Add(time.Minute)
	offer := hedge.Offer{Route: req.Routes[0], Book: b, Balances: []venue.Balance{
		{Asset: "BTC", Available: fixed("2")}, {Asset: "USDT", Available: fixed("200000")},
	}, StockUntil: b.ValidUntil}
	plan, err := hedge.Pick(req.Intent, d, in.Config.Minimum, []hedge.Offer{offer})
	checkLocal(t, err)
	if d.Sendable != s.plan.Decision.Sendable || plan.Order != s.permit.Order || !hedge.Recheck(plan, d, in.Config.Minimum, offer) ||
		!slices.Equal(plan.Charges(plan.Order.Quantity, plan.FeeCap), []hedge.Charge{{Asset: "USDT", Amount: fixed("3500")}}) {
		t.Fatal("locked risk or route selection differs from the simulated claim")
	}
	offer.Enabled = false
	if hedge.Recheck(plan, d, in.Config.Minimum, offer) {
		t.Fatal("disabled venue still eligible")
	}
	venueAnswer(t, r, "VENUE_PROOF", document, "VERIFIED")
	report := hedge.Report{Intent: req.Intent, Channel: hedge.Manual, Actor: "finance", Reference: "verified-partial", Evidence: s.evidence, Fills: []venue.Fill{s.fill}}
	if unauthorized := hedge.Assess(plan, hedge.Prior{}, report); unauthorized.Outcome != hedge.Alert || len(unauthorized.Fresh) != 0 {
		t.Fatal("proof alone was sufficient to apply the trade")
	}
	report.Authorized = true
	checked := hedge.Assess(plan, hedge.Prior{}, report)
	if checked.Outcome != hedge.Applied || checked.State != venue.Partial || checked.Filled != fixed("0.02") || len(checked.Fresh) != 1 ||
		!slices.Equal(checked.Usage, []hedge.Usage{{Asset: "USDT", Held: fixed("2100"), Spent: fixed("1400")}}) {
		t.Fatal("manual review did not preserve the pending principal")
	}
}

func TestVenueSignedReplay(t *testing.T) {
	r, s := venueFixture(t)
	key, _, _ := exampleNote(t)
	now := time.Now()
	r.peer.run = venueCommitment(key)
	n := venueEnvelope(r, "VENUE_DISPATCH", orderTrigger)
	n.IssuedMS = now.UnixMilli()
	frame := func(n materialNote) string { return sealFrame(key, textJSON(t, n)) + "\n" }
	first := frame(n)
	n.Sequence++
	conn := &scriptedMaterial{in: bytes.NewReader([]byte(first + first + frame(n)))}
	r.peer.Conn, r.peer.key = conn, key
	defer r.peer.release()
	err := r.peer.serve(t.Context(), r.acceptMaterial, func() time.Time { return now })
	rows := strings.Split(conn.out.String(), "\n")
	if !errors.Is(err, errIsolation) || len(rows) != 4 || !strings.HasPrefix(rows[0], "SENDING ") || rows[1] != "DENIED" || rows[2] != "DENIED" ||
		len(s.history) != 8 || r.peer.venue.sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 1}) {
		t.Fatal("repeated descriptor frame changed execution state")
	}
}
