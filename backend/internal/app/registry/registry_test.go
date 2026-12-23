package registry

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	btc = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"
	eth = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
)

func create() Edit      { return Edit{"op-a", "CREATE", "0", "verified", "case-1"} }
func closeEdit() Edit   { return Edit{"op-b", "DISABLE", "1", "disabled", "case-2"} }
func sampleBank() *Bank { return &Bank{"Test Owner", "123456781234", "Example Bank", "HK"} }
func localKey(t *testing.T) *Protector {
	t.Helper()
	k, e := NewProtector("k1", []byte("0123456789abcdef0123456789abcdef"))
	if e != nil {
		t.Fatal(e)
	}
	return k
}
func sampleRecipient() RecipientChange {
	return RecipientChange{Edit: create(), ID: "t", OwnerKind: "CUSTOMER", Party: "c", Currency: "USD", Channel: "wire", Bank: sampleBank()}
}
func newExternal() ExternalChange {
	return ExternalChange{Edit: create(), ID: "b", Kind: "BANK", Name: "Test", Provider: "wire", AccountAlias: "main", Assets: []string{"USD", "EUR"}, Bank: sampleBank()}
}
func reveal() Reveal {
	return Reveal{Edit: Edit{"rv", "REVEAL", "1", "review", "case-2"}, Target: "RECIPIENT", ID: "t", MovementID: "pay", LegID: "one", Amount: "9", Currency: "USD", ExternalID: "b", ExternalRevision: "1", LedgerKey: "bank"}
}

func TestProtect(t *testing.T) {
	if _, e := NewProtector("k", nil); !errors.Is(e, ErrProtected) {
		t.Fatal(e)
	}
	k := localKey(t)
	x := newExternal()
	bad := newExternal()
	bad.Proof = "evidence-" + bad.Bank.Number
	if _, e := Prepare("org", "", k, bad); !errors.Is(e, ErrInvalid) {
		t.Fatal("bank number in audit reference")
	}
	p, e := Prepare("org", "", k, x)
	if e != nil || p.Edit() != x.Edit || p.Entity() != "org" || p.CommandID() != "op-a" || p.Action() != "EXTERNAL_MANAGE" || p.ReadGrant() != "REGISTRY_READ" || p.Reason() != "verified" || p.TargetRef() != "" || x.CommandID() != p.CommandID() {
		t.Fatal(e)
	}
	x.Assets[0], x.Assets[1] = x.Assets[1], x.Assets[0]
	repeat, e := Prepare("org", "newsession", k, x)
	if e != nil || repeat.Fingerprint() != p.Fingerprint() || slices.Equal(p.Bank().Ciphertext, repeat.Bank().Ciphertext) {
		t.Fatal("digest depends on nonce or input order")
	}
	x.Bank.Number = "900000001234"
	changed, _ := Prepare("org", "", k, x)
	if changed.Fingerprint() == p.Fingerprint() {
		t.Fatal("last four cannot identify a payment target")
	}
	contents := p.Payload().(ExternalChange)
	contents.Assets[0] = "JPY"
	contents.Bank.Holder = "Other"
	if c := p.Payload().(ExternalChange); c.Assets[0] != "EUR" || c.Bank.Holder != "Test Owner" || c.Bank.Number != "" {
		t.Fatal("mutable payload")
	}
	r := Reveal{Edit: reveal().Edit, Target: "EXTERNAL", ID: "b"}
	request, e := Prepare("org", "session", k, r)
	if e != nil || request.Action() != "BANK_REVEAL" || request.SessionRef() != SessionRef("org", "session") {
		t.Fatal(e)
	}
	a, e := request.Unseal(p.Bank())
	if e != nil || a != sampleBank().Number {
		t.Fatal("wrong bank disclosure")
	}
	if _, e = p.Unseal(p.Bank()); e == nil {
		t.Fatal("non-reveal access")
	}
	b := p.Bank()
	b.Ciphertext[0] ^= 1
	if _, e = request.Unseal(b); !errors.Is(e, ErrProtected) {
		t.Fatal("ciphertext mutation accepted")
	}
	if _, e = request.Unseal(p.Bank()); e != nil {
		t.Fatal("mutable seal")
	}
	target := sampleRecipient()
	proof, e := TargetProof("org", k, target)
	receipt, e2 := Prepare("org", "", k, target)
	if e != nil || e2 != nil || receipt.TargetRef() != proof || receipt.ReadGrant() != "BENEFICIARY_READ" || receipt.Payload().(RecipientChange).Bank.Number != "" {
		t.Fatal("recipient protection")
	}
	if _, e = request.Unseal(receipt.Bank()); e == nil {
		t.Fatal("wrong record AAD")
	}
	req, _ := Prepare("org", "other", k, reveal())
	if _, e = req.Unseal(receipt.Bank()); e != nil || req.ReadGrant() != "BENEFICIARY_READ" {
		t.Fatal(e)
	}
	for _, variant := range []RecipientChange{
		func() RecipientChange { c := sampleRecipient(); c.Party = "d"; return c }(),
		func() RecipientChange { c := sampleRecipient(); c.Bank.Holder = "Different"; return c }(),
		func() RecipientChange { c := sampleRecipient(); c.Currency = "EUR"; return c }(),
	} {
		got, err := TargetProof("org", k, variant)
		if err != nil || got == proof {
			t.Fatal("wrong beneficiary")
		}
	}
	if _, err := TargetProof("org", k, RecipientChange{}); err == nil {
		t.Fatal("empty proof")
	}
	result := Result{Disclosure: &Disclosure{Number: a}}
	data, _ := json.Marshal([]any{p, p.Payload(), p.Bank(), receipt.Payload(), result})
	if strings.Contains(string(data), a) {
		t.Fatal("sensitive material in receipt")
	}
}

func TestDirectory(t *testing.T) {
	k := localKey(t)
	code := DictionaryChange{Edit: create(), Kind: "CHANNEL", Code: "wire", Name: "Wire", ChannelType: "BANK"}
	rename := DictionaryChange{Edit: Edit{"re", "RENAME", "2", "name", "case-4"}, Kind: "CHANNEL", Code: "wire", Name: "Updated"}
	bank := newExternal()
	spot := ExternalChange{Edit: create(), ID: "v", Kind: "CEX", Name: "Spot", Provider: "spot", AccountAlias: "main", Assets: []string{"BTC", "USDT"}}
	fx := spot
	fx.Kind, fx.Assets = "BROKER", []string{"EUR", "USD"}
	chain := RecipientChange{Edit: create(), ID: "ch", OwnerKind: "OWN", Currency: "BTC", Network: "BITCOIN", Channel: "BITCOIN", Address: btc}
	fee := AccountChange{Edit: create(), Dimensions: Dimensions{"FEE", "org", "fees", "JPY"}}
	for _, cmd := range []Command{code, rename, DictionaryChange{Edit: closeEdit(), Kind: "CHANNEL", Code: "wire"}, fee, bank, fx, spot, chain, RecipientChange{Edit: closeEdit(), ID: "w"}, ExternalChange{Edit: closeEdit(), ID: "b"}} {
		p, e := Prepare("org", "", k, cmd)
		if e != nil || p.CommandID() != p.Payload().CommandID() || p.Fingerprint() == "" {
			t.Fatalf("%T: %v", cmd, e)
		}
	}
	for _, cmd := range []Command{bank, sampleRecipient(), reveal()} {
		if _, e := Prepare("org", "session", nil, cmd); !errors.Is(e, ErrProtected) {
			t.Fatal(e)
		}
	}
	bad := code
	bad.Reason = "123456789"
	weird := code
	weird.Action = "REVEAL"
	closed := chain
	closed.Edit = closeEdit()
	wrongBank := newExternal()
	wrongBank.Assets = []string{"BTC"}
	invalidReason := code
	invalidReason.Proof = "123456789"
	own := chain
	own.Party = "c"
	duplicate := newExternal()
	duplicate.Assets = []string{"USD", "USD"}
	unknown := spot
	unknown.Kind = "TARGET"
	badReveal := reveal()
	badReveal.Amount = "1.000"
	for _, cmd := range []Command{nil, bad, weird, invalidReason, DictionaryChange{}, ExternalChange{}, RecipientChange{}, Reveal{}, badReveal,
		closed, own, wrongBank, duplicate, unknown, AccountChange{Edit: create(), Dimensions: Dimensions{"VENUE", "venue", "main", "USD"}},
		DictionaryChange{Edit: create(), Kind: "ENTITY", Code: "other", Name: "Org"}, DictionaryChange{Edit: create(), Kind: "CHANNEL", Code: "wire", Name: "Wire"},
		AccountChange{Edit: create(), Dimensions: Dimensions{"CLIENT", "customer", "OWN", "USD"}}} {
		if _, e := Prepare("org", "x", k, cmd); !errors.Is(e, ErrInvalid) {
			t.Fatalf("accepted %T (%v)", cmd, e)
		}
	}
	if _, e := Prepare("bad org", "", nil, fee); e == nil {
		t.Fatal("bad entity")
	}
	for _, x := range []ExternalChange{bank, spot, fx} {
		a, e := x.Accounts("org")
		if e != nil || a[0].LedgerKey != a[1].LedgerKey || a[0].Name == a[1].Name || a[0].Balance != "0" {
			t.Fatal("currency key")
		}
		if x.Kind == "BROKER" && (len(a) != 4 || a[0].Category != "BROKER" || a[2].Category != "BROKER" || a[0].LedgerKey == a[2].LedgerKey || a[0].Subaccount != "main.position" || a[2].Subaccount != "main.margin") {
			t.Fatal("margin must be distinct")
		}
	}
	if _, e := unknown.Accounts("org"); e == nil {
		t.Fatal("unknown")
	}
	if _, e := fx.Accounts(""); e == nil {
		t.Fatal("bad entity")
	}
	for _, d := range []Dimensions{{"UNKNOWN", "org", "main", "USD"}, {"CLIENT", "org", "main", "USD"}, {"TRADING", "other", "main", "USD"}, {"BROKER_MARGIN", "fx", "main.position", "EUR"}, {"VENUE", "v", "12345678", "BTC"},
		{"CUSTODY", "org", "hot_vault", "USDT"}, {"CLIENT", "party", "wallet_available", "USD"}, {"TRADING", "org", "wallet_inventory", "USD"}, {"FEE", "org", "wallet_fee", "USD"}} {
		if _, e := Preview("org", d); e == nil {
			t.Fatal("bad dimensions")
		}
	}
	if _, e := Preview("org", Dimensions{"CLIENT", "party", "UNALLOCATED", "JPY"}); e != nil {
		t.Fatal(e)
	}
	if Assets(nil) {
		t.Fatal("missing assets")
	}
}

func TestClientDeposit(t *testing.T) {
	a := ClientDeposit("org", "client", "USD")
	if a.Owner != "client" || a.Category != "MARGIN" || a.Role != "MARGIN" || a.Subaccount != "DEPOSIT" ||
		a.Currency != "USD" || a.Balance != "0" || a.Name != "MARGIN / client / DEPOSIT / USD" || !strings.HasPrefix(a.LedgerKey, "A-") {
		t.Fatal("invalid client deposit account")
	}
	if _, err := Preview("org", a.Dimensions); !errors.Is(err, ErrInvalid) {
		t.Fatal("ordinary account command may not provision collateral")
	}
	if a.LedgerKey != ClientDeposit("org", "client", "EUR").LedgerKey ||
		a.LedgerKey == ClientDeposit("org", "other", "USD").LedgerKey ||
		a.LedgerKey == ClientDeposit("issuer", "client", "USD").LedgerKey {
		t.Fatal("ledger keys must be scoped to client and entity, with currency separate")
	}
}

func TestMovements(t *testing.T) {
	bank := Movement{OperationID: "op", LegID: "a", OwnerKind: "OWN", Currency: "USD", Direction: "OUTBOUND", Amount: "8", Channel: "wire", LedgerKey: "bank", ExternalID: "b", ExternalRevision: 1, RecipientID: "r", RecipientRevision: 1, RevealID: "rv", Session: "s", Proof: strings.Repeat("f", 64), At: time.Unix(123, 0).UTC()}
	chain := bank
	chain.Channel = "BITCOIN"
	chain.LegID, chain.Currency, chain.Network, chain.RevealID, chain.Amount = "b", "BTC", "BITCOIN", "", "0.00000001"
	in := chain
	in.LegID, in.Direction, in.RecipientID, in.RecipientRevision, in.Proof = "c", "INBOUND", "", 0, ""
	if !Batch([]Movement{bank, chain, in}) || Batch(nil) || Batch([]Movement{bank, bank}) {
		t.Fatal("leg identity")
	}
	for _, mutate := range []func(*Movement){func(x *Movement) { x.RevealID = "" }, func(x *Movement) { x.At = x.At.Add(1) }, func(x *Movement) { x.Network = "ETHEREUM" }, func(x *Movement) { x.Currency = "DOGE" }, func(x *Movement) { x.Amount = "1.001" }, func(x *Movement) { x.Direction = "in" }, func(x *Movement) { x.Proof = "ok" }, func(x *Movement) { x.RecipientRevision = 0 }} {
		copy := bank
		mutate(&copy)
		if copy.Valid() {
			t.Fatal("invalid movement accepted")
		}
	}
	x := chain
	x.Amount = "0.000000001"
	if x.Valid() {
		t.Fatal("beyond satoshi")
	}
	x = bank
	x.Direction = "INBOUND"
	if x.Valid() {
		t.Fatal("inbound target")
	}
	q := Query{Resource: "dictionaries", Status: "ACTIVE"}
	if !q.Valid() {
		t.Fatal("query")
	}
	q2 := q
	q2.Cursor = "abcd"
	if q.Scope() != q2.Scope() {
		t.Fatal("cursor hashed itself")
	}
	q2.ID = "a"
	if q.Scope() == q2.Scope() {
		t.Fatal("scope mismatch")
	}
	if !(Query{Resource: "recipients", OwnerKind: "OWN"}).Valid() {
		t.Fatal("own")
	}
	for _, bad := range []Query{{Resource: "recipients", OwnerKind: "OWN", Party: "p"}, {Resource: "recipients", Search: "x"}, {Resource: "accounts", Status: "all"}, {Resource: "unknown"}} {
		if bad.Valid() {
			t.Fatal(bad)
		}
	}
}
