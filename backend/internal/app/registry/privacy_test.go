package registry

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestRegistryPrivateText(t *testing.T) {
	key := localKey(t)
	for _, s := range []string{
		"样本 1234 5678", "１２３４－５６７８", "١٢٣٤.٥٦٧٨", "12\u200b34.56\u00a078", "12\ufeff34-5678", "12345678",
		"1234_5678_1234", "1234:5678:1234", "1234/5678/1234", "１_2:３/4.５-6 ７\u200b8",
	} {
		if !HasLongNumber(s) || PublicName(s) != "已隐藏" || (Query{Resource: "externals", Search: s}).Valid() {
			t.Fatal("long number was searchable or visible")
		}
		for _, edit := range []func(*ExternalChange){
			func(c *ExternalChange) { c.Name = s },
			func(c *ExternalChange) { c.Bank.Holder = s },
			func(c *ExternalChange) { c.Bank.BankName = s },
			func(c *ExternalChange) { c.Reason = s },
		} {
			x := newExternal()
			edit(&x)
			if _, err := Prepare("org", "s", key, x); !errors.Is(err, ErrInvalid) {
				t.Fatal("private text accepted in bank registration")
			}
		}
		r := sampleRecipient()
		r.Bank.Holder = s
		show := reveal()
		show.Reason = s
		for _, cmd := range []Command{r, show, DictionaryChange{Edit: create(), Kind: "CURRENCY", Code: "USD", Name: s}} {
			if _, err := Prepare("org", "s", key, cmd); !errors.Is(err, ErrInvalid) {
				t.Fatalf("private text accepted by %T", cmd)
			}
		}
	}
	for _, s := range []string{"营业部 1234-567", "汇款 1234 元，票号 5678", "HK-甲", "第 12_34:56/7 组"} {
		if PublicName(s) != s || !(Query{Resource: "externals", Search: s}).Valid() {
			t.Fatal("ordinary label redacted")
		}
	}
}

func TestRegistryPrivateAliases(t *testing.T) {
	key := localKey(t)
	for _, alias := range []string{"bank-9876-5432", "bank-9876_5432", "bank-9876:5432"} {
		x := newExternal()
		x.AccountAlias = alias
		if _, err := Prepare("org", "s", key, x); !errors.Is(err, ErrInvalid) {
			t.Fatal("bank alias not protected")
		}
		if _, err := Preview("org", Dimensions{"BANK", "wire", alias, "USD"}); !errors.Is(err, ErrInvalid) {
			t.Fatal("bank preview returned an unsafe alias")
		}
		if _, err := Preview("org", Dimensions{"VENUE", "spot", alias, "BTC"}); err != nil {
			t.Fatal("unrelated venue alias was changed")
		}
	}
	for _, edit := range []func(*ExternalChange){
		func(c *ExternalChange) { c.OperationID = "batch-1234-5678-1234" },
		func(c *ExternalChange) { c.Proof = "proof-1234:5678/1234" },
		func(c *ExternalChange) { c.ID = "ext-1234_5678_1234" },
	} {
		bank := newExternal()
		edit(&bank)
		if _, err := Prepare("org", "s", key, bank); !errors.Is(err, ErrInvalid) {
			t.Fatal("same account repeated in an identifier")
		}
	}
	// Document serials are not compared against other bank customers.
	x := newExternal()
	x.Proof, x.OperationID = "proof-2026/12:13", "batch-1234_5678_1235"
	p, err := Prepare("org", "s", key, x)
	if err != nil || p.CommandID() != x.OperationID || p.Edit().Proof != x.Proof {
		t.Fatal("unrelated references changed")
	}
}

func TestRegistryHistoricalTargetProof(t *testing.T) {
	key := localKey(t)
	// These digests are independent target/v1 vectors from the synthetic
	// pre-upgrade inputs. Rehashing the public masked label would break them.
	for _, sample := range []struct{ holder, bank, want string }{
		{"甲行 1234-5678", "Example Bank", "0db0d26ae37b725ea363c81d4f49650a5176379e67567be0e561cd2940f5fa72"},
		{"Test Owner", "乙行 1234_5678", "1413b54d30693a0f300be8fd0e257e63f0b83f5c970498fb1fc26d39d6756877"},
	} {
		target := sampleRecipient()
		target.Bank.Holder, target.Bank.BankName = sample.holder, sample.bank
		got, err := TargetProof("org", key, target)
		if err != nil || got != sample.want {
			t.Fatal("cannot verify a previously registered bank target")
		}
		if _, err = Prepare("org", "s", key, target); !errors.Is(err, ErrInvalid) {
			t.Fatal("historical verification policy admitted a new target")
		}
		other, err := TargetProof("another-org", key, target)
		if err != nil || got == other {
			t.Fatal("verification lost entity scope")
		}
	}
	for _, invalid := range []string{"12345678", "a\u200bb", "\nb", " leading", strings.Repeat("a", 121)} {
		x := sampleRecipient()
		x.Bank.Holder = invalid
		if _, err := TargetProof("org", key, x); !errors.Is(err, ErrInvalid) {
			t.Fatal("legacy target/v1 validation weakened")
		}
	}
}

func TestRegistryReadModels(t *testing.T) {
	const grouped = "98_76:5432"
	d := Dictionary{Name: grouped, Code: "BANK-20261213"}
	d.Redact()
	if d.Name != "已隐藏" || d.Code != "BANK-20261213" {
		t.Fatal("wrong dictionary projection")
	}
	account := Account{Dimensions: Dimensions{"BANK", "wire", grouped, "USD"}, LedgerKey: "A-20261213", Name: grouped}
	bank := BankView{Holder: grouped, BankName: grouped, Last4: "5432", Region: "HK"}
	x := External{ID: "b", Kind: "BANK", Name: grouped, Bank: &bank, AccountAlias: grouped, Accounts: []Account{account}}
	x.Redact()
	body, err := json.Marshal(x)
	if err != nil || strings.Contains(string(body), grouped) || x.Bank.Last4 != "5432" || x.Bank.Holder != "已隐藏" || x.Bank.BankName != "已隐藏" ||
		x.Name != "已隐藏" || x.AccountAlias != "BANK-HIDDEN" || x.Accounts[0].Subaccount != x.AccountAlias ||
		x.Accounts[0].Name != "BANK / wire / BANK-HIDDEN / USD" || x.Accounts[0].LedgerKey != account.LedgerKey {
		t.Fatal("bank list exposed a number or lost the binding")
	}
	p := Recipient{Bank: &BankView{Holder: grouped, BankName: "银行", Last4: "5432"}}
	p.Redact()
	if p.Bank.Holder != "已隐藏" || p.Bank.BankName != "银行" || p.Bank.Last4 != "5432" {
		t.Fatal("wrong recipient projection")
	}
	chain := Recipient{Address: "0x1234567890123456789012345678901234567890", Tag: grouped}
	original := chain
	chain.Redact()
	venue := External{Kind: "CEX", AccountAlias: grouped, Accounts: []Account{{Dimensions: Dimensions{Role: "VENUE", Subaccount: grouped}}}}
	venue.Redact()
	if chain != original || venue.AccountAlias != grouped || venue.Accounts[0].Subaccount != grouped {
		t.Fatal("non-bank reference changed")
	}
}

func TestRegistryIntent(t *testing.T) {
	key := localKey(t)
	identify := func(c Command) Intent {
		t.Helper()
		i, e := Identify("desk", "one", key, c)
		if e != nil || i.CommandID() != c.CommandID() || i.Reason() == "" || i.Action() == "" || i.ReadGrant() == "" || len(i.Fingerprint()) != 64 {
			t.Fatal("lost operation identity")
		}
		return i
	}
	registered := newExternal()
	normal := identify(registered)
	p, err := normal.Admit()
	if err != nil || p.Fingerprint() != normal.Fingerprint() || normal.Action() != "EXTERNAL_MANAGE" || normal.ReadGrant() != "REGISTRY_READ" {
		t.Fatal("valid registration blocked")
	}
	blocked := func(i Intent) {
		t.Helper()
		if p, e := i.Admit(); !errors.Is(e, ErrInvalid) || p.Payload() != nil || p.Fingerprint() != "" {
			t.Fatal("receipt-only intent yielded a new command")
		}
	}
	blocked(Intent{})
	// Each value separately passed the legacy validation. The original
	// command still contributes its full value to the request fingerprint.
	for _, change := range []func(*ExternalChange){
		func(x *ExternalChange) { x.Name = "1234-5678" },
		func(x *ExternalChange) { x.Bank.Holder = "1234 5678" },
		func(x *ExternalChange) { x.AccountAlias = "old1234-5678" },
		func(x *ExternalChange) { x.Reason = "12/34/56/78" },
		func(x *ExternalChange) { x.Proof = "p-1234-5678-1234" },
	} {
		x := newExternal()
		change(&x)
		old := identify(x)
		blocked(old)
		if old.Fingerprint() == normal.Fingerprint() || old.Fingerprint() != identify(x).Fingerprint() {
			t.Fatal("unstable historical identity")
		}
	}
	invalid := newExternal()
	invalid.Name = "12345678"
	if i, e := Identify("desk", "one", key, invalid); !errors.Is(e, ErrInvalid) || i.Fingerprint() != "" {
		t.Fatal("invalid under both policies")
	}
	if _, e := Identify("desk", "one", nil, registered); !errors.Is(e, ErrProtected) {
		t.Fatal("unavailable key")
	}
	recipient := sampleRecipient()
	recipient.Bank.Holder = "1234-5678"
	past := identify(recipient)
	blocked(past)
	if past.ReadGrant() != "BENEFICIARY_READ" || past.Action() != "RECIPIENT_MANAGE" {
		t.Fatal("historical recipient used wrong scope")
	}
	r := reveal()
	r.Reason = "1234-5678"
	old := identify(r)
	blocked(old)
	again, e := Identify("desk", "two", key, r)
	if e != nil || old.Fingerprint() == again.Fingerprint() {
		t.Fatal("historical disclosure crossed sessions")
	}
}
