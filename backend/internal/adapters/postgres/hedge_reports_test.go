package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var receiptRead = slices.Concat([]string{"LockHedgePlan", "LockDispatch", "BookedTrades"}, positionRead, []string{"LockHedgeStock", "LockHedgeStock"})
var receiptPost = slices.Concat(receiptRead, []string{"OtherTradeOwner", "ClaimVenueFill", riskEnsure, riskLock, "AddRiskEvent", "EnsurePosition", "LockRiskPosition", "SaveRiskLeg",
	"PostHedgeCost", "ClaimJournal", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "WriteEntry", "AuditJournal", "PositionAndTask",
	"ConfirmVenueOrder", "DebitHedgeStock", "DebitHedgeStock", "RecomputeResidual", "WakeHedgePosition", "RecordHedgeReport"})

func mockReceipt(t *testing.T, names ...string) *hedgeTx {
	tx := mockPlan(t, names...)
	tx.values["LockDispatch"] = []any{int64(11), int64(0), int64(0), "", "0", "", false, "", "0"}
	tx.values["OtherTradeOwner"] = []any{false}
	return tx
}

func receiptExample(t *testing.T) hedge.Report {
	i := requestFixture(t).Intent
	o := venue.Order{Key: venue.Key{Venue: "alpha", Account: "demo", Pair: i.Instrument, ClientID: i.ClientID()}, Side: venue.Sell, Quantity: decimalValue(t, "0.9"), Limit: decimalValue(t, "99.9")}
	e := venue.Evidence{Order: o, OrderID: "external-1", State: venue.Canceled, Filled: decimalValue(t, "0.4"), At: sampleTime}
	fill := venue.Fill{Key: o.Key, OrderID: e.OrderID, TradeID: "trade-1", Price: decimalValue(t, "100"), Quantity: e.Filled, Fee: decimalValue(t, "0.04"), FeeAsset: "USDT", At: e.At}
	return hedge.Report{Intent: i, Channel: hedge.Push, Sequence: 1, Actor: "receiver", Reference: "proof", Evidence: e, Fills: []venue.Fill{fill}}
}

func TestReceiptRollbackAtEveryStep(t *testing.T) {
	r := receiptExample(t)
	run := func(tx *hedgeTx, want error) {
		t.Helper()
		a, err := New(tx).RecordHedgeReport(t.Context(), r)
		if !errors.Is(err, want) || len(tx.steps) != 0 || err != nil && (a.Version != 0 || len(a.Fresh) > 0) || err == nil && (a.Version != 17 || a.Outcome != hedge.Applied || tx.commit != 1) {
			t.Fatal(err, a, tx.steps, want)
		}
	}
	run(mockReceipt(t, receiptPost...), nil)
	for j := range receiptPost {
		tx := mockReceipt(t, receiptPost...)
		tx.failed(j, io.EOF)
		run(tx, io.EOF)
	}
	tx := mockReceipt(t, receiptPost...)
	tx.commitErr = io.ErrUnexpectedEOF
	run(tx, ErrCommitUnknown)
	tx = mockReceipt(t, slices.Concat(receiptRead, []string{"OtherTradeOwner", "ClaimVenueFill", riskEnsure, riskLock, "AddRiskEvent", "ReplayRiskEvent"})...)
	tx.steps[len(tx.steps)-2].err = pgx.ErrNoRows
	run(tx, ErrConflict)
	tx = mockReceipt(t, receiptRead[:2]...)
	tx.values["LockDispatch"][4] = "xx"
	run(tx, ErrInvalid)
	tx = mockReceipt(t, receiptRead[:3]...)
	tx.rows = [][]any{{"trade-1", "0", "1", pgtype.Timestamptz{}, "0", ""}}
	run(tx, ErrInvalid)
	r.Channel = hedge.Manual
	r.Authorized = true
	r.ExpectedVersion = 2
	run(mockReceipt(t, receiptRead[:3]...), ErrConflict)
	r.Authorized = false
	run(mockReceipt(t), ErrInvalid)
}

func TestReceiptProofHistory(t *testing.T) {
	r := receiptExample(t)
	prior := mockReceipt(t, slices.Concat(receiptRead, []string{"RecordHedgeReport"})...)
	prior.values["LockDispatch"] = []any{int64(11), int64(23), int64(1), "external-1", "0.4", "CANCELED", false, "CANCELED", "0.4"}
	prior.rows = [][]any{{"trade-1", "0.4", "100", pgtype.Timestamptz{Time: sampleTime, Valid: true}, "0.04", "USDT"}}
	a, err := New(prior).RecordHedgeReport(t.Context(), r)
	if err != nil || a.Outcome != hedge.Duplicate || len(a.Fresh) != 0 || len(prior.steps) != 0 {
		t.Fatal(a, err, prior.steps)
	}
	cross := mockReceipt(t, slices.Concat(receiptRead, []string{"OtherTradeOwner", "RecordHedgeReport"})...)
	cross.values["OtherTradeOwner"] = []any{true}
	a, err = New(cross).RecordHedgeReport(t.Context(), r)
	if err != nil || a.Outcome != hedge.Alert || !a.Review || a.Reason != "TRADE_OWNER" || len(cross.steps) != 0 {
		t.Fatal(a, err, cross.steps)
	}
}
