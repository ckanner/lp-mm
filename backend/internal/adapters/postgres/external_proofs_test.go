package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

var externalLock = []string{"ExternalIntent", "LockHedgePlan", "LockDispatch", "BookedTrades"}
var externalRead = slices.Concat(externalLock, []string{"ExternalSummary", "ExternalSources", "ExternalHolds"})
var externalWrite = slices.Concat(externalLock, []string{"LatestExternalProof"}, receiptPost)

type proofTx struct {
	*hedgeTx
	bySQL map[string][][]any
}

func (tx *proofTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, opts)
	return tx, err
}
func (tx *proofTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s := tx.take(sql, args)
	return &riskRows{data: tx.bySQL[s.name]}, s.err
}
func proofFixture(t *testing.T, names ...string) *proofTx {
	tx := &proofTx{hedgeTx: mockReceipt(t, names...), bySQL: map[string][][]any{"ExternalHolds": {{"BTC", "0.9", "0"}}, "ExternalSources": {{"abc", "proof-0"}}}}
	r := receiptExample(t)
	data, err := encodeProof(r.Evidence.Order, r.Evidence, r.Fills)
	if err != nil {
		t.Fatal(err)
	}
	tx.values["ExternalIntent"] = []any{r.Instrument, r.Trigger}
	tx.values["ExternalSummary"] = []any{"SENDING", "0.9", "PENDING_CHECK", sampleTime.UnixMicro(), "proof", sampleTime.UnixMicro(), false, sampleTime.Add(time.Second).UnixMicro(), data}
	tx.values["LatestExternalProof"] = []any{"proof", "source", data}
	return tx
}
func (tx *proofTx) checkProof(t *testing.T, want error, exec func(*Facts) error) {
	t.Helper()
	err := New(tx).WithinFacts(t.Context(), exec)
	if !errors.Is(err, want) || len(tx.steps) != 0 || (tx.commit == 1) != (want == nil) {
		t.Fatal(err, want, tx.steps, tx.commit)
	}
}
func TestExternalRead(t *testing.T) {
	id := "H-11"
	var s ExternalSnapshot
	read := func(f *Facts) error {
		var err error
		s, err = f.ExternalReview(t.Context(), riskKey.Entity, id)
		return err
	}
	proofFixture(t, externalRead...).checkProof(t, nil, read)
	if s.AsOf != sampleTime.Add(time.Second) || s.OrderID != id || s.Quantity != "0.9" || s.Side != "SELL" || s.Version != 1 || s.LastReportAt != sampleTime || s.VerifiedAt != sampleTime ||
		s.FillProof["abc"] != "proof-0" || s.Proof != "proof" || len(s.Holds) != 1 || s.Holds[0].Held.String() != "0.9" {
		t.Fatal(s)
	}
	for j := range externalRead {
		tx := proofFixture(t, externalRead...)
		tx.failed(j, io.EOF)
		tx.checkProof(t, io.EOF, read)
	}
	tx := proofFixture(t, externalRead...)
	tx.bySQL["ExternalHolds"][0][2] = "bad"
	tx.checkProof(t, ErrInvalid, read)
	id = "H-12"
	proofFixture(t, externalLock...).checkProof(t, ErrConflict, read)
	for _, id = range []string{"H-0", "H-011", "11", "H-abc", "H--4"} {
		proofFixture(t).checkProof(t, ErrInvalid, read)
	}
}
func TestExternalVerify(t *testing.T) {
	r := receiptExample(t)
	ref := "proof"
	id := "H-11"
	var result Result
	verify := func(f *Facts) error {
		var err error
		result, err = f.VerifyExternal(t.Context(), r.Entity, "source", id, ref, r.Evidence, r.Fills)
		return err
	}
	names := slices.Concat(externalLock, []string{"SaveExternalProof"})
	proofFixture(t, names...).checkProof(t, nil, verify)
	if result.ID != 17 || result.Replay {
		t.Fatal(result)
	}
	tx := proofFixture(t, slices.Concat(names, []string{"MatchExternalProof"})...)
	tx.steps[len(names)-1].err = pgx.ErrNoRows
	tx.checkProof(t, nil, verify)
	if !result.Replay || result.ID != 17 {
		t.Fatal(result)
	}
	r.Fills = nil
	proofFixture(t, externalLock...).checkProof(t, ErrConflict, verify)
	id = "bad"
	proofFixture(t).checkProof(t, ErrInvalid, verify)
	ref = ""
	proofFixture(t).checkProof(t, ErrInvalid, verify)
}
func TestExternalReviewAuthority(t *testing.T) {
	ref, actor, id, version := "proof", "operator", "H-11", int64(1)
	var a hedge.Assessment
	review := func(f *Facts) error {
		var err error
		a, err = f.ReviewExternal(t.Context(), riskKey.Entity, actor, id, ref, version)
		return err
	}
	proofFixture(t, externalWrite...).checkProof(t, nil, review)
	if a.Outcome != hedge.Applied || len(a.Fresh) != 1 || a.Filled.String() != "0.4" || a.Version != 17 {
		t.Fatal(a)
	}
	for j := range externalWrite {
		tx := proofFixture(t, externalWrite...)
		tx.failed(j, io.EOF)
		tx.checkProof(t, io.EOF, review)
		if len(a.Fresh) != 0 || a.Version != 0 {
			t.Fatal(a)
		}
	}
	txStale := proofFixture(t, receiptRead[:3]...)
	txStale.verify(t, ErrConflict, func(f *Facts) error {
		r := receiptExample(t)
		r.Channel = hedge.Manual
		r.ExpectedVersion = 8
		r.Authorized = true
		// The second check on the receipt write path must still reject stale authority.
		return f.saveHedgeReport(t.Context(), r, &a)
	})
	lookup := externalWrite[:len(externalLock)+1]
	tx := proofFixture(t, lookup...)
	tx.failed(len(lookup)-1, pgx.ErrNoRows)
	tx.checkProof(t, ErrConflict, review)
	tx = proofFixture(t, lookup...)
	tx.values["LatestExternalProof"][2] = []byte("bad")
	tx.checkProof(t, ErrInvalid, review)
	actor = "source"
	proofFixture(t, lookup...).checkProof(t, ErrConflict, review)
	actor, ref = "operator", "older"
	proofFixture(t, lookup...).checkProof(t, ErrConflict, review)
	version = 2
	proofFixture(t, externalLock...).checkProof(t, ErrConflict, review)
	id = "bad"
	proofFixture(t).checkProof(t, ErrInvalid, review)
	version = 0
	proofFixture(t).checkProof(t, ErrInvalid, review)
}
func TestExternalProofCodec(t *testing.T) {
	r := receiptExample(t)
	o := r.Evidence.Order
	r.Evidence.At = sampleTime.Add(time.Nanosecond)
	if _, err := encodeProof(o, r.Evidence, r.Fills); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	r.Evidence.At = sampleTime
	r.Fills[0].TradeID = "bad id"
	if _, err := encodeProof(o, r.Evidence, r.Fills); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	a := r.Fills[0]
	a.TradeID = "a"
	a.Quantity = decimalValue(t, "0.2")
	a.Fee = amount.Decimal{}
	b := a
	b.TradeID = "b"
	doc, err := encodeProof(o, r.Evidence, []venue.Fill{b, a, b})
	if err != nil {
		t.Fatal(err)
	}
	e, fills, err := decodeProof(o, doc)
	if err != nil || e != r.Evidence || len(fills) != 2 || fills[0].TradeID != "a" || fills[0].FeeAsset != "" {
		t.Fatal(err, e, fills)
	}
	for _, raw := range []string{"{}", `{"Filled":"1","Trades":[{"Qty":"-1"}]}`} {
		if _, _, err = decodeProof(o, []byte(raw)); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
}

func TestExternalReviewPreview(t *testing.T) {
	r := receiptExample(t)
	var c ops.ReviewCase
	read := func(f *Facts) error {
		s, err := f.ExternalReview(t.Context(), riskKey.Entity, "H-11")
		c = opReviewCase(s)
		return err
	}
	tx := proofFixture(t, externalRead...)
	r.Evidence.At = sampleTime.Add(432123 * time.Microsecond)
	doc, err := encodeProof(r.Evidence.Order, r.Evidence, r.Fills)
	if err != nil {
		t.Fatal(err)
	}
	tx.values["ExternalSummary"][8] = doc
	tx.checkProof(t, nil, read)
	if c.ClientID != r.Evidence.Order.Key.ClientID || c.Confirmed != "0" || len(c.Fills) != 0 ||
		c.Proof != "proof" || c.CheckedAt == nil || *c.CheckedAt != opTime(sampleTime) || c.Preview == nil {
		t.Fatal("booked and pending facts must remain independent")
	}
	p := c.Preview
	want := ops.ReviewFill{Comparison: "NEW", FillID: "trade-1", Price: "100", Quantity: "0.4", Fee: "0.04", FeeAsset: "USDT", At: opTime(sampleTime)}
	if p.RemoteID != "external-1" || p.Status != "CANCELED" || p.Filled != "0.4" || p.At != opTime(r.Evidence.At) ||
		len(p.Fills) != 1 || p.Fills[0] != want {
		t.Fatal("preview lost original identifiers, times or exact fee")
	}

	tx = proofFixture(t, externalRead...)
	v := tx.values["ExternalSummary"]
	v[4], v[5], v[8] = "", int64(0), []byte(nil)
	tx.checkProof(t, nil, read)
	if c.ClientID != r.Evidence.Order.Key.ClientID || c.Preview != nil || c.Proof != "" || c.CheckedAt != nil {
		t.Fatal("missing proof must not synthesize an observation")
	}
	for _, change := range []func([]any){
		func(v []any) { v[4] = "" },
		func(v []any) { v[5] = int64(-1) },
		func(v []any) { v[5] = int64(0) },
		func(v []any) { v[8] = []byte(nil) },
		func(v []any) { v[8] = []byte("bad") },
	} {
		tx = proofFixture(t, externalRead...)
		change(tx.values["ExternalSummary"])
		tx.checkProof(t, ErrInvalid, read)
		if c.Preview != nil || c.ClientID != "" {
			t.Fatal("partial return after proof error")
		}
	}
}

func TestExternalProofDocument(t *testing.T) {
	r := receiptExample(t)
	o := r.Evidence.Order
	raw, err := encodeProof(o, r.Evidence, r.Fills)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*proofDocument){
		func(d *proofDocument) { d.Remote = "" },
		func(d *proofDocument) { d.Filled = "0.40" },
		func(d *proofDocument) { d.Trades[0].Fee = "0" },
		func(d *proofDocument) { d.Trades = append(d.Trades, d.Trades[0]) },
	} {
		var d proofDocument
		if json.Unmarshal(raw, &d) != nil {
			t.Fatal("proof fixture")
		}
		change(&d)
		if _, _, e := decodeProof(o, asJSON(d)); !errors.Is(e, ErrInvalid) {
			t.Fatal("accepted a noncanonical proof", e)
		}
	}
	for _, bad := range [][]byte{
		append(slices.Clone(raw), raw...), append([]byte("{\"extra\":true,"), raw[1:]...),
		bytes.Replace(raw, []byte("\"Reason\":\"\","), nil, 1),
		bytes.Replace(raw, []byte("\"Status\""), []byte("\"status\""), 1),
	} {
		if _, _, e := decodeProof(o, bad); !errors.Is(e, ErrInvalid) {
			t.Fatal("accepted unexpected proof content")
		}
	}
}

func TestExternalPreviewComparison(t *testing.T) {
	f := receiptExample(t).Fills[0]
	f.At = sampleTime.Truncate(time.Millisecond).Add(time.Microsecond)
	caseWith := func(old, candidate venue.Fill, want string) {
		t.Helper()
		s := ExternalSnapshot{Fills: []venue.Fill{old}, preview: &pendingReport{fills: []venue.Fill{candidate}}}
		result := opReviewCase(s)
		if got := result.Preview.Fills[0].Comparison; got != want {
			t.Fatalf("want %s, got %s", want, got)
		}
	}
	caseWith(f, f, "SAME")
	for _, change := range []func(*venue.Fill){
		func(x *venue.Fill) { x.At = x.At.Add(time.Microsecond) },
		func(x *venue.Fill) { x.OrderID += "-other" },
		func(x *venue.Fill) { x.Key.Account += "-other" },
		func(x *venue.Fill) { x.Fee = x.Quantity },
		func(x *venue.Fill) { x.FeeAsset = "BTC" },
		func(x *venue.Fill) { x.Price = x.Quantity },
		func(x *venue.Fill) { x.Quantity = x.Price },
	} {
		other := f
		change(&other)
		if opTime(other.At) != opTime(f.At) {
			t.Fatal("time difference must be invisible at millisecond precision")
		}
		caseWith(f, other, "DIFFERENT")
	}
	f.Fee = amount.Decimal{}
	other := f
	other.FeeAsset = "BTC"
	other.At = other.At.In(time.FixedZone("offset", 8*3600))
	caseWith(f, other, "SAME")
}
