package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// booksDB answers with one state of the books after the other, the last one
// for as long as it is asked.
type booksDB struct {
	pgx.Tx
	t      *testing.T
	states []venueBooks
	reads  int
	err    error
}

func (*booksDB) Close()                         {}
func (*booksDB) Commit(context.Context) error   { return nil }
func (*booksDB) Rollback(context.Context) error { return nil }
func (d *booksDB) BeginTx(_ context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	if o.AccessMode != pgx.ReadOnly {
		d.t.Fatal("a reading that could write")
	}
	return d, nil
}
func (d *booksDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return runtimeScan(func(dest ...any) error {
		if sql != readVenueBooks || !reflect.DeepEqual(args, []any{issuer, "demo-20261209T0000Z", "alpha"}) {
			d.t.Fatal(sql, args)
		}
		b := d.states[min(d.reads, len(d.states)-1)]
		d.reads++
		*dest[0].(*bool), *dest[1].(*bool), *dest[2].(*string) = b.done, b.open, b.state
		return d.err
	})
}

// reconLedger keeps what a transaction stored only if the transaction ends well.
type reconLedger struct {
	*seedTrace
	at     time.Time
	diffs  []bool // of each comparison with evidence, the last one repeated
	runs   int
	stored []recon.Request
	err    error
	other  bool
}

func (l *reconLedger) sites() *localSites {
	s := testSites(l.t, l.seedTrace)
	s.source = l
	return s
}
func (l *reconLedger) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	before := l.stored
	err := fn(ctx, l)
	if err != nil {
		l.stored = before
	}
	return err
}
func (l *reconLedger) CaptureRecon(_ context.Context, c recon.Capture) (recon.Cut, error) {
	return recon.Cut{ID: 43, Entity: c.Entity, At: l.at}, nil
}
func (l *reconLedger) RunRecon(_ context.Context, x recon.Request) (recon.Report, error) {
	if l.err != nil {
		return recon.Report{}, l.err
	}
	l.stored = append(slices.Clone(l.stored), x)
	var report recon.Report
	if l.other { // the ledger against itself, no business of the exchange
		report.Findings = append(report.Findings, recon.Finding{Check: "RECON-07"})
	}
	if len(x.Sheets) == 1 {
		if l.diffs[min(l.runs, len(l.diffs)-1)] {
			report.Findings = append(report.Findings, recon.Finding{Check: "RECON-03", Source: x.Sheets[0].Source})
		}
		l.runs++
	}
	return report, nil
}

func TestTestnetReconciliation(t *testing.T) {
	calm := venueBooks{state: "1/2/3/BTC=1"}
	moved := venueBooks{state: "1/3/4/BTC=2"}
	open := venueBooks{open: true, state: calm.state}
	fail := func(errs ...error) []error { return errs }
	for name, c := range map[string]struct {
		running bool
		states  []venueBooks
		answers []error // of the exchange, the last one repeated
		diffs   []bool
		other   bool
		pause   bool
		// expected
		asked  int
		took   time.Duration
		sheets int // of the stored run, -1 without a run
		log    string
	}{
		"equal at start":         {false, []venueBooks{calm}, fail(nil), []bool{false}, false, false, 1, 0, 1, ""},
		"equal":                  {true, []venueBooks{calm}, fail(nil), []bool{false}, false, false, 1, 0, 1, ""},
		"finding of the ledger":  {true, []venueBooks{calm}, fail(nil), []bool{false}, true, false, 1, 0, 1, ""},
		"list was behind":        {true, []venueBooks{calm}, fail(nil), []bool{true, false}, false, false, 2, 5 * time.Second, 1, ""},
		"difference":             {true, []venueBooks{calm}, fail(nil), []bool{true}, false, false, 2, 5 * time.Second, 1, ""},
		"difference at start":    {false, []venueBooks{calm}, fail(nil), []bool{true}, false, false, 2, 5 * time.Second, 1, ""},
		"fill during the read":   {true, []venueBooks{calm, moved}, fail(nil), []bool{false}, false, false, 2, 5 * time.Second, 1, ""},
		"moved at start":         {false, []venueBooks{calm, moved}, fail(nil), []bool{false}, false, false, 1, 0, 0, "the books moved"},
		"always moving":          {true, []venueBooks{calm, moved, calm, moved, calm, moved}, fail(nil), []bool{false}, false, false, 3, 10 * time.Second, 0, "the books moved"},
		"order opened meanwhile": {true, []venueBooks{calm, open, calm}, fail(nil), []bool{false}, false, false, 2, 5 * time.Second, 1, ""},
		"order ends":             {true, []venueBooks{open, open, moved}, fail(nil), []bool{false}, false, false, 1, 10 * time.Second, 1, ""},
		"order stays open":       {true, []venueBooks{open}, fail(nil), []bool{false}, false, false, 0, 10 * time.Second, 0, "no final answer"},
		"open at start":          {false, []venueBooks{open}, fail(nil), []bool{false}, false, false, 0, 0, 0, "no final answer"},
		"one bad answer":         {true, []venueBooks{calm}, fail(venue.ErrUnknown, nil), []bool{false}, false, false, 2, 5 * time.Second, 1, ""},
		"no answer":              {true, []venueBooks{calm}, fail(venue.ErrUnknown), []bool{false}, false, false, 3, 10 * time.Second, 0, venue.ErrUnknown.Error()},
		"late difference":        {true, []venueBooks{calm}, fail(venue.ErrUnknown, venue.ErrUnknown, nil), []bool{true}, false, false, 3, 10 * time.Second, 0, "for the first time"},
		"silent":                 {true, []venueBooks{calm}, fail(context.DeadlineExceeded), []bool{false}, false, false, 1, 25 * time.Second, 0, "deadline"},
		"paused":                 {true, []venueBooks{calm}, fail(venue.ErrUnavailable), []bool{false}, false, true, 1, 0, 0, venue.ErrUnavailable.Error()},
		"too much history":       {true, []venueBooks{calm}, fail(cex.ErrTestnetHistory), []bool{false}, false, false, 1, 0, 0, "level=ERROR"},
		"same minute again":      {false, []venueBooks{{done: true, open: true}}, fail(nil), []bool{false}, false, false, 0, 0, -1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
			defer slog.SetDefault(before)
			synctest.Test(t, func(t *testing.T) {
				at := time.Date(2026, 12, 9, 0, 0, 17, 0, time.UTC)
				ledger := &reconLedger{seedTrace: &seedTrace{t: t}, at: at.Add(time.Second), diffs: c.diffs, other: c.other}
				v := newFixture()
				db := &booksDB{t: t, states: c.states}
				r := venueRecon{running: c.running, persistentService: persistentService{localSites: ledger.sites(), db: localCluster{control: db}, sandbox: v, seeded: time.UnixMilli(5)}}
				asked := 0
				v.statement = func(ctx context.Context, opened time.Time) (recon.Sheet, error) {
					err := c.answers[min(asked, len(c.answers)-1)]
					asked++
					if !opened.Equal(r.seeded) {
						t.Error("wrong opening")
					}
					if err == context.DeadlineExceeded {
						<-ctx.Done()
					}
					if c.pause {
						v.PauseUntil(time.Now().Add(time.Minute))
					}
					return recon.Sheet{Cursor: "testnet-1", Source: recon.Source{Venue: "alpha", Account: "demo"}}, err
				}
				start := time.Now()
				signal, err := r.read(t.Context(), at)
				if err != nil || signal.State != "ONLINE" || asked != c.asked || time.Since(start) != c.took || !r.running {
					t.Fatal(err, signal, asked, time.Since(start))
				}
				switch {
				case c.sheets < 0:
					if len(ledger.stored) != 0 {
						t.Fatal("a second run in the same minute")
					}
				case len(ledger.stored) != 1 || len(ledger.stored[0].Sheets) != c.sheets:
					t.Fatal("stored", ledger.stored)
				case c.sheets == 1:
					if s := ledger.stored[0].Sheets[0]; s.Entity != issuer || s.CutUS != ledger.at.UnixMicro() || s.Cursor != "testnet-1" {
						t.Fatal("evidence not bound to the cut", s)
					}
					if !signal.At.Equal(time.Now()) {
						t.Fatal("signal older than the comparison", signal)
					}
				}
			})
			if !strings.Contains(out.String(), c.log) || (c.log == "") != (out.Len() == 0) {
				t.Fatal(out.String())
			}
		})
	}
}

func TestTestnetReconciliationErrors(t *testing.T) {
	for name, c := range map[string]struct {
		db, ledger error
		cancel     bool
		want       error
	}{
		"books unreadable": {db: errStep, want: errStep},
		"not stored":       {ledger: errStep, want: errStep},
		"stopped":          {cancel: true, want: context.Canceled},
	} {
		at := time.Date(2026, 12, 9, 0, 0, 17, 0, time.UTC)
		ledger := &reconLedger{seedTrace: &seedTrace{t: t}, at: at, diffs: []bool{false}, err: c.ledger}
		v := newFixture()
		ctx, cancel := context.WithCancel(t.Context())
		v.statement = func(context.Context, time.Time) (recon.Sheet, error) {
			if c.cancel {
				cancel()
				return recon.Sheet{}, venue.ErrUnavailable
			}
			return recon.Sheet{}, nil
		}
		r := venueRecon{persistentService: persistentService{localSites: ledger.sites(), db: localCluster{control: &booksDB{t: t, states: []venueBooks{{}}, err: c.db}}, sandbox: v}}
		signal, err := r.read(ctx, at)
		cancel()
		if !errors.Is(err, c.want) || signal.State != "DISCONNECTED" || !signal.At.Equal(at) || len(ledger.stored) != 0 {
			t.Fatal(name, err, signal, ledger.stored)
		}
	}
	// The books cannot be read again once the cut was taken.
	db := &booksDB{t: t, states: []venueBooks{{}}}
	ledger := &reconLedger{seedTrace: &seedTrace{t: t}, diffs: []bool{false}}
	v := newFixture()
	v.statement = func(context.Context, time.Time) (recon.Sheet, error) { db.err = errStep; return recon.Sheet{}, nil }
	r := venueRecon{persistentService: persistentService{localSites: ledger.sites(), db: localCluster{control: db}, sandbox: v}}
	if _, err := r.read(t.Context(), time.Date(2026, 12, 9, 0, 0, 17, 0, time.UTC)); err != errStep || len(ledger.stored) != 0 {
		t.Fatal(err, ledger.stored)
	}
}
