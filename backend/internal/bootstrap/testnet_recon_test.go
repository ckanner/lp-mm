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
	"github.com/jackc/pgx/v5/pgconn"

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
	after  int // readings that still succeed
	counts int // batches with an unconfirmed difference
	full   error
}

func (*booksDB) Close()                         {}
func (*booksDB) Commit(context.Context) error   { return nil }
func (*booksDB) Rollback(context.Context) error { return nil }
func (d *booksDB) BeginTx(_ context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	return booksTx{d, o.AccessMode}, nil
}

// booksTx refuses to write in a transaction that was to read, and the reverse.
type booksTx struct {
	*booksDB
	mode pgx.TxAccessMode
}

func (x booksTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if x.mode != pgx.ReadOnly {
		x.t.Fatal("a reading that could write")
	}
	return x.booksDB.QueryRow(ctx, sql, args...)
}
func (x booksTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if x.mode != "" {
		x.t.Fatal("a count that cannot be written")
	}
	return x.booksDB.Exec(ctx, sql, args...)
}
func (d *booksDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return runtimeScan(func(dest ...any) error {
		if sql != readVenueBooks || !reflect.DeepEqual(args, []any{issuer, "demo-20261209T0000Z", "alpha", 3 * time.Minute}) {
			d.t.Fatal(sql, args)
		}
		b := d.states[min(d.reads, len(d.states)-1)]
		d.reads++
		*dest[0].(*bool), *dest[1].(*bool), *dest[2].(*bool), *dest[3].(*string) = b.done, b.open, b.stuck, b.state
		if d.reads <= d.after {
			return nil
		}
		return d.err
	})
}
func (d *booksDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql != countUnconfirmed || !reflect.DeepEqual(args, []any{time.Date(2026, 12, 9, 0, 0, 17, 0, time.UTC)}) {
		d.t.Fatal(sql, args)
	}
	d.counts++
	return pgconn.CommandTag{}, d.full
}

// reconLedger keeps what a transaction stored only if the transaction ends well.
type reconLedger struct {
	*seedTrace
	at     time.Time
	diffs  []string // references of each comparison with evidence, the last one repeated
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
		for _, name := range strings.Fields(l.diffs[min(l.runs, len(l.diffs)-1)]) {
			report.Findings = append(report.Findings, recon.Finding{Check: "RECON-02", Source: x.Sheets[0].Source, Key: recon.Key{Kind: "FILL", Asset: symbol, Reference: name, Field: "PRICE"},
				Expected: "60000", Observed: "59999.5", Reason: "DIFFERENCE"})
		}
		l.runs++
	}
	return report, nil
}

func TestTestnetReconciliation(t *testing.T) {
	calm := venueBooks{state: "1/2/3/BTC=1"}
	moved := venueBooks{state: "1/3/4/BTC=2"}
	open := venueBooks{open: true, state: calm.state}
	stuck := venueBooks{open: true, stuck: true, state: calm.state}
	fail := func(errs ...error) []error { return errs }
	const (
		missing = "没有取得与截点一致的测试网证据"
		noted   = "note=本批曾看到差异 differences=1"
		first   = "level=WARN msg=对账看到差异，本次不入库 batch=demo-20261209T0000Z reason=差异首次出现，尚未复核 check=RECON-02 kind=FILL asset=BTC/USDT reference=7 field=PRICE book=60000 exchange=59999.5 result=DIFFERENCE evidence=testnet-1"
		gone    = "msg=对账差异已消失 batch=demo-20261209T0000Z vanished=1 stored=0"
	)
	for name, c := range map[string]struct {
		states  []venueBooks
		answers []error // of the exchange, the last one repeated
		diffs   []string
		other   bool
		pause   bool
		// expected
		asked  int
		took   time.Duration
		sheets int // of the stored run, -1 without a run
		counts int
		log    []string // every line, by a part of it
	}{
		"equal":                      {[]venueBooks{calm}, fail(nil), []string{""}, false, false, 1, 0, 1, 0, nil},
		"finding of the ledger":      {[]venueBooks{calm}, fail(nil), []string{""}, true, false, 1, 0, 1, 0, nil},
		"list was behind":            {[]venueBooks{calm}, fail(nil), []string{"7", ""}, false, false, 2, 5 * time.Second, 1, 1, []string{first, gone}},
		"difference":                 {[]venueBooks{calm}, fail(nil), []string{"7"}, false, false, 2, 5 * time.Second, 1, 0, []string{first, "复核后仍在，已随证据入库 batch=demo-20261209T0000Z stored=1"}},
		"another difference instead": {[]venueBooks{calm}, fail(nil), []string{"7", "8"}, false, false, 2, 5 * time.Second, 1, 1, []string{first, "vanished=1 stored=1"}},
		"one of two stays":           {[]venueBooks{calm}, fail(nil), []string{"7 8", "8"}, false, false, 2, 5 * time.Second, 1, 1, []string{first, "reference=8", "vanished=1 stored=1"}},
		"fill during the read":       {[]venueBooks{calm, moved}, fail(nil), []string{""}, false, false, 2, 5 * time.Second, 1, 0, nil},
		"always moving":              {[]venueBooks{calm, moved, calm, moved, calm, moved}, fail(nil), []string{"7"}, false, false, 3, 10 * time.Second, 0, 0, []string{missing + "，本批外部项记为缺失，下一分钟重取 batch=demo-20261209T0000Z reason=读取交易所期间账本有变"}},
		"order opened meanwhile":     {[]venueBooks{calm, open, calm}, fail(nil), []string{""}, false, false, 2, 5 * time.Second, 1, 0, nil},
		"order ends":                 {[]venueBooks{open, open, moved}, fail(nil), []string{""}, false, false, 1, 10 * time.Second, 1, 0, nil},
		"order stays open":           {[]venueBooks{open}, fail(nil), []string{"7"}, false, false, 0, 10 * time.Second, 0, 0, []string{"reason=本方委托尚未终结"}},
		"stuck order":                {[]venueBooks{stuck}, fail(nil), []string{"7"}, false, false, 1, 0, 0, 1, []string{"本次不入库 batch=demo-20261209T0000Z reason=本方委托尚未终结 check=RECON-02 kind=FILL asset=BTC/USDT reference=7", noted + " reason=本方委托尚未终结"}},
		"stuck order alone":          {[]venueBooks{stuck}, fail(nil), []string{""}, false, false, 1, 0, 0, 0, []string{"reason=本方委托尚未终结"}},
		"stuck order moves":          {[]venueBooks{stuck, moved}, fail(nil), []string{""}, false, false, 2, 5 * time.Second, 1, 0, nil},
		"stuck order unanswered":     {[]venueBooks{stuck}, fail(venue.ErrUnknown), []string{""}, false, false, 3, 10 * time.Second, 0, 0, []string{"reason=交易所应答残缺，或委托与成交两个列表不同步"}},
		"one bad answer":             {[]venueBooks{calm}, fail(venue.ErrUnknown, nil), []string{""}, false, false, 2, 5 * time.Second, 1, 0, nil},
		"no answer":                  {[]venueBooks{calm}, fail(venue.ErrUnknown), []string{""}, false, false, 3, 10 * time.Second, 0, 0, []string{"交易所应答残缺"}},
		"wrong account":              {[]venueBooks{calm}, fail(venue.ErrConflict), []string{""}, false, false, 3, 10 * time.Second, 0, 0, []string{"应答与授权账户"}},
		"late difference":            {[]venueBooks{calm}, fail(venue.ErrUnknown, venue.ErrUnknown, nil), []string{"7"}, false, false, 3, 10 * time.Second, 0, 1, []string{first, noted + " reason=差异首次出现，尚未复核"}},
		"seen, then no answer":       {[]venueBooks{calm}, fail(nil, venue.ErrUnknown), []string{"7"}, false, false, 3, 10 * time.Second, 0, 1, []string{first, noted + " reason=交易所应答残缺"}},
		"seen, then moving":          {[]venueBooks{calm, calm, calm, moved, calm, moved}, fail(nil), []string{"7"}, false, false, 3, 10 * time.Second, 0, 1, []string{first, noted + " reason=读取交易所期间账本有变"}},
		"silent":                     {[]venueBooks{calm}, fail(context.DeadlineExceeded), []string{""}, false, false, 1, 25 * time.Second, 0, 0, []string{"取证超过 25 秒时限"}},
		"paused":                     {[]venueBooks{calm}, fail(venue.ErrUnavailable), []string{""}, false, true, 1, 0, 0, 0, []string{"正在限流停顿"}},
		"too much history":           {[]venueBooks{calm}, fail(cex.ErrTestnetHistory), []string{""}, false, false, 1, 0, 0, 0, []string{"level=ERROR"}},
		"same minute again":          {[]venueBooks{{done: true, open: true}}, fail(nil), []string{""}, false, false, 0, 0, -1, 0, nil},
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
				r := venueRecon{persistentService{localSites: ledger.sites(), db: localCluster{control: db}, sandbox: v, seeded: time.UnixMilli(5)}}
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
				if err != nil || signal.State != "ONLINE" || asked != c.asked || time.Since(start) != c.took || db.counts != c.counts || !signal.At.Equal(time.Now()) {
					t.Fatal(err, signal, asked, time.Since(start), db.counts)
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
				}
			})
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if out.Len() == 0 {
				lines = nil
			}
			if len(lines) != len(c.log) {
				t.Fatal(out.String())
			}
			for i, want := range c.log {
				if !strings.Contains(lines[i], want) {
					t.Fatalf("%s\nwithout\n%s", lines[i], want)
				}
			}
		})
	}
}

// A reset of the testnet makes everything differ at once.
func TestTestnetReconciliationMany(t *testing.T) {
	var out bytes.Buffer
	sighted(slog.New(slog.NewTextHandler(&out, nil)), errUnconfirmed, "testnet-1", make([]recon.Finding, 21))
	if n := strings.Count(out.String(), "\n"); n != 21 || strings.Count(out.String(), "对账看到差异") != 20 || !strings.Contains(out.String(), "其余不逐条写出 differences=21 evidence=testnet-1") {
		t.Fatal(n, out.String())
	}
}

func TestTestnetReconciliationErrors(t *testing.T) {
	at := time.Date(2026, 12, 9, 0, 0, 17, 0, time.UTC)
	for name, c := range map[string]struct {
		diffs  []string
		change func(*booksDB, *reconLedger) // while the exchange is asked for the last time
		db     error
		after  int   // readings of the books before db
		cancel error // of the exchange, once everything is told to stop
		want   error
		counts int
		log    []string
	}{
		"books unreadable":              {db: errStep, want: errStep, log: []string{"level=ERROR msg=对账读写主库失败，本批没有结果，下一分钟重做 batch=demo-20261209T0000Z cause="}},
		"books unreadable after a look": {diffs: []string{"7"}, db: errStep, after: 2, want: errStep, counts: 1, log: []string{"对账看到差异", "note=本批曾看到差异 differences=1 cause="}},
		"books unreadable later":        {change: func(d *booksDB, _ *reconLedger) { d.err = errStep }, want: errStep, log: []string{"对账读写主库失败"}},
		"not stored":                    {change: func(_ *booksDB, l *reconLedger) { l.err = errStep }, want: errStep, log: []string{"对账读写主库失败"}},
		"not stored after a look":       {diffs: []string{"7"}, change: func(_ *booksDB, l *reconLedger) { l.err = errStep }, want: errStep, counts: 1, log: []string{"对账看到差异", "note=本批曾看到差异 differences=1 cause="}},
		"count not stored":              {diffs: []string{"7", ""}, change: func(d *booksDB, _ *reconLedger) { d.full = errStep }, counts: 1, log: []string{"对账看到差异", "差异已消失", "level=ERROR msg=未入库差异的次数没有记上，告警会少计这一批 batch=demo-20261209T0000Z"}},
		"stopped":                       {cancel: venue.ErrUnavailable, want: context.Canceled},
		"stopped at the last try":       {cancel: cex.ErrTestnetHistory, want: context.Canceled},
		"stopped after a look":          {diffs: []string{"7"}, cancel: venue.ErrUnavailable, want: context.Canceled, log: []string{"对账看到差异"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
			defer slog.SetDefault(before)
			synctest.Test(t, func(t *testing.T) {
				if c.diffs == nil {
					c.diffs = []string{""}
				}
				ledger := &reconLedger{seedTrace: &seedTrace{t: t}, at: at, diffs: c.diffs}
				db := &booksDB{t: t, states: []venueBooks{{}}, err: c.db, after: c.after}
				v := newFixture()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				asked := 0
				v.statement = func(context.Context, time.Time) (recon.Sheet, error) {
					if asked++; asked == 2 || c.diffs[0] == "" {
						if c.cancel != nil {
							cancel()
							return recon.Sheet{}, c.cancel
						}
						c.change(db, ledger)
					}
					return recon.Sheet{Source: recon.Source{Venue: "alpha"}}, nil
				}
				signal, err := venueRecon{persistentService{localSites: ledger.sites(), db: localCluster{control: db}, sandbox: v}}.read(ctx, at)
				stored, state := 0, "DISCONNECTED"
				if c.want == nil {
					stored, state = 1, "ONLINE"
				}
				if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || signal.State != state || c.want != nil && !signal.At.Equal(at) || len(ledger.stored) != stored || db.counts != c.counts {
					t.Fatal(err, signal, ledger.stored, db.counts)
				}
			})
			if strings.Count(out.String(), "\n") != len(c.log) {
				t.Fatal(out.String())
			}
			for _, want := range c.log {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("%s\nwithout\n%s", out.String(), want)
				}
			}
		})
	}
}
