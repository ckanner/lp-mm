package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func brokerSample(t *testing.T) (broker.Session, broker.Request, broker.Inbound) {
	a := broker.Account{Binding: fx.Binding{Source: market.Source{Venue: "demo", Pair: "EUR/USD"}, Sender: "TRADES", Target: "DESK"},
		Entity: "desk", Alias: "paper", Position: "broker", Trading: "trading", Collateral: "margin", Expense: "fee"}
	s := broker.Session{Account: a, Generation: 1}
	h := requestFixture(t)
	r := broker.Request{Intent: h.Intent, Risk: h.Risk, Rules: h.Routes[0].Rules, MarketSession: 1, Revision: 1,
		MarginPerBase: decimalValue(t, "0.1"), FeePerBase: decimalValue(t, "0.1"), Interval: time.Second}
	r.Intent.Instrument, r.Rules.Pair = a.Pair, a.Pair
	o := venue.Order{Key: venue.Key{Venue: a.Venue, Account: a.Alias, Pair: a.Pair, ClientID: r.Intent.ClientID()}, Side: venue.Sell,
		Quantity: decimalValue(t, "0.9"), Limit: decimalValue(t, "99.9")}
	x := broker.Report{Evidence: venue.Evidence{Order: o, OrderID: "broker-id", State: venue.Filled, Filled: o.Quantity, At: sampleTime},
		ExecID: "E1", Type: "F", Last: o.Quantity, Price: o.Limit, Average: o.Limit, Fee: decimalValue(t, "0.09")}
	return s, r, broker.Inbound{Session: s, Kind: broker.Exec, Sequence: 2, SentAt: sampleTime, Report: x}
}

func brokerTx(t *testing.T, names ...string) *hedgeTx {
	tx := mockHedge(t, names...)
	us := sampleTime.UnixMicro()
	tx.values["OpenBroker"] = []any{int64(90), int64(1)}
	tx.values["LockBroker"] = []any{int64(90), int64(1), true, false, int64(2), int64(1)}
	tx.values["ObserveBroker"] = []any{int64(11), pgtype.Bool{Bool: true, Valid: true}}
	tx.values["BrokerOutput"] = []any{int64(2), us}
	tx.values["BrokerFunds"] = []any{int64(12), us + 1000000, "1", "100"}
	tx.values["BrokerOrder"] = []any{int64(5), "SELL", "0.9", "99.9", us, false, "", "SENDING", "0", "0.09", "0", "0"}
	tx.values["BrokerPrevious"] = []any{false, false, false}
	return tx
}

func TestBrokerBinding(t *testing.T) {
	s, r, _ := brokerSample(t)
	ctx := t.Context()
	tx := brokerTx(t, "ConfigureBroker")
	tx.verify(t, nil, func(f *Facts) error { _, err := f.ConfigureBroker(ctx, s.Account, true, 0, "manager"); return err })
	brokerTx(t).verify(t, ErrInvalid, func(f *Facts) error { _, err := f.ConfigureBroker(ctx, s.Account, true, -1, "manager"); return err })
	bad := New(nil)
	if _, err := bad.OpenBroker(ctx, broker.Account{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := bad.ObserveBroker(ctx, broker.Statement{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := bad.LookupBroker(ctx, s, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := bad.ReceiveBroker(ctx, broker.Inbound{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, _, err := bad.AcquireBroker(ctx, broker.Session{}, r); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := bad.CheckBrokerWrite(ctx, hedge.Control{}, "", hedge.Permit{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	x := broker.Statement{Account: s.Account, Proof: "proof", At: sampleTime, Until: sampleTime.Add(time.Second)}
	tx = brokerTx(t, "ObserveBroker")
	if ok, err := New(tx).ObserveBroker(ctx, x); !ok || err != nil {
		t.Fatal(ok, err)
	}
	tx = brokerTx(t, "ObserveBroker")
	tx.commitErr = io.EOF
	if ok, err := New(tx).ObserveBroker(ctx, x); ok || !errors.Is(err, ErrCommitUnknown) {
		t.Fatal(ok, err)
	}
	p := hedge.Permit{Intent: r.Intent}
	c := hedge.Control{Entity: s.Entity, Writer: "writer", Revision: 1, ID: "resume"}
	for _, v := range []struct{ err, want error }{{nil, nil}, {pgx.ErrNoRows, venue.ErrUnavailable}, {io.EOF, io.EOF}} {
		tx = brokerTx(t, "BrokerWriteGate")
		tx.steps[0].err = v.err
		if err := New(tx).CheckBrokerWrite(ctx, c, "fx", p); !errors.Is(err, v.want) {
			t.Fatal(err)
		}
	}
}

func TestBrokerReadAuthority(t *testing.T) {
	s, r, _ := brokerSample(t)
	ctx := t.Context()
	for _, kind := range []string{broker.Admin, broker.Status} {
		names := []string{"OpenBroker", "BrokerOutput"}
		run := func(tx *hedgeTx, want error) {
			t.Helper()
			var p broker.Outbound
			var err error
			if kind == broker.Admin {
				p, err = New(tx).OpenBroker(ctx, s.Account)
			} else {
				p, err = New(tx).LookupBroker(ctx, s, r.Intent.ClientID())
			}
			if !errors.Is(err, want) || len(tx.steps) > 0 || want == nil && p.Kind != kind || want != nil && p != (broker.Outbound{}) {
				t.Fatal(p, err, want, tx.steps)
			}
		}
		if kind == broker.Status {
			names = []string{"LockBroker", "BrokerOrder", "BrokerOutput"}
			tx := brokerTx(t, "LockBroker")
			tx.values["LockBroker"][5] = int64(0)
			run(tx, venue.ErrUnavailable)
			tx = brokerTx(t, "LockBroker", "BrokerOrder")
			tx.values["BrokerOrder"][8] = "?"
			run(tx, ErrInvalid)
			tx = brokerTx(t, names...)
			tx.values["BrokerOrder"][6] = "remote"
			run(tx, nil)
		}
		run(brokerTx(t, names...), nil)
		for j := range names {
			tx := brokerTx(t, names...)
			tx.failed(j, io.EOF)
			run(tx, io.EOF)
		}
		tx := brokerTx(t, names...)
		tx.commitErr = io.EOF
		run(tx, ErrCommitUnknown)
		tx = brokerTx(t, names...)
		tx.values["BrokerOutput"][0] = int64(0)
		run(tx, ErrInvalid)
	}
}

var brokerPrepare = slices.Concat(positionRead, []string{"LockBroker", "LockBrokerMarket", "ReadMarketBook", "PendingHedges", "HedgeClock", "BrokerFunds"}, hedgeEvaluation)
var brokerSend = slices.Concat(brokerPrepare, []string{"TakeHedgeSlot", "EnqueueBroker", "ClaimVenueSend", "DispatchBroker", "BrokerOutput"})

func TestBrokerClaimRollback(t *testing.T) {
	s, r, e := brokerSample(t)
	run := func(tx *hedgeTx, want error) {
		t.Helper()
		p, frame, err := New(tx).AcquireBroker(t.Context(), s, r)
		if !errors.Is(err, want) || len(tx.steps) != 0 || err != nil && (p != (hedge.Permit{}) || frame != (broker.Outbound{})) ||
			err == nil && (p.Order != e.Report.Order || frame.Order != p.Order || p.OrderID != 17 || tx.commit != 1 || frame.Kind != broker.Submit) {
			t.Fatal(p, frame, err, want, tx.steps)
		}
	}
	run(brokerTx(t, brokerSend...), nil)
	for i := range brokerSend {
		tx := brokerTx(t, brokerSend...)
		tx.failed(i, io.EOF)
		run(tx, io.EOF)
	}
	tx := brokerTx(t, brokerSend...)
	tx.commitErr = io.EOF
	run(tx, ErrCommitUnknown)
	tx = brokerTx(t, brokerSend...)
	tx.failed(len(brokerPrepare), pgx.ErrNoRows)
	run(tx, venue.ErrUnavailable)
	tx = brokerTx(t, brokerSend[:len(brokerSend)-2]...)
	tx.steps[len(tx.steps)-1].id = 127
	run(tx, ErrConflict)
	tx = brokerTx(t, brokerPrepare...)
	tx.steps[slices.Index(brokerPrepare, "BrokerFunds")].err = pgx.ErrNoRows
	run(tx, venue.ErrUnavailable)
	for k, v := range map[int]any{2: false, 3: true, 4: int64(1), 5: int64(0)} {
		tx = brokerTx(t, brokerPrepare[:len(positionRead)+1]...)
		tx.values["LockBroker"][k] = v
		run(tx, venue.ErrUnavailable)
	}
	r.Revision = 2
	run(brokerTx(t, brokerPrepare[:len(positionRead)+1]...), venue.ErrUnavailable)
}

func TestBrokerReplayRollback(t *testing.T) {
	s, _, e := brokerSample(t)
	run := func(tx *hedgeTx, x broker.Inbound, kind string, want error) {
		t.Helper()
		out, err := New(tx).ReceiveBroker(t.Context(), x)
		if !errors.Is(err, want) || out.Kind != kind || len(tx.steps) > 0 {
			t.Fatal(err, want, out, tx.steps)
		}
	}
	login := broker.Inbound{Session: s, Kind: broker.Admin, Sequence: 2, SentAt: sampleTime}
	admin := func(steps ...string) *hedgeTx {
		tx := brokerTx(t, steps...)
		tx.values["LockBroker"][5] = int64(0)
		return tx
	}
	run(admin("LockBroker", "RecordBrokerInput"), login, "", nil)
	run(brokerTx(t, "LockBroker"), login, "", venue.ErrConflict)
	login.Sequence = 5
	run(admin("LockBroker", "BrokerOutput", "RecordBrokerInput"), login, broker.Resend, nil)
	tx := admin("LockBroker", "BrokerOutput")
	tx.failed(1, io.EOF)
	run(tx, login, "", io.EOF)
	read := slices.Concat(positionRead, []string{"LockBroker", "BrokerOrder", "BrokerPrevious"})
	end := []string{"BrokerSkipLogons", "RecordBrokerInput"}
	book := slices.Concat(read, []string{"ClaimVenueFill", riskEnsure, riskLock, "AddRiskEvent", "EnsurePosition", "LockRiskPosition", "SaveRiskLeg", "PostHedgeCost",
		"ClaimJournal", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "AuditJournal", "PositionAndTask", "ConfirmVenueOrder"}, end)
	run(brokerTx(t, book...), e, "", nil)
	for i := range book {
		tx = brokerTx(t, book...)
		tx.failed(i, io.EOF)
		run(tx, e, "", io.EOF)
	}
	tx = brokerTx(t, book...)
	tx.commitErr = io.EOF
	run(tx, e, "", ErrCommitUnknown)
	stale := e
	stale.Sequence = 3
	run(brokerTx(t, read[:len(positionRead)+1]...), stale, "", venue.ErrConflict)
	tx = brokerTx(t, slices.Concat(read[:len(read)-1], end)...)
	tx.steps[len(read)-2].err = pgx.ErrNoRows
	run(tx, e, "", venue.ErrConflict)
	for _, i := range []int{1, 2} {
		tx = brokerTx(t, slices.Concat(read, end)...)
		tx.values["BrokerPrevious"][i] = true
		var want error
		if i == 2 {
			want = venue.ErrConflict
		}
		run(tx, e, "", want)
	}
	ev := e
	ev.Report.Fee = decimalValue(t, "0.1")
	run(brokerTx(t, slices.Concat(read, end)...), ev, "", venue.ErrConflict)
	ev = e
	ev.Report = broker.Report{Evidence: venue.Evidence{Order: e.Report.Order, OrderID: "R", At: sampleTime, State: venue.Accepted}, Leaves: e.Report.Order.Quantity, Type: "0", ExecID: "A1"}
	run(brokerTx(t, slices.Concat(read, end)...), ev, "", nil)
	ev.Report.Type, ev.Report.ExecID = "I", "0"
	run(brokerTx(t, slices.Concat(read, end)...), ev, "", venue.ErrConflict)
	tx = brokerTx(t, slices.Concat(read, end)...)
	tx.values["BrokerOrder"][5] = true
	run(tx, ev, "", nil)
	ev.Report = broker.Report{Evidence: venue.Evidence{Order: e.Report.Order, OrderID: "R", At: sampleTime, State: venue.Rejected, Reason: "LIMIT"}, Type: "8", ExecID: "R1"}
	rejected := slices.Concat(read, []string{"ConfirmVenueOrder", "RecomputeResidual", "WakeHedgePosition"}, end)
	run(brokerTx(t, rejected...), ev, "", nil)
	for i := range 3 {
		tx = brokerTx(t, rejected...)
		tx.failed(len(read)+i, io.EOF)
		run(tx, ev, "", io.EOF)
	}
}
