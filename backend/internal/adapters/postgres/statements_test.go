package postgres

import (
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/jackc/pgx/v5"
	"testing"
)

func TestStatementTransactions(t *testing.T) {
	ctx := t.Context()
	line := recon.Datum{Key: recon.Key{Kind: "FILL", Asset: "BTC/USDT", Reference: "xx", Field: "FEE"}, Value: "0.15"}
	p := recon.Page{Entity: "desk", Actor: "collector", Source: recon.Source{Venue: "spot", Account: "desk"}, Profile: recon.SpotB, Sequence: 1, Cursor: "x", Proof: "sample", CutID: 1, CutUS: orderUS, ObservedUS: orderUS, Complete: true, Items: []recon.Item{{Datum: line, EffectiveUS: orderUS}}}
	write := func(f *Facts) error { _, e := f.AppendStatement(ctx, p); return e }
	runSQL(t, []sqlStep{rowOf("AppendStatement", int64(5))}, write, nil)
	runSQL(t, []sqlStep{sqlError("AppendStatement", pgx.ErrNoRows), rowOf("MatchStatement", int64(5))}, write, nil)
	head := func(f *Facts) error { _, e := f.StatementHead(ctx, p.Entity, p.Source); return e }
	steps := []sqlStep{rowOf("StatementHead", p.Profile, p.Proof, p.Sequence, p.Previous, p.Cursor, p.Amends, p.CutID, p.CutUS, p.ObservedUS, p.Complete)}
	runSQL(t, steps, head, nil)
	interruptSQL(t, steps, head)
	x := recon.Batch{Entity: p.Entity, Reference: "run", Actor: "operator", Owner: "finance", CutID: 1, Statements: []recon.Cursor{{Source: p.Source, Cursor: p.Cursor}}}
	run := func(f *Facts) error { _, e := f.ReconcileStatements(ctx, x); return e }
	steps = []sqlStep{rowOf("StatementRows", orderUS, asJSON(p.Items)),
		rowOf("ReadReconCut", p.Entity, p.CutID, "UTC", orderUS, "1:5", asJSON(reconMaterial{Metrics: []recon.Metric{}, Trades: []reconTrade{}})), rowOf("SaveReconRun", int64(3))}
	runSQL(t, steps, run, nil)
	interruptSQL(t, steps, run)
	runSQL(t, []sqlStep{rowOf("StatementRows", orderUS, []byte("[]"))}, run, ErrInvalid)
	bad := []recon.Item{p.Items[0], {Datum: recon.Datum{Key: recon.Key{Kind: "BALANCE", Asset: "ETH", Reference: "ETH", Field: "AVAILABLE"}, Value: "1"}, EffectiveUS: orderUS - 1}}
	runSQL(t, []sqlStep{rowOf("StatementRows", orderUS, asJSON(bad))}, run, recon.ErrCut)
	bad[1].EffectiveUS = 0
	runSQL(t, []sqlStep{rowOf("StatementRows", orderUS, asJSON(bad))}, run, recon.ErrCut)
	x.Statements[0].Cursor = ""
	runSQL(t, nil, run, recon.ErrInvalid)
	x.Statements = nil
	runSQL(t, nil, run, recon.ErrInvalid)
	p.Entity = ""
	runSQL(t, nil, head, recon.ErrInvalid)
	runSQL(t, nil, write, recon.ErrInvalid)
}
