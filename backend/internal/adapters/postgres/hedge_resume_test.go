package postgres

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// One ended order at report 6. Its case is version 7.
func endedFixture(t *testing.T, state, filled string, names ...string) *proofTx {
	t.Helper()
	tx := proofFixture(t, names...)
	tx.values["ClaimOperation"] = []any{int64(1), orderUS, false}
	tx.values["LockDispatch"] = []any{int64(11), int64(6), int64(0), "external-1", filled, state, false, state, filled}
	tx.values["ExternalSummary"] = []any{state, "0", "CONFIRMED", sampleTime.UnixMicro(), "", int64(0), false, sampleTime.UnixMicro(), []byte(nil)}
	tx.values["HedgeResumption"] = []any{true, false, []string(nil)}
	tx.values["ConfirmHedgeEnding"] = []any{int64(11)}
	if filled != "0" {
		tx.rows = [][]any{{"trade-1", filled, "100", pgtype.Timestamptz{Time: sampleTime, Valid: true}, "0.04", "USDT"}}
	}
	return tx
}

func TestHedgeResume(t *testing.T) {
	s := opAdmin()
	s.Entity, s.Grants = riskKey.Entity, []string{"EXTERNAL_READ", "RESUME_SENDING"}
	good := ops.HedgeResume{OperationID: "resume", ExternalID: "H-11", ExpectedVersion: "7", Terminal: "CANCELED", Filled: "0.4", Reason: "checked the original order"}
	read := slices.Concat([]string{"ClaimOperation"}, externalRead, []string{"HedgeResumption"})
	full := slices.Concat(read, []string{"ConfirmHedgeEnding", "WakeHedgePosition", "SaveOperation"})
	var got ops.Receipt
	run := func(tx *proofTx, who ops.Operator, c ops.HedgeResume, code string, want error) {
		t.Helper()
		if code != "" {
			want = errors.New("matched " + code)
		}
		tx.checkProof(t, want, func(f *Facts) error {
			var err error
			got, err = f.WriteOperations(t.Context(), who, c)
			if err != nil && err.Error() == code {
				return want
			}
			return err
		})
	}
	for _, end := range [][2]string{{"CANCELED", "0.4"}, {"CANCELED", "0"}, {"REJECTED", "0"}, {"FILLED", "0.9"}} {
		c := good
		c.Terminal, c.Filled = end[0], end[1]
		run(endedFixture(t, end[0], end[1], full...), s, c, "", nil)
		current := got.Current.(ops.ReviewCase)
		if got.Status != "APPLIED" || got.Audit.Kind != "HEDGE_RESUME" || got.Audit.Section != "external" || got.Audit.ResourceID != "H-11" || got.Audit.Version != "7" ||
			got.Audit.OldValue != end[0] || got.Audit.NewValue != "RESUMED" || got.Audit.Actor != s.Actor ||
			current.Revision != "7" || current.Confirmed != end[1] || *current.Resume != (ops.ReviewResume{Status: "CONFIRMED", Terminal: end[0]}) {
			t.Fatal("confirmation lost the order, version or final state", got.Audit, current)
		}
	}
	for j := range full {
		tx := endedFixture(t, "CANCELED", "0.4", full...)
		tx.failed(j, io.EOF)
		run(tx, s, good, "", io.EOF)
	}

	// Refusals before the order is read.
	reader, staff, narrow := s, s, s
	reader.Grants, staff.TradingLead, narrow.AllParties = []string{"EXTERNAL_READ", "EXTERNAL_REVIEW"}, false, false
	run(proofFixture(t), reader, good, "FORBIDDEN", nil)
	blind := s
	blind.Grants = []string{"RESUME_SENDING"}
	run(proofFixture(t), blind, good, "FORBIDDEN", nil)
	for _, who := range []ops.Operator{staff, narrow} {
		run(endedFixture(t, "CANCELED", "0.4", "ClaimOperation"), who, good, "FORBIDDEN", nil)
	}
	for _, change := range []func(*ops.HedgeResume){
		func(c *ops.HedgeResume) { c.ExpectedVersion = "0" },
		func(c *ops.HedgeResume) { c.Filled = "-0.4" },
		func(c *ops.HedgeResume) { c.ExternalID = "H-011" },
	} {
		c := good
		change(&c)
		run(endedFixture(t, "CANCELED", "0.4", "ClaimOperation"), s, c, "INVALID_CONFIG", nil)
	}

	// Refusals against what the order says now.
	unread := read[:len(read)-1]
	for _, tc := range []struct {
		name, code string
		steps      []string
		change     func(*proofTx, *ops.HedgeResume)
	}{
		{"older version", "VERSION_CONFLICT", read, func(_ *proofTx, c *ops.HedgeResume) { c.ExpectedVersion = "6" }},
		{"later version", "VERSION_CONFLICT", read, func(_ *proofTx, c *ops.HedgeResume) { c.ExpectedVersion = "8" }},
		{"other end", "EVIDENCE_MISMATCH", read, func(_ *proofTx, c *ops.HedgeResume) { c.Terminal = "REJECTED" }},
		{"other quantity", "EVIDENCE_MISMATCH", read, func(_ *proofTx, c *ops.HedgeResume) { c.Filled = "0.5" }},
		{"no reply yet", "TERMINAL_UNCONFIRMED", unread, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["ExternalSummary"][0] = "SENDING" }},
		{"still open", "TERMINAL_UNCONFIRMED", unread, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["ExternalSummary"][0] = "PARTIAL" }},
		{"never short", "TERMINAL_UNCONFIRMED", read, func(tx *proofTx, _ *ops.HedgeResume) {
			tx.values["ExternalSummary"][0] = "FILLED"
			tx.failed(len(read)-1, pgx.ErrNoRows)
		}},
		{"disputed", "TERMINAL_UNCONFIRMED", read, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["LockDispatch"][6] = true }},
		{"escalated", "TERMINAL_UNCONFIRMED", read, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["ExternalSummary"][6] = true }},
		{"incomplete", "TERMINAL_UNCONFIRMED", read, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["HedgeResumption"][0] = false }},
		{"repeated", "ALREADY_RESUMED", read, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["HedgeResumption"][1] = true }},
		{"own review", "SECOND_REVIEWER_REQUIRED", read, func(tx *proofTx, _ *ops.HedgeResume) { tx.values["HedgeResumption"][2] = []string{"second", s.Actor} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, c := endedFixture(t, "CANCELED", "0.4", tc.steps...), good
			tc.change(tx, &c)
			run(tx, s, c, tc.code, nil)
		})
	}
	other := endedFixture(t, "CANCELED", "0.4", full...)
	other.values["HedgeResumption"][2] = []string{"second", "third"}
	run(other, s, good, "", nil)

	// The receipt answers a lost reply, for as long as the authority lasts.
	m, err := opAction(s, good)
	if err != nil {
		t.Fatal(err)
	}
	saved := rowOf("ReadOperation", m.action, m.digest, int64(9), "", "", "", true, asJSON(got), false)
	replay := []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), saved}
	opSuccess(t, replay, opWrite(t, s, good))
	changed := good
	changed.Filled = "0.5"
	opFail(t, replay, opWrite(t, s, changed), "OPERATION_MISMATCH")
	changed = good
	changed.ExternalID = "H-12"
	opFail(t, replay, opWrite(t, s, changed), "OPERATION_MISMATCH")
	q := ops.Query{Resource: "operations", ID: good.OperationID}
	opSuccess(t, []sqlStep{saved}, opRead(t, s, q))
	for _, who := range []ops.Operator{reader, staff, narrow, blind} {
		opFail(t, []sqlStep{saved}, opRead(t, who, q), "FORBIDDEN")
	}
}

// Until every fact about an ended order adds up again, it asks for a check
// instead of a confirmation.
func TestHedgeResumeUnsettled(t *testing.T) {
	for _, settled := range []bool{true, false} {
		tx := endedFixture(t, "CANCELED", "0.4", slices.Concat(externalRead, []string{"HedgeResumption"})...)
		tx.values["HedgeResumption"][0] = settled
		var c ops.ReviewCase
		tx.checkProof(t, nil, func(f *Facts) error {
			s, err := f.ExternalReview(t.Context(), riskKey.Entity, "H-11")
			c = opReviewCase(s)
			return err
		})
		if (c.State == "CANCELLED") != settled || (c.Resume != nil) != settled || (c.State == "UNVERIFIED") == settled {
			t.Fatal("wrong state for the operator", settled, c)
		}
	}
}

func TestRestoreHedgeEndings(t *testing.T) {
	ctx := t.Context()
	if missing, err := New(mockHedge(t)).RestoreHedgeEndings(ctx, ""); missing != nil || !errors.Is(err, ErrInvalid) {
		t.Fatal(missing, err)
	}
	for _, tc := range []struct{ query, commit, want error }{{}, {query: io.EOF, want: io.EOF}, {commit: io.EOF, want: ErrCommitUnknown}} {
		tx := mockHedge(t, "RestoreHedgeEndings")
		tx.rows, tx.steps[0].err, tx.commitErr = [][]any{{int64(11)}, {int64(12)}}, tc.query, tc.commit
		missing, err := New(tx).RestoreHedgeEndings(ctx, "desk")
		if !errors.Is(err, tc.want) || len(tx.steps) != 0 || tc.want == nil && !slices.Equal(missing, []int64{11, 12}) || tc.want != nil && missing != nil {
			t.Fatal(tc, missing, err)
		}
	}
}

func TestEndedHedgeAlert(t *testing.T) {
	var v ops.Risk
	step := rowOf("RiskFrame", orderUS, orderUS+1000, false, []byte(`{"Asset":"USD","Ended":[
 {"ID":11,"Shared":true,"Pair":"BTC/USDT","State":"CANCELED","Filled":"0.4","Quantity":"0.9","SinceUS":`+opNumber(orderUS-5000)+`},
 {"ID":12,"Shared":true,"Pair":"ETH/USDT","State":"REJECTED","Filled":"0","Quantity":"2","SinceUS":`+opNumber(orderUS-4000)+`},
 {"ID":13,"Shared":true,"Pair":"ETH/USDT","State":"FILLED","Filled":"2","Quantity":"2","SinceUS":`+opNumber(orderUS-3000)+`},
 {"ID":14,"Shared":false,"Pair":"USDT/USD","State":"CANCELED","Filled":"1","Quantity":"2","SinceUS":`+opNumber(orderUS-3000)+`},
 {"ID":15,"Shared":true,"Pair":"USDT/USD","State":"CANCELED","Filled":"1","Quantity":"2","SinceUS":`+opNumber(orderUS-3000)+`}],
 "Stalled":[{"Pair":"BTC/USDT","Withdrawn":5,"SinceUS":`+opNumber(orderUS-2000)+`},{"Pair":"USDT/USD","Withdrawn":6,"SinceUS":`+opNumber(orderUS-2000)+`}]}`), []byte("[]"), []byte("[]"), []byte("[]"))
	runSQL(t, []sqlStep{step}, func(f *Facts) error { var e error; v, e = f.readRiskFrame(t.Context(), "desk", true); return e }, nil)
	if len(v.Alerts) != 7 || v.Alerts[0].ID != "HR-11" || v.Alerts[0].Reference != "H-11" || v.Alerts[0].Source != "BTC/USDT" || v.Alerts[0].ObservedOnly || v.Alerts[0].Since != opStamp(orderUS-5000) ||
		!strings.Contains(v.Alerts[0].Text, "外单 H-11 已撤余，成交 0.4 / 0.9") || !strings.Contains(v.Alerts[1].Text, "外单 H-12 被拒，成交 0 / 2") {
		t.Fatal("the operator cannot find the order that stopped quotes", v.Alerts)
	}
	if !strings.Contains(v.Alerts[2].Text, "外单 H-13 撤余后补记为全部成交，成交 2 / 2") {
		t.Fatal("an end completed by late fills is not named", v.Alerts[2])
	}
	if x := v.Alerts[5]; x.ID != "HW-BTC-USDT" || x.Source != "BTC/USDT" || x.Reference != "HEDGE_STALLED" || x.ObservedOnly || x.Since != opStamp(orderUS-2000) || !strings.Contains(x.Text, "连续 5 次") {
		t.Fatal("nobody is told why quotes stopped", x)
	}
	// Only what stops the institutions may say so. A withdrawn conversion never does.
	const both, one, stalled, apart = "。报价与对冲已停，", "。兑换对冲已停，机构报价不受影响，", "报价与下单已停，", "机构报价与下单不受影响，"
	for i, want := range []string{both, both, both, one, both, "对冲连续 5 次在发送前撤回，敞口仍在。" + stalled, "兑换对冲连续 6 次在发送前撤回，敞口仍在。" + apart} {
		if !strings.Contains(v.Alerts[i].Text, want) {
			t.Fatal("an alert names the wrong desk as stopped", want, v.Alerts[i])
		}
	}
}
