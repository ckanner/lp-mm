package policyboard

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func TestCommandIdentity(t *testing.T) {
	c := Change{"op", "LONG_BAND-a", "1", "0", "1", "核实", ""}
	halt := Halt{"h", "手动停发"}
	resume := Resume{"r", "2", "proof", "恢复"}
	restore := Restore{"s", "BTC/USDT", "4", "0", "审核"}
	for i, x := range []Command{c, halt, resume, restore} {
		p, e := Prepare("desk", x)
		r, e2 := Prepare("desk", x)
		if e != nil || e2 != nil || p != r || p.Command() != x || p.CommandID() != x.CommandID() || p.Action() != []string{"RULE_MANAGE", "HALT", "RESUME_SENDING", "RESUME_RISK"}[i] || p.ReadGrant() != "CONFIG_READ" || p.Entity() != "desk" || p.Reason() == "" || len(p.Fingerprint()) != 64 || p.Expected() != []int64{1, 0, 2, 4}[i] || p.Position() != 0 {
			t.Fatal(p, e, e2)
		}
	}
	first, _ := Prepare("desk", c)
	c.OldValue = "2"
	other, _ := Prepare("desk", c)
	if first.Fingerprint() == other.Fingerprint() {
		t.Fatal("old value not bound")
	}
	for _, x := range []Command{nil, &c, Change{}, Change{"op", "id", "1", "0", "0", "approve", ""}, Halt{"bad", "\r"}, Halt{"bad", "a\u200fb"}, Resume{}, Resume{"a", "0", "ok", "r"}, Restore{}, Restore{"s", "BTC/USDT", "1", "-1", "r"}} {
		if _, e := Prepare("desk", x); e == nil {
			t.Fatalf("accepted %T", x)
		}
	}
	for _, v := range []string{"", "-1", "01", "9223372036854775807", "9.1", "9223372036854775"} {
		if Duration(v) >= 0 {
			t.Fatal(v)
		}
	}
}

const cut int64 = 1700000000000000
const pair = "BTC/USDT"

func sample() Runtime {
	return Runtime{Revision: 1, Actor: "lead", ChangedUS: cut, Approval: Approval{Entity: "desk", Verifier: "reviewer", Proof: "local", FromUS: cut - 1, UntilUS: cut + 500000,
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01",
		Sources: []Source{{Venue: "alpha", Instrument: pair, ExternalID: "e", Account: "demo", Inventory: "inventory", SpecUS: cut, Revision: 1, FeeRate: "0.01", FeeBasis: "QUOTE", TTLMS: "1000", Schedule: "all", Enabled: "true",
			Schedules: map[string]market.Policy{"all": {Enabled: true, TTL: time.Second, Hours: catalog.Calendar{Always: true}, MaxLevels: 5}}}},
		Limits: []Limit{{Instrument: pair, LongBand: "0", ShortBand: "0.2", LongLimit: "2", ShortLimit: "2", LongUSD: "200", ShortUSD: "200",
			Minimum: "0.1", MaxGrossUSD: "500", MaxLossUSD: "20", NormalTolerance: "0.01", ForcedTolerance: "0.1", MaxExcessMS: "2000", LongWaitMS: "0", ShortWaitMS: "0"}},
		Marks: []Mark{{pair, "1000"}}, Choices: map[string][]string{"id": {"0", "0.1"}}}}
}
func TestSigningChecks(t *testing.T) {
	r := sample()
	cfg, w, ok := r.Control(pair)
	if !ok || !r.Valid(cut) || cfg.MaxExcess != 2*time.Second || cfg.Short.Band.String() != "0.2" || w.Revision != 1 || r.Active("other", cut) || r.Active("desk", r.UntilUS) {
		t.Fatal(r)
	}
	if _, _, ok = r.Control("BTC/USD"); ok {
		t.Fatal("wrong symbol")
	}
	if _, ok = r.Source("alpha", pair, "demo", "inventory"); !ok {
		t.Fatal("missing route")
	}
	if _, ok = r.Source("alpha", pair, "stolen", "inventory"); ok {
		t.Fatal("incorrect account")
	}
	for i, change := range []func(*Runtime){
		func(r *Runtime) { r.Proof = "" },
		func(r *Runtime) { r.Blocked = true },
		func(r *Runtime) { r.DepegLower = "1.01" },
		func(r *Runtime) { r.DepegUpper = "0.99" },
		func(r *Runtime) { r.Limits[0].LongBand = "2.1" },
		func(r *Runtime) { r.Limits[0].ShortUSD = "0" },
		func(r *Runtime) { r.Limits[0].LongLimit = "" },
		func(r *Runtime) { r.Limits[0].MaxExcessMS = "0" },
		func(r *Runtime) { r.Limits[0].NormalTolerance = "0.1" },
		func(r *Runtime) { r.Limits[0].ForcedTolerance = "1" },
		func(r *Runtime) { r.Limits[0].MaxLossUSD = "1.00" },
		func(r *Runtime) { r.Limits = append(r.Limits, r.Limits[0]) },
		func(r *Runtime) { r.Sources[0].FeeBasis = "UNKNOWN" },
		func(r *Runtime) { r.Sources[0].SpecUS++ },
		func(r *Runtime) { r.Sources[0].Schedule = "missing" },
		func(r *Runtime) { r.Sources[0].Schedules["bad"] = market.Policy{} },
		func(r *Runtime) { r.Sources[0].FeeRate = "1" },
		func(r *Runtime) { r.Sources = append(r.Sources, r.Sources[0]) },
		func(r *Runtime) { r.Marks[0].BufferBPS = "-1" }, func(r *Runtime) { r.Marks[0].BufferBPS = "10000" }, func(r *Runtime) { r.Marks[0].Pair = "BTC" },
		func(r *Runtime) { r.Marks = append(r.Marks, r.Marks[0]) },
		func(r *Runtime) { r.Choices["id"] = nil },
		func(r *Runtime) { r.Choices["id"] = []string{"a", "a"} },
	} {
		v := sample()
		change(&v)
		if v.Valid(cut) {
			t.Fatal("unsafe", i)
		}
	}
	p := r.Snapshot()
	if p.AnchorRate != "1" || !p.Routes[0].Enabled || p.Routes[0].Available || p.Venues[0].FeeRate != "0.01" || p.Limits[0].LongBand != "0" {
		t.Fatal(p)
	}
}
func TestSignedTierCut(t *testing.T) {
	r := sample()
	p := orders.Policy{Tiers: []orders.Tier{{Through: "1"}}}
	price, _ := parse("100")
	if !r.WithinSingle(p, pair, price, "110", "USD") || r.WithinSingle(p, pair, price, "109.99", "USD") ||
		r.WithinSingle(p, pair, price, "180", "JPY") || r.WithinSingle(p, "BTC/USD", price, "180", "USD") || r.WithinSingle(p, "ETH/USDT", price, "180", "USD") ||
		r.WithinSingle(p, pair, amount.Decimal{}, "180", "USD") {
		t.Fatal("wrong amount or cut")
	}
	for _, tiers := range [][]orders.Tier{nil, {{Through: "1"}, {Through: "1"}}, {{Through: "2"}, {Through: "1"}}, {{Through: "1"}, {Through: "2"}, {Through: "3"}, {Through: "4"}, {Through: "5"}}} {
		p.Tiers = tiers
		if r.WithinSingle(p, pair, price, "1000", "USD") {
			t.Fatal("bad tiers", tiers)
		}
	}
}
func TestSignedBandLimit(t *testing.T) {
	r := sample()
	was := Limit{LongBand: "0.2", ShortBand: "0.1"}
	if next := (Limit{LongBand: "0.2", ShortBand: "0.11"}); next.Wider(was, true) || !next.Wider(was, false) || was.Wider(next, false) {
		t.Fatal("wrong side or an equal band is wider")
	}
	price := func(s string) amount.Decimal { v, _ := parse(s); return v }
	// The short band is 0.2, the limit 200 dollars and the buffer 10 percent.
	if !r.WithinBand(pair, price("909.09"), false) || r.WithinBand(pair, price("909.1"), false) || !r.WithinBand(pair, price("909.1"), true) ||
		r.WithinBand(pair, amount.Decimal{}, false) || !r.WithinBand(pair, amount.Decimal{}, true) || r.WithinBand("ETH/USDT", price("1"), true) {
		t.Fatal("wrong side, buffer or cut")
	}
	r.Limits[0].LongBand, r.Limits[0].ShortBand = "0.2", "0"
	if r.WithinBand(pair, price("909.1"), true) || !r.WithinBand(pair, price("909.1"), false) {
		t.Fatal("wrong side")
	}
	r.Marks = nil
	if !r.WithinBand(pair, price("1000"), true) || r.WithinBand(pair, price("1000.01"), true) {
		t.Fatal("a pair without a buffer is held to its own price")
	}
	if !r.WithinBand(pair, amount.Decimal{}, false) || r.WithinBand(pair, amount.Decimal{}, true) || r.WithinBand("ETH/USDT", amount.Decimal{}, false) {
		t.Fatal("only an empty band holds without a price")
	}
}
func TestSignedBookPrice(t *testing.T) {
	r := sample()
	amountOf := func(s string) amount.Decimal {
		v, e := amount.Parse(s, amount.MaxScale)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	level := func(price string) []market.Level {
		return []market.Level{{Price: amountOf(price), Quantity: amountOf("2")}}
	}
	at := time.UnixMicro(cut)
	book := market.Snapshot{Source: market.Source{Venue: "alpha", Pair: pair}, At: at, Session: 1, Version: 1, ValidUntil: at.Add(time.Hour), Bids: level("99"), Asks: level("100")}
	s := r.Sources[0]
	original := book
	if !r.Fence(s, &book, cut) || book.ValidUntil.UnixMicro() != r.UntilUS || r.Fence(s, &book, r.UntilUS) || r.Fence(s, &book, cut-1) {
		t.Fatal("market fence")
	}
	if !s.Charge(&book) || book.Asks[0].Price.String() != "101" || book.Bids[0].Price.String() != "98.01" || !slices.Equal(original.Asks, level("100")) {
		t.Fatal(book)
	}
	s.FeeBasis = "RECEIVED"
	book = original
	if !s.Charge(&book) || book.Asks[0].Price.String() != "101.010101010101010102" || book.Asks[0].Quantity.String() != "1.98" {
		t.Fatal(book)
	}
	s.FeeBasis = "PER_BASE"
	s.Instrument = "EUR/USD"
	s.Collateral = "margin"
	s.FeePerBase = "0.1"
	if s.valid(cut) {
		t.Fatal("mixed fees")
	}
	s.FeeRate = "0"
	if !s.valid(cut) {
		t.Fatal(s)
	}
	book = original
	if !s.Charge(&book) || book.Asks[0].Price.String() != "100.1" || book.Bids[0].Price.String() != "98.9" {
		t.Fatal(book)
	}
}

func TestResumeReference(t *testing.T) {
	proof := ResumeProof{Verifier: "trusted", Proof: "checked", Revision: 1, CapturedUS: 1, VerifiedUS: 1, UntilUS: 2, Fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
	if !proof.ValidReference() {
		t.Fatal("valid proof")
	}
	for _, edit := range []func(*ResumeProof){
		func(v *ResumeProof) { v.Verifier = "" },
		func(v *ResumeProof) { v.Proof = "" },
		func(v *ResumeProof) { v.Revision = 0 },
		func(v *ResumeProof) { v.UntilUS = 1 },
		func(v *ResumeProof) { v.CapturedUS = 0 },
		func(v *ResumeProof) { v.VerifiedUS = 0 },
		func(v *ResumeProof) { v.Fingerprint = "" },
		func(v *ResumeProof) { v.Fingerprint = "!!" + v.Fingerprint[2:] },
	} {
		p := proof
		edit(&p)
		if p.ValidReference() {
			t.Fatal("invalid proof")
		}
	}
}

// The absent optional field must preserve the exact old intent digest, so
// already committed requests keep replaying after the migration.
func TestDetailCommandIdentity(t *testing.T) {
	x := Change{OperationID: "op", ResourceID: "SCHEDULE-id", ExpectedVersion: "1", OldValue: "day", Value: "night", Reason: "verified"}
	legacy, err := Prepare("desk", x)
	prior := sha256.Sum256([]byte(`["desk","RULE_MANAGE",{"operationId":"op","resourceId":"SCHEDULE-id","expectedVersion":"1","oldValue":"day","value":"night","reason":"verified"}]`))
	if err != nil || legacy.Fingerprint() != hex.EncodeToString(prior[:]) {
		t.Fatal("historical fingerprint changed", legacy.Fingerprint(), err)
	}
	x.DetailFingerprint = strings.Repeat("a", 64)
	v, e := Prepare("desk", x)
	if e != nil || v.Fingerprint() == legacy.Fingerprint() {
		t.Fatal("reviewed content not bound")
	}
	for _, invalid := range []string{strings.Repeat("0", 63), strings.Repeat("0", 65), strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		x.DetailFingerprint = invalid
		if _, e = Prepare("desk", x); e == nil {
			t.Fatal("invalid digest accepted")
		}
	}
}
