package bootstrap

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestVenueScope(t *testing.T) {
	r, s := venueFixture(t)
	now := time.Now()
	base := venueEnvelope(r, "VENUE_DISPATCH", orderTrigger)
	for i, change := range []func(*materialNote){
		func(n *materialNote) { n.Entity = "other" },
		func(n *materialNote) { n.Run = "other" },
		func(n *materialNote) { n.Document += " " },
		func(n *materialNote) { n.Purpose = "SETTLEMENT_PAIR" },
		func(n *materialNote) { n.IssuedMS = now.Add(time.Second).UnixMilli() },
		func(n *materialNote) { n.IssuedMS = time.UnixMicro(r.approval.FromUS).Add(-time.Second).UnixMilli() },
	} {
		n := base
		change(&n)
		got, err := r.acceptVenue(t.Context(), n, now)
		if err != nil || got != "DENIED" {
			t.Fatal("scope passed", i)
		}
	}
	if got, err := r.acceptVenue(t.Context(), base, time.UnixMicro(r.approval.UntilUS)); err != nil || got != "DENIED" {
		t.Fatal("accepted expired approval")
	}
	if len(s.history) != 0 {
		t.Fatal("invalid documents reached storage")
	}
}

func TestVenueCustomerBinding(t *testing.T) {
	for i, change := range []func(*venueStoreTrace){
		func(s *venueStoreTrace) { s.dueList = nil },
		func(s *venueStoreTrace) { s.dueList = append(s.dueList, s.dueList[0]) },
		func(s *venueStoreTrace) { s.dueList[0].Instrument = "ETH/USDT" },
		func(s *venueStoreTrace) { s.dueList[0].At = s.dueList[0].At.Add(time.Microsecond) },
		func(s *venueStoreTrace) { s.receipt.ClientOrderID = "different" },
		func(s *venueStoreTrace) { s.receipt.Pair = "ETH/USDT" },
		func(s *venueStoreTrace) { s.receipt.Side = "SELL" },
		func(s *venueStoreTrace) { s.receipt.Quantity = "0.06" },
		func(s *venueStoreTrace) { s.receipt.Price = "70000" },
		func(s *venueStoreTrace) { s.receipt.Amount = "3500" },
		func(s *venueStoreTrace) { s.position.Revision++ },
		func(s *venueStoreTrace) { s.position.Net = fixed("0.05") },
		func(s *venueStoreTrace) { s.position.Lots = append(s.position.Lots, s.position.Lots[0]) },
		func(s *venueStoreTrace) { s.position.Lots[0].EventID++ },
		func(s *venueStoreTrace) { s.position.Lots[0].OpenedAt = s.receipt.FilledAt.Add(time.Second) },
		func(s *venueStoreTrace) { s.position.Lots[0].Quantity = fixed("0.04") },
		func(s *venueStoreTrace) { s.fail = "missing" },
	} {
		r, s := venueFixture(t)
		change(s)
		venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "DENIED")
		if i < 3 && !slices.Equal(s.history, []string{"due"}) {
			t.Fatal("foreign wake reached receipt lookup", i)
		}
		if slices.Contains(s.history, "reserve") || r.peer.venue.stock.frozen || r.peer.venue.sim != nil {
			t.Fatal("wrong customer lot reserved", i)
		}
	}
	r, s := venueFixture(t)
	n := venueEnvelope(r, "VENUE_DISPATCH", orderTrigger)
	n.IssuedMS = s.receipt.FilledAt.UnixMilli() - 1
	if got, err := r.acceptMaterial(t.Context(), n); err != nil || got != "DENIED" {
		t.Fatal("request predates fill")
	}
}

func TestVenueDispatchFailures(t *testing.T) {
	for _, step := range []string{"due", "receipt", "lock", "reserve", "commit", "plan", "replay", "size", "halt", "admit", "acquire", "write", "snapshot", "unknown", "denomination"} {
		r, s := venueFixture(t)
		v := r.peer.venue
		s.fail = step
		switch step {
		case "replay":
			s.plan.Replay = true
		case "size":
			s.plan.Decision.Sendable = fixed("0.04")
		case "plan":
			s.plan.ID = 0
		case "halt":
			v.gate.Revoke()
		case "unknown":
			s.current.State = "UNKNOWN"
		case "denomination":
			s.permit.Order.Limit = fixed("70001")
		}
		got, err := r.acceptMaterial(t.Context(), venueEnvelope(r, "VENUE_DISPATCH", orderTrigger))
		if got != "" || err == nil {
			t.Fatal("failed dispatch acknowledged", step)
		}
		if step == "snapshot" || step == "unknown" {
			if v.sim == nil || v.sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 1}) {
				t.Fatal("lost pending status")
			}
			venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "DENIED")
		} else if v.sim != nil {
			t.Fatal("failed dispatch sent", step)
		}
	}
}

func TestVenueSingleWrite(t *testing.T) {
	for _, change := range []func(*venue.Order){
		func(o *venue.Order) { o.Key.ClientID = "alien" },
		func(o *venue.Order) { o.Key.Account = "alternate" },
		func(o *venue.Order) { o.Key.Venue = "different" },
		func(o *venue.Order) { o.Side = venue.Sell },
		func(o *venue.Order) { o.Quantity = fixed("0.1") },
		func(o *venue.Order) { o.Limit = fixed("70001") },
	} {
		o := venueOrder()
		change(&o)
		wire := newLocalWire()
		if _, err := wire.SendOnce(t.Context(), o); !errors.Is(err, venue.ErrInvalid) || wire.sim != nil {
			t.Fatal("accepted out-of-scope permit")
		}
	}
	wire := newLocalWire()
	broken := newLocalWire()
	broken.cfg.Book.Bids = nil
	if _, err := broken.SendOnce(t.Context(), venueOrder()); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("malformed depth accepted")
	}
	if _, err := wire.SendOnce(t.Context(), venueOrder()); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("expected disconnect")
	}
	if _, err := wire.SendOnce(t.Context(), venueOrder()); !errors.Is(err, venue.ErrDuplicate) || wire.sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1}) {
		t.Fatal("resend")
	}
}

func TestVenueTrace(t *testing.T) {
	for _, fault := range []string{"visible", "lookup", "price", "extra", "remapped"} {
		r, s := venueFixture(t)
		wire := newLocalWire()
		switch fault {
		case "visible":
			wire.cfg.EmptyLookups = 0
		case "price":
			wire.cfg.Book.Asks[0].Price = fixed("69999")
		case "remapped":
			wire.cfg.Seed = 40
		}
		if _, err := wire.SendOnce(t.Context(), s.permit.Order); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("expected disconnect")
		}
		v := r.peer.venue
		v.order, v.sim, v.route = s.permit.Order, wire.sim, r.venueRequest().Routes[0].Route
		_, err := v.firstLookup(t.Context(), s, s.permit)
		if fault == "visible" {
			if err == nil {
				t.Fatal("initial lookup did not miss")
			}
			continue
		}
		checkLocal(t, err)
		rows := wire.sim.Trace()
		for _, edit := range []func([]simvenue.Event){
			func(e []simvenue.Event) { e[7].Key.Account = "other" },
			func(e []simvenue.Event) { e[3].At = e[2].At },
			func(e []simvenue.Event) { e[5].Kind = "RETRY" },
		} {
			modified := slices.Clone(rows)
			edit(modified)
			if venueTrace(modified, v.order.Key, false) {
				t.Fatal("invalid trace")
			}
		}
		switch fault {
		case "lookup":
			v.route.AuthoritativeHistory = false
		case "extra":
			_, err := v.sim.Lookup(t.Context(), v.order.Key)
			checkLocal(t, err)
		}
		if got, e := v.lookup(t.Context()); e == nil || got != "" || v.report.OrderID != "" {
			t.Fatal("unexpected evidence", fault)
		}
	}
}

func venueFound(t *testing.T) (*localSites, *venueStoreTrace, string) {
	t.Helper()
	r, s := venueFixture(t)
	sending := venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "SENDING ")
	found := venueAnswer(t, r, "VENUE_LOOKUP", sending, "FOUND ")
	return r, s, found
}

func TestVenueVerify(t *testing.T) {
	r, s, doc := venueFound(t)
	v := r.peer.venue
	n := venueEnvelope(r, "VENUE_PROOF", doc)
	n.IssuedMS = v.afterMS - 1
	if got, err := r.acceptMaterial(t.Context(), n); err != nil || got != "DENIED" {
		t.Fatal("import predates observation")
	}
	initial := s.current
	for _, edit := range []func(*postgres.ExternalSnapshot){
		func(x *postgres.ExternalSnapshot) { x.OrderID = "H-47" },
		func(x *postgres.ExternalSnapshot) { x.ClientID = "another" },
		func(x *postgres.ExternalSnapshot) { x.Account = "other" },
		func(x *postgres.ExternalSnapshot) { x.Venue = "other" },
		func(x *postgres.ExternalSnapshot) { x.Instrument = "ETH/USDT" },
		func(x *postgres.ExternalSnapshot) { x.Side = "SELL" },
		func(x *postgres.ExternalSnapshot) { x.LimitPrice = "70001" },
		func(x *postgres.ExternalSnapshot) { x.Quantity = "0.06" },
		func(x *postgres.ExternalSnapshot) { x.Version++ },
		func(x *postgres.ExternalSnapshot) { x.Review = true },
		func(x *postgres.ExternalSnapshot) { x.Proof = "old" },
		func(x *postgres.ExternalSnapshot) { x.Filled = "0.02" },
		func(x *postgres.ExternalSnapshot) { x.Pending = "0.04" },
		func(x *postgres.ExternalSnapshot) { x.Holds = nil },
		func(x *postgres.ExternalSnapshot) { x.Holds = []hedge.Usage{{Asset: "USDT", Held: fixed("3400")}} },
		func(x *postgres.ExternalSnapshot) { x.Fills = []venue.Fill{v.fill} },
		func(x *postgres.ExternalSnapshot) { x.VerifiedAt = time.Now() },
		func(x *postgres.ExternalSnapshot) { x.LastReportAt = time.Now() },
	} {
		s.current = initial
		edit(&s.current)
		venueAnswer(t, r, "VENUE_PROOF", doc, "DENIED")
	}
	if s.evidence.OrderID != "" {
		t.Fatal("superseded evidence imported")
	}
	for _, stage := range []string{"snapshot", "import", "commit", "replay", "missing-id"} {
		s.current = initial
		s.fail = stage
		s.imported = postgres.Result{ID: 5, Replay: stage == "replay"}
		if stage == "missing-id" {
			s.imported.ID = 0
		}
		if got, err := v.verify(t.Context(), s); err == nil || got != "" || v.next != "VENUE_PROOF" {
			t.Fatal("import failure ignored", stage)
		}
	}
}

func TestVenueInventory(t *testing.T) {
	r, s, doc := venueFound(t)
	v := r.peer.venue
	venueAnswer(t, r, "VENUE_PROOF", doc, "VERIFIED")
	s.reviewed()
	initial := s.current
	for _, edit := range []func(*postgres.ExternalSnapshot){
		func(x *postgres.ExternalSnapshot) { x.Version = 1 },
		func(x *postgres.ExternalSnapshot) { x.State = "CANCELED" },
		func(x *postgres.ExternalSnapshot) { x.Filled = "0.01" },
		func(x *postgres.ExternalSnapshot) { x.Pending = "0" },
		func(x *postgres.ExternalSnapshot) { x.Holds = []hedge.Usage{{Asset: "USDT", Held: fixed("2100")}} },
		func(x *postgres.ExternalSnapshot) { x.Fills = nil },
		func(x *postgres.ExternalSnapshot) { x.Fills = []venue.Fill{v.fill} },
		func(x *postgres.ExternalSnapshot) { x.FillProof = map[string]string{v.fill.TradeID: "another"} },
		func(x *postgres.ExternalSnapshot) { x.LastReportAt = time.Now().Add(time.Minute) },
	} {
		s.current = initial
		edit(&s.current)
		venueAnswer(t, r, "VENUE_CHECK", doc, "DENIED")
	}
	if len(s.stocks) != 2 || slices.Contains(s.history, "balances") {
		t.Fatal("unreviewed order changed stock")
	}
	s.current = initial
	page := s.balances
	for _, fault := range []string{"snapshot", "balances", "commit", "stock", "mismatch", "currency", "duplicate", "missing", "page", "time"} {
		s.fail = fault
		s.failAt = 0
		s.balances = page
		s.balances.Items = slices.Clone(page.Items)
		switch fault {
		case "stock":
			s.failAt = len(s.order) + 2
		case "mismatch":
			s.balances.Items[1].Amount = "196500"
		case "currency":
			s.balances.Items[1].Currency = "BTC"
		case "duplicate":
			s.balances.Items = append(s.balances.Items, page.Items[1])
		case "missing":
			s.balances.Items = s.balances.Items[:2]
		case "page":
			s.balances.NextCursor = "more"
		case "time":
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := v.confirm(ctx, s, time.Now().UnixMilli()); !errors.Is(err, context.Canceled) {
				t.Fatal("unobserved stock refreshed")
			}
			continue
		}
		got, err := v.confirm(t.Context(), s, time.Now().UnixMilli())
		if err == nil || got != "" || !v.stock.frozen || v.stock.reader != nil || v.stock.revision != 1 {
			t.Fatal("invalid balance accepted", fault)
		}
	}
	_, err := v.sim.Lookup(t.Context(), v.order.Key)
	checkLocal(t, err)
	if _, err = v.confirm(t.Context(), s, time.Now().UnixMilli()); err == nil {
		t.Fatal("extra lookup accepted")
	}
}

type badBalance struct{}

func (badBalance) Balances(context.Context) ([]venue.Balance, error) {
	return []venue.Balance{{Asset: "BTC", Available: fixed("2.02")}, {Asset: "USDT", Available: fixed("198600")}}, nil
}

func TestVenuePublisherFailure(t *testing.T) {
	r, s := venueFixture(t)
	v := r.peer.venue
	v.stock.reader = badBalance{}
	if err := r.publish(t.Context(), time.Now()); err != errIsolation || v.stock.revision != 1 || r.version != 1 || len(s.stocks) != 2 {
		t.Fatal("missing frozen balance silently refreshed")
	}
}

// Force the scheduler to overlap the transition. The freeze must join the
// in-flight observation and must never disable subsequent price updates.
type venuePublisher struct {
	*seedTrace
	started, release chan struct{}
}

func (p *venuePublisher) change(ctx context.Context, apply func(context.Context, localFacts) error) error {
	close(p.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.release:
		return apply(ctx, p.seedTrace)
	}
}

func TestVenuePublishingBarrier(t *testing.T) {
	r, s := venueFixture(t)
	v := r.peer.venue
	p := &venuePublisher{seedTrace: s.seedTrace, started: make(chan struct{}), release: make(chan struct{})}
	observed := make(chan error, 1)
	go func() { observed <- v.observe(t.Context(), p, time.Now()) }()
	<-p.started
	if v.stock.mu.TryLock() {
		v.stock.mu.Unlock()
		close(p.release)
		t.Fatal("publisher not serialized with claim")
	}
	frozen := make(chan struct{})
	go func() { v.stock.freeze(); close(frozen) }()
	close(p.release)
	checkLocal(t, <-observed)
	<-frozen
	checkLocal(t, r.publish(t.Context(), time.Now()))
	if v.stock.revision != 2 || len(s.books) != 2 || !slices.Equal(s.expected, []int64{0, 0, 1, 1}) {
		t.Fatal("lost in-flight revision or stale refresh")
	}
}

func TestVenueDeskInventory(t *testing.T) {
	r, s := venueFixture(t)
	v := r.peer.venue
	active := func() catalog.Observation { return r.snapshot("issuer").Observations["USDT"] }
	product := catalog.Version{Key: catalog.Key{Entity: "issuer", Institution: "client", Pair: symbol}, Revision: 1,
		Product: catalog.Product{Enabled: true, PrecisionSet: true, Spot: symbol, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
			Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}}
	original := r.snapshot("issuer")
	first := active()
	if !first.InventoryKnown || first.Inventory != fixed("200000") || first.At != s.receipt.FilledAt || first.Until != first.At.Add(time.Minute) {
		t.Fatal("initial stock window")
	}
	for _, at := range []time.Time{first.At.Add(-time.Microsecond), first.Until} {
		if _, err := product.Resolve(at, first); !errors.Is(err, catalog.ErrEvidence) {
			t.Fatal("expired or future inventory accepted")
		}
	}
	if _, err := product.Resolve(first.At, first); err != nil {
		t.Fatal(err)
	}
	s.fail = "missing"
	venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "DENIED")
	s.fail = ""
	if active() != first {
		t.Fatal("denied preflight refreshed stock")
	}
	sending := venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "SENDING ")
	blocked := r.snapshot("issuer")
	unknown := blocked.Observations["USDT"]
	if unknown.InventoryKnown || unknown.Inventory.Sign() != 0 {
		t.Fatal("stale USDT exposed during review")
	}
	if _, err := product.Resolve(time.Now(), unknown); !errors.Is(err, catalog.ErrEvidence) {
		t.Fatal("unobserved inventory accepted")
	}
	found := venueAnswer(t, r, "VENUE_LOOKUP", sending, "FOUND ")
	venueAnswer(t, r, "VENUE_PROOF", found, "VERIFIED")
	s.reviewed()
	venueAnswer(t, r, "VENUE_CHECK", found, "CHECKED")
	last := active()
	if !last.InventoryKnown || last.Inventory != fixed("198600") || last.At != s.stocks[3].Observed || last.Until != last.At.Add(time.Minute) ||
		original.Observations["USDT"] != first || blocked.Observations["USDT"] != unknown || r.inputs.Observations["USDT"].Inventory != fixed("200000") {
		t.Fatal("stale, shared or unbounded snapshot")
	}
	if _, err := product.Resolve(last.At, last); err != nil {
		t.Fatal(err)
	}
	capped := last
	capped.At = last.At.Add(time.Second)
	capped.Until = last.At.Add(2 * time.Second)
	local := r.inputs
	local.Observations = map[string]catalog.Observation{"USDT": capped}
	if v.stock.desk(local).Observations["USDT"] != capped {
		t.Fatal("observation enlarged authority")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			old := v.stock.freeze()
			v.stock.restore(old)
		}
	}()
	for range 100 {
		view := active()
		if view != last && (view.InventoryKnown || view.Inventory.Sign() != 0) {
			t.Fatal("non-atomic inventory published")
		}
	}
	<-done
}

func TestVenueFailedStockCommit(t *testing.T) {
	r, s := venueFixture(t)
	old := r.snapshot(issuer).Observations["USDT"]
	s.fail = "commit"
	if err := r.publish(t.Context(), time.Now()); err != postgres.ErrCommitUnknown || r.snapshot(issuer).Observations["USDT"] != old {
		t.Fatal("uncertain observation published")
	}
	if _, err := r.acceptMaterial(t.Context(), venueEnvelope(r, "VENUE_DISPATCH", orderTrigger)); err != postgres.ErrCommitUnknown ||
		r.snapshot(issuer).Observations["USDT"].InventoryKnown || !r.peer.venue.stock.frozen {
		t.Fatal("uncertain reservation restored inventory")
	}
}

type measuredWallet struct{ started time.Time }

func (w *measuredWallet) Balances(context.Context) ([]venue.Balance, error) {
	w.started = time.Now().UTC()
	time.Sleep(2 * time.Second)
	return []venue.Balance{{Asset: "BTC", Available: fixed("2.02")}, {Asset: "USDT", Available: fixed("196500"), Frozen: fixed("2100")}}, nil
}

// The elapsed time of a slow read must consume part of the validity window.
func TestVenueObservationStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := venueFixture(t)
		w := &measuredWallet{}
		r.peer.venue.stock.reader = w
		checkLocal(t, r.publish(t.Context(), time.Now().Add(-time.Second)))
		if w.started.IsZero() || len(s.stocks) != 4 {
			t.Fatal("wallet not read")
		}
		for _, row := range s.stocks[2:] {
			if !row.Observed.Equal(w.started) || !row.Expires.Equal(w.started.Add(time.Minute)) {
				t.Fatal("wallet read time changed the validity window")
			}
		}
	})
}
