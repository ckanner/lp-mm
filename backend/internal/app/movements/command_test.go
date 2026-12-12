package movements

import (
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

const at = "2026-10-01T00:00:00.000Z"
const later = "2026-10-01T00:00:00.001Z"

func operator() ops.Operator {
	return ops.Operator{Entity: "issuer", Actor: "cashier", Role: "operator", Revision: 7, AllParties: true, AllAccounts: true,
		Grants: []string{"CASH_READ", "REGISTRY_READ", "CASH_REGISTER", "BENEFICIARY_READ", "BANK_REVEAL"}}
}
func fixture(kind string) (Command, Verification, []Account) {
	out := Leg{LegID: "out", ExternalID: "source", ExternalVersion: "1", LedgerKey: "bank", Channel: "wire", Currency: "USD", Amount: "-20", Reference: "source-ref", Proof: "proof-out", RecipientID: "target", RecipientVersion: "1", RevealID: "disclosure"}
	in := Leg{LegID: "in", ExternalID: "arrival", ExternalVersion: "1", LedgerKey: "receive", Channel: "wire", Currency: "USD", Amount: "20", Reference: "arrival-ref", Proof: "proof-in", Source: "treasury"}
	c := Command{OperationID: "cash-1", Kind: kind, Reason: "verified locally"}
	v := Verification{Entity: "issuer", Verifier: "auditor", Kind: kind}
	a := []Account{
		{LedgerKey: "bank", Category: "BANK", Currency: "USD", Balance: "20", ExternalID: "source", ExternalVersion: "1", Kind: "BANK"},
		{LedgerKey: "receive", Category: "BANK", Currency: "USD", Balance: "10", ExternalID: "arrival", ExternalVersion: "1", Kind: "BANK"},
		{LedgerKey: "clearing", Category: "CLIENT", Owner: "party", Subaccount: "UNALLOCATED", Currency: "USD", Balance: "3"},
		{LedgerKey: "fees", Category: "FEE", Owner: "issuer", Currency: "USD", Balance: "0"},
		{LedgerKey: "fx", Category: "TRADING", Owner: "issuer", Currency: "USD", Balance: "-100"},
		{LedgerKey: "fx", Category: "TRADING", Owner: "issuer", Currency: "EUR", Balance: "100"},
	}
	key := "clearing"
	switch kind {
	case "RECEIPT", "DELIVERY", "DEPOSIT":
		c.Party, v.Party = "party", "party"
		if kind == "DEPOSIT" {
			a[2].Category = "MARGIN"
		}
	case "CAPITAL_IN", "CAPITAL_OUT":
		a[2].Category, a[2].Owner = "EQUITY", "issuer"
	case "EXCHANGE":
		in.Currency, in.Amount, a[1].Currency = "EUR", "18", "EUR"
		key = "fx"
		v.MarketRate, v.ThresholdBPS, v.From, v.Until = "1", "1000", at, later
	case "TRANSFER", "TOP_UP":
		key = ""
	}
	switch kind {
	case "RECEIPT", "DEPOSIT", "CAPITAL_IN":
		c.Legs = []Leg{in}
	case "DELIVERY", "CAPITAL_OUT":
		c.Legs = []Leg{out}
	default:
		c.Legs = []Leg{out, in}
		c.Fee = &Fee{ExternalID: "source", ExternalVersion: "1", LedgerKey: "bank", Currency: "USD", Amount: "1"}
		fee := *c.Fee
		v.Fee, v.Expense = &fee, "fees"
	}
	for _, l := range c.Legs {
		e := Evidence{Leg: l, OccurredAt: at, Counter: key}
		e.Leg.RevealID = ""
		if l.LegID == "out" {
			e.TargetRef = strings.Repeat("a", 64)
		}
		v.Legs = append(v.Legs, e)
	}
	return c, v, a
}
func prepared(t *testing.T, c Command) Prepared {
	t.Helper()
	p, e := Prepare("issuer", "session", c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func sealed(t *testing.T, v Verification) Verification {
	t.Helper()
	x, e := v.Seal()
	if e != nil {
		t.Fatal(e)
	}
	return x
}
func invalid(t *testing.T, c Command) {
	t.Helper()
	if _, err := Prepare("issuer", "session", c); err != ErrInvalid {
		t.Fatal("accepted malformed movement")
	}
}
func TestCommandIdentityAndAccess(t *testing.T) {
	c, v, _ := fixture("TRANSFER")
	p := prepared(t, c)
	if p.CommandID() != c.CommandID() || p.Action() != "CASH_REGISTER" || p.ReadGrant() != "CASH_READ" || p.Reason() != c.Reason || p.Entity() != "issuer" || !hex64.MatchString(p.Fingerprint()) || prepared(t, c).Fingerprint() != p.Fingerprint() {
		t.Fatal("unstable command")
	}
	copy := p.Request()
	copy.Fee.Amount = "11"
	copy.Legs[0].Amount = "-21"
	c.Legs[0].Amount = "-22"
	c.Fee.Amount = "22"
	if p.Request().Fee.Amount != "1" || p.Request().Legs[0].Amount != "-20" {
		t.Fatal("mutable prepared command")
	}
	copy = p.Request()
	copy.Memo = "new memo"
	if prepared(t, copy).Fingerprint() == p.Fingerprint() {
		t.Fatal("digest omits business payload")
	}
	x := sealed(t, v)
	v.Fee.Amount = "99"
	if x.Fee.Amount != "1" || x.Legs[0].Leg.Reference == v.Legs[0].Leg.Reference || x.Legs[0].Leg.Reference != hash("source-ref") {
		t.Fatal("seal retained untrusted alias")
	}
	if !slices.Equal(x.Accounts(), []string{"bank", "fees", "receive"}) {
		t.Fatal("unordered or repeated dimensions")
	}
	for i := range operator().Grants {
		s := operator()
		s.Grants = slices.Delete(s.Grants, i, i+1)
		if p.ValidateAccess(s) {
			t.Fatalf("ignored grant %d", i)
		}
	}
	for _, edit := range []func(*ops.Operator){
		func(s *ops.Operator) { s.AllAccounts = false; s.Accounts = []string{"bank", "receive"} },
		func(s *ops.Operator) { s.AllParties = false },
		func(s *ops.Operator) { s.Entity = "other" },
		func(s *ops.Operator) { s.Role = "ops-reader" },
	} {
		s := operator()
		edit(&s)
		if p.ValidateAccess(s) {
			t.Fatal("crossed scope")
		}
	}
	c, v, _ = fixture("DELIVERY")
	p = prepared(t, c)
	x = sealed(t, v)
	if e := x.Cash(); e.Amount != "20" || e.Direction != "OUT" || e.Statement != "mv-"+x.Key(x.Legs[0]) || e.Proof != "proof-out" {
		t.Fatal("wrong payout event")
	}
	opsLegs, e := p.Match(x)
	if e != nil || opsLegs[0].OwnerKind != "CUSTOMER" || opsLegs[0].Party != "party" || opsLegs[0].Proof != v.Legs[0].TargetRef || opsLegs[0].Session != "session" || opsLegs[0].RevealID != "disclosure" || opsLegs[0].Direction != "OUTBOUND" || opsLegs[0].At.Format(Stamp) != at {
		t.Fatal("lost binding")
	}
	s := operator()
	s.AllAccounts, s.AllParties = false, false
	s.Accounts, s.Parties = []string{"bank"}, []string{"party"}
	if !p.ValidateAccess(s) {
		t.Fatal("lost customer grant")
	}
	s.Accounts = nil
	if p.ValidateAccess(s) {
		t.Fatal("missing payout account")
	}
	v.Replaces = "J-CASH-15"
	replaced := sealed(t, v)
	if replaced.Previous() != 15 || replaced.Key(replaced.Legs[0]) == x.Key(x.Legs[0]) || replaced.Legs[0].Physical() != x.Legs[0].Physical() {
		t.Fatal("lost correction lineage")
	}
}
func TestCommandInvalid(t *testing.T) {
	for i, edit := range []func(*Command){
		func(c *Command) { c.OperationID = " " },
		func(c *Command) { c.Reason = "a\u200b" },
		func(c *Command) { c.Memo = strings.Repeat("文", 501) },
		func(c *Command) { c.Snapshot = strings.Repeat("A", 64) },
		func(c *Command) { c.Party = "party" },
		func(c *Command) { c.Kind = "VENUE_FILL" },
		func(c *Command) { c.Legs = nil },
		func(c *Command) { c.Legs[0].Channel = "wire with spaces" },
		func(c *Command) { c.Legs[0].Network = "BITCOIN" },
		func(c *Command) { c.Legs[0].Amount = "0" },
		func(c *Command) { c.Legs[1].Amount = "20.00" },
		func(c *Command) { c.Legs[0].Reference = "0x" },
		func(c *Command) { c.Legs[0].Amount = "-20.111" },
		func(c *Command) { c.Legs[0].RecipientVersion = "01" },
		func(c *Command) { c.Legs[1].ExternalVersion = "9223372036854775807" },
		func(c *Command) { c.Legs[0].RevealID = "" },
		func(c *Command) { c.Legs[1].Source = "" },
		func(c *Command) { c.Legs[1].Proof = c.Legs[0].Proof },
		func(c *Command) { c.Legs[1].Reference = "0XSOURCE-REF" },
		func(c *Command) { c.Legs[1].Amount = "19" },
		func(c *Command) { c.Legs[1].LedgerKey = c.Legs[0].LedgerKey },
		func(c *Command) { c.Legs[1].Currency = "EUR" },
		func(c *Command) { c.Kind = "EXCHANGE" },
		func(c *Command) { c.Fee.ExternalID = "third" },
		func(c *Command) { c.Fee.Amount = "-1" },
		func(c *Command) { c.Fee.Currency = "BAD" },
	} {
		c, _, _ := fixture("TRANSFER")
		edit(&c)
		if _, err := Prepare("issuer", "session", c); err != ErrInvalid {
			t.Fatalf("invalid command %d", i)
		}
	}
	c, _, _ := fixture("RECEIPT")
	if _, e := Prepare("issuer", "", c); e != ErrInvalid {
		t.Fatal("missing session")
	}
	for _, n := range []string{"-0", "1e2", "-1", "+1", "001", "1.234", "0", "01", "1.0", "1 2", strings.Repeat("1", 39)} {
		c.Legs[0].Amount = n
		invalid(t, c)
	}
	c.Legs[0].Currency, c.Legs[0].Amount = "JPY", "0.1"
	invalid(t, c)
	c.Legs[0].Amount = "1"
	prepared(t, c)
	for _, entry := range [][3]string{{"BTC", "BITCOIN", "0.00000001"}, {"ETH", "ETHEREUM", "0.000000000000000001"}, {"USDT", "ETHEREUM", "0.000001"}} {
		l := &c.Legs[0]
		l.Currency, l.Channel, l.Network, l.Amount = entry[0], entry[1], entry[1], entry[2]
		l.Reference = "0x" + strings.Repeat("B", 64)
		prepared(t, c)
		l.Amount += "1"
		invalid(t, c)
		l.Amount, l.Reference = entry[2], "not-a-hash"
		invalid(t, c)
	}
}
func TestTrustedImport(t *testing.T) {
	for i, edit := range []func(*Verification){
		func(v *Verification) { v.Verifier = "" },
		func(v *Verification) { v.Legs[0].Leg.RevealID = "unsafe" },
		func(v *Verification) { v.Replaces = "J-8" },
		func(v *Verification) { v.Expense = "" },
		func(v *Verification) { v.Legs[0].TargetRef = "" },
		func(v *Verification) { v.Legs[1].TargetRef = strings.Repeat("a", 64) },
		func(v *Verification) { v.Legs[1].OccurredAt = "wrong" },
		func(v *Verification) { v.Legs[0].Counter = "" },
		func(v *Verification) { v.ThresholdBPS = "-1" },
		func(v *Verification) { v.MarketRate = "0" },
		func(v *Verification) { v.Until = v.From },
		func(v *Verification) { v.MarketRate = "" },
	} {
		_, v, _ := fixture("EXCHANGE")
		edit(&v)
		if _, e := v.Seal(); e != ErrInvalid {
			t.Fatalf("trusted import %d", i)
		}
	}
	c, v, _ := fixture("EXCHANGE")
	p := prepared(t, c)
	for _, change := range []func(*Verification){
		func(x *Verification) { x.Entity = "other" },
		func(x *Verification) { x.Fee.Amount = "2" },
		func(x *Verification) { x.Legs[0].Leg.Reference = "spoofed" },
		func(x *Verification) { x.Legs[1].Leg.Amount = "17" },
		func(x *Verification) { x.Legs[0].TargetRef = "" },
		func(x *Verification) { x.Legs[0].OccurredAt = "invalid" },
	} {
		x := sealed(t, v)
		change(&x)
		if _, e := p.Match(x); e != ErrInvalid {
			t.Fatal("accepted different evidence")
		}
	}
}
func TestBrokerAlwaysPreview(t *testing.T) {
	b := Broker{ExternalID: "broker", ExternalVersion: "1", Pair: "EUR/USD", Quantity: "1", Price: "1.2", PnL: "-0.3", Fee: "0", Currency: "USD", Reference: "demo"}
	c := Command{OperationID: "close", Kind: "BROKER_CLOSE", Legs: []Leg{}, Reason: "checked", Broker: &b}
	p := prepared(t, c)
	b.Quantity = "3"
	copy := p.Request()
	copy.Broker.Quantity = "2"
	v := p.BrokerPreview(at)
	if p.Request().Broker.Quantity != "1" || v.CanSubmit || v.Snapshot != "" || v.AsOf != at || len(v.Entries) != 0 || !slices.Equal(v.Warnings, []string{"BROKER_UNCONFIRMED"}) {
		t.Fatal("broker crossed B6")
	}
	c.Snapshot = strings.Repeat("1", 64)
	invalid(t, c)
	c.Snapshot, c.Broker.Pair = "", "EUR/EUR"
	invalid(t, c)
}

func TestPaymentRedaction(t *testing.T) {
	c, v, _ := fixture("RECEIPT")
	digits := "120012003456"
	for _, k := range []string{"source", "proof"} {
		bad, untrusted := c, v
		bad.Legs = slices.Clone(c.Legs)
		untrusted.Legs = slices.Clone(v.Legs)
		if k == "source" {
			bad.Legs[0].Source = "account-" + digits
		} else {
			bad.Legs[0].Proof = digits
		}
		untrusted.Legs[0].Leg = bad.Legs[0]
		invalid(t, bad)
		if _, e := untrusted.Seal(); e != ErrInvalid {
			t.Fatalf("allowed raw %s", k)
		}
	}
	c.Memo = digits
	invalid(t, c)
	c.Memo, c.Reason = "", "book "+digits
	invalid(t, c)
	c.Reason, c.Legs[0].Reference = "approved", digits
	v.Legs[0].Leg.Reference = digits
	if _, e := prepared(t, c).Match(sealed(t, v)); e != nil {
		t.Fatal("hashed external reference refused")
	}
}
