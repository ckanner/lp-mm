//go:build integration && pgrestart

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// The historical replay remains separate. This path exercises the actual
// managed policy guard and registry, with a distinct loopback namespace.
func managedSite(t *testing.T) (*boardBench, orders.Policy) {
	// The second pressure pair adds ETH settlement in pressureRoutes.
	// Its incoming funds also need an active UNALLOCATED account.
	d := boardWithClearing(t, "BTC", "USDT", "USD", "EUR", "ETH")
	// The board already has the last one, which admission reads.
	for _, name := range managedMigrations(t)[30 : managedMigrationCount-1] {
		extendSchema(t, d.database, name)
	}
	var raw []byte
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT definition FROM trading_policies WHERE pair='BTC/USDT' ORDER BY revision DESC LIMIT 1`).Scan(&raw))
	var policy orders.Policy
	requireOK(t, json.Unmarshal(raw, &policy))
	return d, policy
}
func (p *pressureRun) approvePressure() {
	d, t := p.authority, p.t
	key := p.market.key
	if key.Account != "loopback:pressure:desk" || key.Venue != "binance-fixture" {
		t.Fatal("managed venue must be isolated")
	}
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-loop"), Kind: "VENUE", Code: key.Venue, Name: "Local"})
	v := regSpot()
	v.ID, v.Provider, v.AccountAlias = "loop-spot", key.Venue, key.Account
	v.Edit = regEdit("add-loop-spot")
	v.Assets = []string{"BTC", "ETH", "USDT"}
	d.save(t, v)
	// An empty approval on a migrated entity must fail closed even with
	// fresh books and a valid account binding.
	orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	a := d.approval
	eth := a.Limits[0]
	eth.Instrument, eth.MaxExcessMS = "ETH/USDT", "1"
	a.Limits = append(a.Limits, eth)
	a.Marks = append(a.Marks, board.Mark{Pair: eth.Instrument, BufferBPS: "500"})
	q := a.Sources[0]
	q.Instrument = eth.Instrument
	a.Sources = append(a.Sources, q)
	for _, pair := range []string{btcRisk.Instrument, eth.Instrument} {
		x := a.Sources[0]
		route := p.routes[pair].req.Routes[0]
		x.Instrument, x.Venue, x.Account, x.ExternalID, x.Inventory = pair, route.Venue, route.Account, v.ID, route.Inventory
		x.FeeBasis, x.FeeRate, x.Revision = string(route.FeeBasis), route.FeeRate.String(), route.Revision
		a.Sources = append(a.Sources, x)
	}
	invalid := a
	invalid.Sources = append([]board.Source(nil), a.Sources...)
	invalid.Sources[2].Inventory = "inventory"
	if e := d.importPolicy(t, invalid); !errors.Is(e, postgres.ErrInvalid) {
		t.Fatal("expected wrong inventory binding rejection", e)
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM ops_policy_versions)`)
	requireOK(t, d.importPolicy(t, a))
}

func (p *pressureRun) changeControl(store *postgres.Store, cmd hedge.Command) (hedge.Control, error) {
	if p.authority == nil {
		return store.ChangeExecution(p.ctx, cmd)
	}
	var proof board.ResumeProof
	start := p.now()
	var request board.Command = board.Halt{OperationID: cmd.ID, Reason: "local stop"}
	if !cmd.Halt {
		request, proof = p.verifiedResume(cmd)
	}
	prepared, err := board.Prepare(p.s.Entity, request)
	if err != nil {
		return hedge.Control{}, err
	}
	var state hedge.Control
	err = store.WithinFacts(p.ctx, func(f *postgres.Facts) error {
		if _, e := f.ApplyPolicyBoard(p.ctx, p.authority.op, prepared); e != nil {
			return e
		}
		var e error
		state, e = f.ExecutionState(p.ctx, p.s.Entity)
		return e
	})
	if err == nil && !cmd.Halt {
		if state.Halted || state.Writer != proof.Writer || state.Revision != proof.Revision+1 || p.authority.op.Actor == proof.Verifier {
			p.t.Fatal("incorrect restored epoch")
		}
		p.emit("resume", pressureRow{"revision": proof.Revision, "active": state.Revision, "required": proof.Nodes, "captured_utc_ns": proof.CapturedUS * 1000, "verified_utc_ns": proof.VerifiedUS * 1000, "until_utc_ns": proof.UntilUS * 1000, "start_ns": start, "done_ns": p.now()})
	}
	return state, err
}
func (p *pressureRun) verifiedResume(cmd hedge.Command) (board.Resume, board.ResumeProof) {
	t, d := p.t, p.d
	var cut board.ResumeCut
	requireOK(t, postgres.New(d.a).WithinFacts(p.ctx, func(f *postgres.Facts) error {
		var e error
		cut, e = f.CaptureBoardResume(p.ctx, p.s.Entity, cmd.Expected)
		return e
	}))
	h := sha256.Sum256(cut.Facts)
	if cut.Fingerprint != hex.EncodeToString(h[:]) {
		t.Fatal("resume fingerprint mismatch")
	}
	// Compare the independent synthetic venue ledger after reading the
	// primary cut. A subsequent primary change invalidates the proof.
	p.checkWallet(0, 0)
	proof := board.ResumeProof{Entity: p.s.Entity, Verifier: "independent", Proof: fmt.Sprintf("local-%d", cmd.Expected), Writer: cmd.Writer, Revision: cmd.Expected, Nodes: cmd.Required,
		Fingerprint: cut.Fingerprint, CapturedUS: cut.CapturedUS, VerifiedUS: orderClock(t, d).UnixMicro(), UntilUS: cut.CapturedUS + time.Minute.Microseconds()}
	requireOK(t, p.authority.importResume(t, proof))
	return board.Resume{OperationID: cmd.ID, Reason: "local statement matched", ExpectedVersion: strconv.FormatInt(cmd.Expected, 10), Proof: proof.Proof}, proof
}
func (p *pressureRun) proveAuthority() {
	expect(p.t, p.d.a, `(SELECT count(*)=1 FROM ops_policy_versions WHERE imported AND revision=1)
        AND (SELECT count(*)=$1 FROM ops_resume_proofs WHERE verifier='independent')
        AND (SELECT count(*)=2 FROM positions WHERE config_revision=1)
        AND NOT EXISTS(SELECT FROM order_quotes WHERE snapshot->>'BoardRevision' IS DISTINCT FROM '1')
        AND NOT EXISTS(SELECT FROM venue_orders WHERE venue_account<>'loopback:pressure:desk')
        AND (SELECT count(*)=3 FROM registry_bindings WHERE external_id='loop-spot' AND account_key='test-stock')`, p.rounds*2)
	p.refreshReceipts()
	p.emit("managed", pressureRow{"account_reads": 1, "migration": managedMigrationCount,
		"venue_tables": managedVenueTables(p.t, p.d.a), "position_tables": managedPositionTables(p.t, p.d.a),
		"policy": 1, "proofs": p.rounds * 2, "bindings": 3, "denials": 2})
}

// The independent venue wallet includes all settled receipts. An unobserved
// credit increases the immutable ledger balance but not spendable inventory.
func (p *pressureRun) checkWallet(round, cut int) {
	t, d := p.t, p.d
	p.market.mu.Lock()
	wallet := map[string]string{}
	for k, q := range p.market.wallet {
		wallet[k] = pressureCents(q)
	}
	posts := p.market.posts
	p.market.mu.Unlock()
	expect(t, d.a, `(SELECT count(*)=$1 FROM venue_orders) AND NOT EXISTS(SELECT FROM venue_orders WHERE state<>'FILLED' OR in_flight<>0)
        AND NOT EXISTS(SELECT FROM positions WHERE net<>0)
        AND NOT EXISTS(SELECT FROM hedge_recovery_queue WHERE NOT closed)
        AND NOT EXISTS(SELECT FROM hedge_holds WHERE held<>0)`, posts)
	for _, asset := range []string{"BTC", "ETH", "USDT"} {
		start := p.now()
		var ledger, available string
		var observed, expires int64
		var at time.Time
		requireOK(t, d.a.QueryRow(p.ctx, `SELECT
            (SELECT trim_scale(sum(CASE side WHEN 'D' THEN amount ELSE -amount END))::text
               FROM entries WHERE entity_id='issuer' AND account_key='test-stock' AND currency=$1),
            trim_scale(available)::text,observed_us,expires_us,clock_timestamp()
            FROM hedge_inventory WHERE entity_id='issuer' AND ledger_key='test-stock' AND asset=$1 AND NOT refresh_required`, asset).Scan(&ledger, &available, &observed, &expires, &at))
		want := "10"
		if asset == "USDT" {
			want = wallet[asset]
		}
		if observed <= 0 || observed > at.UnixMicro() || at.UnixMicro() >= expires || ledger != wallet[asset] || available != want {
			t.Fatal("missing or inconsistent managed balance", asset)
		}
		if cut > 0 {
			p.emit("inventory", pressureRow{"round": round, "cut": cut, "asset": asset, "ledger": ledger, "available": available, "statement": wallet[asset], "observed_utc_ns": observed * 1000, "expires_utc_ns": expires * 1000, "at_utc_ns": at.UnixNano(), "start_ns": start, "done_ns": p.now()})
		}
	}
}

// The final statement is already reconciled. Only an independent, fresh
// query for the same venue, batch and account may expose newly acquired
// units as available for the next plan.
func (p *pressureRun) refreshReceipts() {
	t, d := p.t, p.d
	posts, reads, _ := p.market.stats()
	start := p.now()
	snapshot, e := p.routes[btcRisk.Instrument].api.ObserveAccount(p.ctx)
	requireOK(t, e)
	after, lookups, _ := p.market.stats()
	if snapshot.Account != p.market.key.Account || snapshot.Venue != p.market.key.Venue || len(snapshot.Balances) != 3 || after != posts || lookups != reads+1 {
		t.Fatal("wrong account observation")
	}
	for _, b := range snapshot.Balances {
		if b.Asset == "USDT" {
			continue
		}
		if b.Frozen.Sign() != 0 || b.Asset != "BTC" && b.Asset != "ETH" {
			t.Fatal("unexpected venue balance")
		}
		params := db.HedgeFreeStockParams{Entity: p.s.Entity, Venue: snapshot.Venue, Account: snapshot.Account, Asset: b.Asset, LedgerKey: "test-stock"}
		free := func() string {
			params.AtUs = orderClock(t, d).UnixMicro()
			v, e := db.New(d.b).HedgeFreeStock(p.ctx, params)
			requireOK(t, e)
			return v.Free
		}
		var changed int64
		requireOK(t, d.a.QueryRow(p.ctx, `SELECT changed_us FROM hedge_inventory WHERE ledger_key='test-stock' AND asset=$1 AND revision=1`, b.Asset).Scan(&changed))
		s := postgres.Stock{Entity: p.s.Entity, Venue: snapshot.Venue, Account: snapshot.Account, Asset: b.Asset, LedgerKey: params.LedgerKey,
			Available: b.Available, Observed: snapshot.Started, Expires: snapshot.Started.Add(time.Minute)}
		bad := s
		bad.Observed = time.UnixMicro(changed).UTC()
		apply(p.ctx, d.a, stockChange(bad, 1)).check(t, postgres.ErrConflict, false)
		bad = s
		bad.Account = "loopback/pressure/desk"
		apply(p.ctx, d.a, stockChange(bad, 1)).check(t, postgres.ErrConflict, false)
		apply(p.ctx, d.a, stockChange(s, 2)).check(t, postgres.ErrConflict, false)
		prior := free()
		if prior != "10" {
			t.Fatal("unverified inventory credit", b.Asset)
		}
		revision := apply(p.ctx, d.a, stockChange(s, 1)).check(t, nil, false)
		current := free()
		if current != b.Available.String() || revision != 2 {
			t.Fatal("fresh observed balance missing", b.Asset)
		}
		expect(t, d.a, `(SELECT observed_us=$1 FROM hedge_inventory WHERE ledger_key='test-stock' AND asset=$2 AND revision=2)`, snapshot.Started.UnixMicro(), b.Asset)
		p.emit("refresh", pressureRow{"start_ns": start, "done_ns": p.now(), "started_utc_ns": snapshot.Started.UnixNano(), "completed_utc_ns": snapshot.Completed.UnixNano(),
			"prior": prior, "available": current, "frozen": b.Frozen.String(), "asset": b.Asset, "denials": 3, "revision": revision})
	}
}
