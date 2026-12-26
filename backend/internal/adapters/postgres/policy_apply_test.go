package postgres

import (
	"slices"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/jackc/pgx/v5"
)

func TestBoardSignedImport(t *testing.T) {
	b, _ := frameFixture(t)
	v := b.Profile.Approval
	importRun := func(f *Facts) error { _, e := f.ApprovePolicyBoard(t.Context(), v); return e }
	orderRun(t, frameSteps(b), importRun, ErrConflict)
	b.Profile = board.Runtime{}
	opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(1))), importRun)
	v.Sources[0].Account = "other"
	orderRun(t, frameSteps(b), importRun, ErrInvalid)
	v.UntilUS = orderUS
	orderRun(t, frameSteps(b), importRun, ErrInvalid)
	v.Entity = "!"
	orderRun(t, nil, importRun, ErrInvalid)
	proof := board.ResumeProof{CapturedUS: orderUS, VerifiedUS: orderUS, Fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Entity: "desk", Revision: 2, Proof: "local", Verifier: "reviewer", Writer: "new", Nodes: []string{"b", "a"}, UntilUS: nextHour}
	run := func(f *Facts) error { _, e := f.ApproveBoardResume(t.Context(), proof); return e }
	capture := func(f *Facts) error {
		cut, e := f.CaptureBoardResume(t.Context(), proof.Entity, proof.Revision)
		if e == nil && (cut.Fingerprint != proof.Fingerprint || cut.CapturedUS != orderUS || string(cut.Facts) != "{}") {
			t.Fatal(cut)
		}
		return e
	}
	opSuccess(t, []sqlStep{rowOf("CaptureResumeCut", proof.Fingerprint, orderUS, []byte("{}"))}, capture)
	opSuccess(t, []sqlStep{countOf("LimitResume", 1), countOf("LockResumeFacts", 1), rowOf("AddResumeProof", int64(2))}, run)
	proof.Nodes = []string{"a", "b", "a"}
	orderRun(t, nil, run, ErrInvalid)
}
func prepareBoard(t *testing.T, s ops.Operator, x board.Command) transactionCase {
	t.Helper()
	p, e := board.Prepare(s.Entity, x)
	if e != nil {
		t.Fatal(e)
	}
	return func(f *Facts) error { _, e := f.ApplyPolicyBoard(t.Context(), s, p); return e }
}
func TestBoardSwitchAccess(t *testing.T) {
	_, s := frameFixture(t)
	halt := board.Halt{OperationID: "stop", Reason: "emergency"}
	limited := s
	limited.TradingLead = false
	opFail(t, nil, prepareBoard(t, limited, halt), "FORBIDDEN")
	steps := []sqlStep{countOf("EnsureExecutionLock", 1), rowOf("LockExecution", "desk"), sqlError("ExecutionCommand", pgx.ErrNoRows), rowOf("AppendExecution", int64(2), orderUS)}
	for _, prior := range []bool{true, false} {
		opSuccess(t, append(slices.Clone(steps), rowOf("PriorBoardSwitch", prior)), prepareBoard(t, s, halt))
	}
	resume := board.Resume{OperationID: "run", ExpectedVersion: "2", Proof: "verified", Reason: "new lease"}
	proof := func(end int64) sqlStep { return rowOf("FindResumeProof", "newwriter", []string{"a"}, end) }
	opSuccess(t, append([]sqlStep{countOf("LimitResume", 1), countOf("LockResumeFacts", 1), proof(nextHour)}, steps...), prepareBoard(t, s, resume))
	opFail(t, append([]sqlStep{countOf("LimitResume", 1), countOf("LockResumeFacts", 1), proof(orderUS)}, steps...), prepareBoard(t, s, resume), "VERSION_CONFLICT")
	restore := board.Restore{OperationID: "restore", Instrument: riskKey.Instrument, ExpectedVersion: "5", PositionVersion: "0", Reason: "verified"}
	pos := mockRiskForOrder()
	pos[6], pos[7] = true, int64(5)
	opsSteps := append([]sqlStep{rowOf("HedgeClock", orderUS)}, orderPosition()...)
	opsSteps[len(opsSteps)-1] = rowOf("LockRiskPosition", pos...)
	opSuccess(t, append(opsSteps, rowOf("RecordRiskAction", int64(7))), prepareBoard(t, s, restore))
	restore.Instrument = "ETH/USDT"
	opFail(t, nil, prepareBoard(t, s, restore), "FORBIDDEN")
}
func boardChange(t *testing.T, b boardFrame, s ops.Operator, kind, value string) board.Change {
	t.Helper()
	v := lookupRule(t, b, s, kind)
	x := board.Change{OperationID: "local", ResourceID: v.ResourceID, ExpectedVersion: v.Version, OldValue: v.Value, Value: value, Reason: "checked"}
	rows, e := b.rows(s, ops.Query{Resource: "rules", ID: v.ResourceID})
	if e != nil {
		t.Fatal(e)
	}
	if d := rows.([]board.Rule)[0].Detail; d != nil {
		x.DetailFingerprint = d.Fingerprint
	}
	return x
}
func TestBoardWriteVersionAndPrivileges(t *testing.T) {
	b, s := frameFixture(t)
	c := boardChange(t, b, s, "LONG_BAND", "0.2")
	saved := rowOf("SaveBoardPolicy", int64(2))
	opSuccess(t, append(frameSteps(b), saved), prepareBoard(t, s, c))
	limited := s
	limited.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == c.ResourceID })
	opFail(t, nil, prepareBoard(t, limited, c), "FORBIDDEN")
	invalid := c
	invalid.ResourceID = "resource"
	opFail(t, frameSteps(b), prepareBoard(t, s, invalid), "NOT_FOUND")
	invalid = c
	invalid.OldValue = "0.3"
	opFail(t, frameSteps(b), prepareBoard(t, s, invalid), "VERSION_CONFLICT")
	invalid = c
	invalid.ExpectedVersion = "2"
	opFail(t, frameSteps(b), prepareBoard(t, s, invalid), "VERSION_CONFLICT")
	invalid = c
	invalid.Value = "0.03"
	opFail(t, frameSteps(b), prepareBoard(t, s, invalid), "INVALID_CONFIG")
	invalid.Value = "3"
	opFail(t, frameSteps(b), prepareBoard(t, s, invalid), "INVALID_CONFIG")
	b.Profile.Blocked = true
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "FORBIDDEN")
	b.Profile.Blocked = false
	b.Resources[1].Policy = asJSON(12)
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	b.Resources[1].Kind = "UNKNOWN"
	if lookupRule(t, b, s, "UNKNOWN").Name != "UNKNOWN" || b.one("unknown", "", "").Version != 0 {
		t.Fatal("missing field")
	}
}

// The fixture asks 100 dollars and buffers it by five percent.
func TestBoardBandLimit(t *testing.T) {
	for _, tc := range []struct {
		name, kind, value string
		long, short       string
		silent, ok        bool
		notice            string
	}{
		{"widen at the limit", "LONG_BAND", "0.2", "21", "200", false, true, ""},
		{"widen past the buffer", "LONG_BAND", "0.2", "20.99", "200", false, false, ""},
		{"own side", "SHORT_BAND", "0.2", "1", "21", false, true, ""},
		{"short past the buffer", "SHORT_BAND", "0.2", "200", "20.99", false, false, ""},
		{"lower the limit", "LONG_USD", "15", "200", "1", false, true, ""},
		{"lower it below the band", "LONG_USD", "3", "200", "200", false, true, board.BandTightened},
		{"short limit below the band", "SHORT_USD", "3", "200", "200", false, true, board.BandTightened},
		{"widen without a price", "LONG_BAND", "0.2", "200", "200", true, false, ""},
		{"lower the limit without a price", "SHORT_USD", "150", "200", "200", true, true, board.BandTightened},
		{"narrow without a price", "LONG_BAND", "0.02", "1", "1", true, true, ""},
		{"raise the limit without a price", "SHORT_USD", "3", "1", "1", true, true, ""},
		{"unrelated without a price", "LONG_WAIT", "15", "1", "1", true, true, ""},
		{"unrelated quantity", "MINIMUM", "0.02", "1", "1", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, s := frameFixture(t)
			b.Profile.Limits[0].LongUSD, b.Profile.Limits[0].ShortUSD = tc.long, tc.short
			if tc.silent {
				b.RouteBooks = nil
			}
			p, e := board.Prepare(s.Entity, boardChange(t, b, s, tc.kind, tc.value))
			if e != nil {
				t.Fatal(e)
			}
			c := func(f *Facts) error {
				v, e := f.ApplyPolicyBoard(t.Context(), s, p)
				if v.Notice != "" && e != nil || e == nil && v.Notice != tc.notice {
					t.Error("wrong notice", v.Notice)
				}
				return e
			}
			if tc.ok {
				opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(2))), c)
			} else {
				opFail(t, frameSteps(b), c, "INVALID_CONFIG")
			}
		})
	}
	for _, tc := range []struct {
		long, short string
		silent, ok  bool
	}{{"10.5", "10.5", false, true}, {"10.49", "200", false, false}, {"200", "10.49", false, false}, {"1", "1", true, true}} {
		b, _ := frameFixture(t)
		v := b.Profile.Approval
		v.Limits[0].LongUSD, v.Limits[0].ShortUSD = tc.long, tc.short
		b.Profile = board.Runtime{}
		if tc.silent {
			b.RouteBooks = nil
		}
		run := func(f *Facts) error { _, e := f.ApprovePolicyBoard(t.Context(), v); return e }
		if tc.ok {
			opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(1))), run)
		} else {
			orderRun(t, frameSteps(b), run, ErrInvalid)
		}
	}
}

// An FX leg has a limit and no buffer. Only a band wider than the approved one
// waits for a price, so a renewal and an emergency cut always get through.
func TestBoardImportAgainstApproved(t *testing.T) {
	set := func(l board.Limit, long, short, usd string) board.Limit {
		l.LongBand, l.ShortBand, l.LongUSD, l.ShortUSD = long, short, usd, usd
		return l
	}
	for _, tc := range []struct {
		name               string
		approved, price    string
		long, short, limit string
		ok                 bool
	}{
		{"currency without a band", "", "1.12", "0", "0", "200", true},
		{"currency at the plain price", "", "1.12", "100", "0", "112", true},
		{"currency above it", "", "1.12", "0", "100.01", "112", false},
		{"currency before its feed", "", "", "100", "100", "1", true},
		{"renewed after a rally", "100", "1.5", "100", "100", "112", true},
		{"emergency cut", "100", "1.5", "50", "0", "1", true},
		{"emergency cut without a price", "100", "", "50", "50", "1", true},
		{"wider and fits", "100", "1.12", "110", "100", "123.2", true},
		{"wider long past the limit", "100", "1.12", "110", "100", "123.19", false},
		{"wider short past the limit", "100", "1.12", "100", "110", "123.19", false},
		{"wider without a price", "100", "", "110", "100", "200", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := frameFixture(t)
			fx := b.Profile.Limits[0]
			fx.Instrument, fx.LongLimit, fx.ShortLimit = "EUR/USD", "1000", "1000"
			var approved []board.Limit
			if tc.approved != "" {
				approved = []board.Limit{b.Profile.Limits[0], set(fx, tc.approved, tc.approved, "112")}
			}
			b.Profile.Limits = append(b.Profile.Limits, set(fx, tc.long, tc.short, tc.limit))
			delete(b.prices, "EUR")
			if tc.price != "" {
				v, err := amount.Parse(tc.price, 2)
				if err != nil {
					t.Fatal(err)
				}
				b.prices["EUR"] = v
			}
			if b.importable(approved) != tc.ok {
				t.Fatal("wrong decision")
			}
		})
	}
	b, _ := frameFixture(t)
	b.Profile.Limits[0].LongUSD = "1"
	v := b.Profile.Approval
	v.Expected = 1
	run := func(f *Facts) error { _, e := f.ApprovePolicyBoard(t.Context(), v); return e }
	opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(2))), run)
}
func TestBoardTradingEdits(t *testing.T) {
	b, s := frameFixture(t)
	for _, tc := range []struct{ kind, value, write string }{
		{"GLOBAL_BPS", "15", "AddTradingPolicy"}, {"MANUAL_BPS", "15", "AddTradingPolicy"}, {"QUOTE_TTL", "150", "AddTradingPolicy"},
		{"USD_SHORT", "150", "AddTradingPolicy"}, {"USD_LONG", "150", "AddTradingPolicy"}, {"CUSTOMER_BPS", "15", "AddTradingPolicy"},
		{"FIAT_ENABLED", "false", "AppendFiat"}, {"QUOTE_TEMPLATE", "next", "AddTradingPolicy"}, {"SINGLE_LIMIT", "150", "SetBudget"},
		{"PAIR_ENABLED", "false", "AppendInstrument"}, {"VENUE_ENABLED", "false", "AddTradingPolicy"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			c := boardChange(t, b, s, tc.kind, tc.value)
			opSuccess(t, append(policyWrite(frameSteps(b), tc.write), rowOf("SaveBoardPolicy", int64(2))), prepareBoard(t, s, c))
		})
	}
	for _, tc := range [][2]string{{"QUOTE_TEMPLATE", "bad"}, {"SINGLE_LIMIT", "50"}, {"USD_LONG", "0"}, {"PAIR_BPS", "bad"}, {"GLOBAL_BPS", "10000"}} {
		c := boardChange(t, b, s, tc[0], tc[1])
		opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	}
	b.Resources[4].Raw = "false"
	b.Profile.Sources[0].Enabled = "false"
	c := boardChange(t, b, s, "VENUE_ENABLED", "true")
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	c = boardChange(t, b, s, "QUOTE_TEMPLATE", "next")
	b.Resources[3].Policy = asJSON("invalid")
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	// The source writer must also reject malformed approved data when
	// exercised on its own, before any policy append or revision change.
	broken := boardField{original: b.Resources[3], Rule: board.Rule{Kind: "QUOTE_TEMPLATE"}}
	opFail(t, nil, func(f *Facts) error {
		_, err := f.changeBoardSource(t.Context(), s, b, broken, "next")
		return err
	}, "INVALID_CONFIG")
	b.Profile.Marks = nil
	c = boardChange(t, b, s, "GLOBAL_BPS", "15")
	opFail(t, frameSteps(b), prepareBoard(t, s, c), "INVALID_CONFIG")
	bad := boardField{original: b.Resources[1], Rule: board.Rule{Kind: "unknown"}}
	b, s = frameFixture(t)
	opFail(t, nil, func(f *Facts) error { _, e := f.changeBoardSource(t.Context(), s, b, bad, "15"); return e }, "FORBIDDEN")
}
func TestBoardAnchorUpdate(t *testing.T) {
	b, s := frameFixture(t)
	v := boardChange(t, b, s, "ANCHOR_RATE", "1.001")
	opSuccess(t, append(frameSteps(b), rowOf("SaveBoardPolicy", int64(2))), prepareBoard(t, s, v))
	m := orderFixture(t).product
	m.Settlement.PermitAnchor = true
	b.Resources[0].Symbol = "BTC/USD"
	b.Resources[0].Policy = asJSON(m)
	opSuccess(t, append(frameSteps(b), countOf("AppendInstrument", 1), rowOf("SaveBoardPolicy", int64(2))), prepareBoard(t, s, v))
	b.Resources[0].Policy = asJSON(20)
	opFail(t, frameSteps(b), prepareBoard(t, s, v), "INVALID_CONFIG")
}
func TestBoardLegacyUsesNewGate(t *testing.T) {
	b, s := frameFixture(t)
	x := b.Resources[1]
	c := ops.Change{OperationID: "change", ResourceID: x.ResourceID, ExpectedVersion: "1", Value: "15", Reason: "verified"}
	fn := func(f *Facts) error { _, e := f.opChange(t.Context(), s, c); return e }
	steps := append([]sqlStep{rowOf("OperationResource", asJSON(x))}, frameSteps(b)...)
	opSuccess(t, append(policyWrite(slices.Clone(steps), "AddTradingPolicy"), rowOf("SaveBoardPolicy", int64(2))), fn)
	c.Value = "70"
	opFail(t, steps, fn, "INVALID_CONFIG")
	c.Value = ""
	opFail(t, steps[:1], fn, "INVALID_CONFIG")
}
