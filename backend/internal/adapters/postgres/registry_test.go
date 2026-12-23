package postgres

import (
	"io"
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/jackc/pgx/v5"
)

func registryOperator() ops.Operator {
	s := opAdmin()
	s.Grants = append(s.Grants, "REGISTRY_READ", "BENEFICIARY_READ", "DICTIONARY_MANAGE", "EXTERNAL_MANAGE", "ACCOUNT_MANAGE", "RECIPIENT_MANAGE", "BANK_REVEAL")
	return s
}

func registryPreparation(t *testing.T, x registry.Command) registry.Prepared {
	t.Helper()
	k, e := registry.NewProtector("test", []byte("0123456789abcdef0123456789abcdef"))
	if e != nil {
		t.Fatal(e)
	}
	p, e := registry.Prepare("desk", "demo", k, x)
	if e != nil {
		t.Fatalf("invalid %T: %v", x, e)
	}
	return p
}

func registryWrite(t *testing.T, s ops.Operator, c registry.Command) transactionCase {
	t.Helper()
	p := registryPreparation(t, c)
	return func(f *Facts) error {
		r, e := f.ApplyRegistry(t.Context(), s, p)
		if e == nil && (r.Section == "" || r.ResourceID == "" || r.Version == "" || r.NewValue == "" || p.Action() == "BANK_REVEAL" && r.Disclosure == nil) {
			t.Fatal("incomplete receipt")
		}
		if e != nil && r.Disclosure != nil {
			t.Fatal("disclosure despite failure")
		}
		return e
	}
}

func registryEdit(action string) registry.Edit {
	v := "1"
	if action == "CREATE" {
		v = "0"
	}
	return registry.Edit{OperationID: "act", Action: action, ExpectedVersion: v, Reason: "check", Proof: "proof"}
}

func TestRegistryDirectoryWrites(t *testing.T) {
	s := registryOperator()
	create, disable := registryEdit("CREATE"), registryEdit("DISABLE")
	edit, audit := countOf("EditRegistry", 1), countOf("SaveRegistryEvent", 1)
	ready := rowOf("RegistryDependencies", true)
	unknown := rowOf("RegistryDependencies", false)
	add := countOf("CreateRegistryCode", 1)
	cmd := registry.DictionaryChange{Edit: create, Kind: "CURRENCY", Code: "USD", Name: "Dollar"}
	w := registryWrite(t, s, cmd)
	opSuccess(t, []sqlStep{edit, ready, add, audit}, w)
	orderRun(t, []sqlStep{edit, unknown}, w, ErrInvalid)
	restricted := s
	restricted.AllAccounts = false
	opFail(t, []sqlStep{edit}, registryWrite(t, restricted, cmd), "FORBIDDEN")
	restricted.Role = "ops-reader"
	opFail(t, nil, registryWrite(t, restricted, cmd), "FORBIDDEN")
	opSuccess(t, []sqlStep{edit, add, audit}, registryWrite(t, s, registry.DictionaryChange{Edit: create, Kind: "ENTITY", Code: "desk", Name: "Demo"}))
	cmd.Edit = registryEdit("RENAME")
	opSuccess(t, []sqlStep{edit, rowOf("ChangeRegistryCode", "old", int64(2)), audit}, registryWrite(t, s, cmd))
	cmd.Edit, cmd.Name = disable, ""
	closeCode := registryWrite(t, s, cmd)
	available := rowOf("RegistryCodeBusy", false)
	opSuccess(t, []sqlStep{edit, available, rowOf("ChangeRegistryCode", "Dollar", int64(2)), audit}, closeCode)
	opFail(t, []sqlStep{edit, rowOf("RegistryCodeBusy", true)}, closeCode, "VERSION_CONFLICT")
	opFail(t, []sqlStep{edit, available, sqlError("ChangeRegistryCode", pgx.ErrNoRows)}, closeCode, "VERSION_CONFLICT")
	ledger := rowOf("RegistryLedger", "acct", true, "9", int64(1), orderUS)
	inactive := rowOf("RegistryLedger", "acct", false, "0", int64(2), orderUS)
	missing := sqlError("RegistryLedger", pgx.ErrNoRows)
	open := rowOf("OpenLedgerAccount", int64(1))
	bind := countOf("CreateRegistryBinding", 1)
	ext := countOf("CreateRegistryExternal", 1)
	cex := registry.ExternalChange{Edit: create, ID: "v", Kind: "CEX", Name: "Spot", Provider: "spot", AccountAlias: "desk", Assets: []string{"USDT"}}
	writeVenue := registryWrite(t, s, cex)
	opSuccess(t, []sqlStep{edit, ready, ext, missing, open, ledger, bind, audit}, writeVenue)
	orderRun(t, []sqlStep{edit, unknown}, writeVenue, ErrInvalid)
	opFail(t, []sqlStep{edit, ready, ext, inactive}, writeVenue, "VERSION_CONFLICT")
	bank := registry.ExternalChange{Edit: create, ID: "b", Kind: "BANK", Name: "Settlement", Provider: "wire", AccountAlias: "main", Assets: []string{"USD"}, Bank: registryDemoBank()}
	opSuccess(t, []sqlStep{edit, ready, ext, ledger, bind, audit}, registryWrite(t, s, bank))
	disableVenue := registryWrite(t, s, registry.ExternalChange{Edit: disable, ID: "v"})
	opSuccess(t, []sqlStep{edit, rowOf("CloseRegistryExternal", int64(1)), audit}, disableVenue)
	opFail(t, []sqlStep{edit, rowOf("CloseRegistryExternal", int64(0))}, disableVenue, "VERSION_CONFLICT")
	manual := registry.AccountChange{Edit: create, Dimensions: registry.Dimensions{Role: "CLIENT", Owner: "client", Subaccount: "SETTLEMENT", Currency: "USD"}}
	writeAccount := registryWrite(t, s, manual)
	opSuccess(t, []sqlStep{edit, ready, missing, open, ledger, audit}, writeAccount)
	opFail(t, []sqlStep{edit, ready, ledger}, writeAccount, "VERSION_CONFLICT")
	orderRun(t, []sqlStep{edit, unknown}, writeAccount, ErrInvalid)
	restricted.Role = "operator"
	opFail(t, []sqlStep{edit}, registryWrite(t, restricted, manual), "FORBIDDEN")
	manual.Edit = disable
	stop := registryWrite(t, s, manual)
	first := rowOf("LockBoardQuote", "desk")
	empty := rowOf("RegistryLedger", "actual", true, "0", int64(1), orderUS)
	opFail(t, []sqlStep{first, edit, missing}, stop, "VERSION_CONFLICT")
	opSuccess(t, []sqlStep{first, edit, empty, rowOf("CloseRegistryLedger", "actual"), audit}, stop)
	refused, institutional := sqlError("CloseRegistryLedger", pgx.ErrNoRows), rowOf("ReservedLedger", false)
	opFail(t, []sqlStep{first, edit, empty, refused, institutional}, stop, "VERSION_CONFLICT")
	manual.Dimensions = registry.Dimensions{Role: "TRADING", Owner: s.Entity, Subaccount: "main", Currency: "USD"}
	retire := registryWrite(t, s, manual)
	opSuccess(t, []sqlStep{first, edit, rowOf("CloseRegistryLedger", "trading"), audit}, retire)
	opFail(t, []sqlStep{first, edit, refused, institutional}, retire, "VERSION_CONFLICT")
	opFail(t, []sqlStep{first, edit, refused, rowOf("ReservedLedger", true)}, retire, "FORBIDDEN")
	orderRun(t, []sqlStep{first, edit, refused, sqlError("ReservedLedger", io.EOF)}, retire, io.EOF)
	manual.Role = "FEE"
	opSuccess(t, []sqlStep{edit, rowOf("CloseRegistryLedger", "expense"), audit}, registryWrite(t, s, manual))
	client := func(s ops.Operator, party string) transactionCase {
		return func(f *Facts) error {
			a, e := f.OpenClientAccounts(t.Context(), s, party, []string{"USD"})
			if e == nil && (len(a) != 2 || a[0].Subaccount != "SETTLEMENT" || a[1].Subaccount != "UNALLOCATED") {
				t.Fatal("client dimensions")
			}
			return e
		}
	}
	opSuccess(t, []sqlStep{edit, ready, ledger, ledger}, client(s, "client"))
	opFail(t, nil, client(restricted, "client"), "FORBIDDEN")
	orderRun(t, nil, client(s, ""), ErrInvalid)
	orderRun(t, []sqlStep{edit, unknown}, client(s, "client"), ErrInvalid)
	orderRun(t, []sqlStep{edit, ready}, client(s, "bad party"), ErrInvalid)
}

func registryDemoBank() *registry.Bank {
	return &registry.Bank{Holder: "Office", Number: "180081000185", BankName: "Example", Region: "HK"}
}
func TestRegistryRecipientsAndDisclosures(t *testing.T) {
	s := registryOperator()
	edit, audit := countOf("EditRegistry", 1), countOf("SaveRegistryEvent", 1)
	ready := rowOf("RegistryDependencies", true)
	recipient := registry.RecipientChange{Edit: registryEdit("CREATE"), ID: "b", OwnerKind: "CUSTOMER", Party: "client", Currency: "USD", Channel: "wire", Bank: registryDemoBank()}
	w := registryWrite(t, s, recipient)
	opSuccess(t, []sqlStep{edit, ready, countOf("CreateRegistryRecipient", 1), audit}, w)
	orderRun(t, []sqlStep{edit, rowOf("RegistryDependencies", false)}, w, ErrInvalid)
	other := s
	other.AllParties = false
	opFail(t, []sqlStep{edit}, registryWrite(t, other, recipient), "FORBIDDEN")
	closeRecipient := registryWrite(t, s, registry.RecipientChange{Edit: registryEdit("DISABLE"), ID: "b"})
	opSuccess(t, []sqlStep{edit, rowOf("DisableRegistryRecipient", "client", int64(2)), audit}, closeRecipient)
	opFail(t, []sqlStep{edit, sqlError("DisableRegistryRecipient", pgx.ErrNoRows)}, closeRecipient, "VERSION_CONFLICT")
	k := registryPreparation(t, recipient).Bank()
	reveal := registry.Reveal{Edit: registryEdit("REVEAL"), Target: "RECIPIENT", ID: "b", MovementID: "pay", LegID: "out", Currency: "USD",
		Amount: "10", LedgerKey: "bank", ExternalID: "src", ExternalRevision: "1"}
	read := rowOf("RevealRegistryTarget", k.KeyID, k.Last4, k.Index, k.Ciphertext, "client")
	issue := rowOf("RecordRegistryReveal", nextHour)
	opSuccess(t, []sqlStep{edit, read, issue, audit}, registryWrite(t, s, reveal))
	other.AllAccounts = false
	opFail(t, []sqlStep{edit}, registryWrite(t, other, reveal), "FORBIDDEN")
	reveal.ID = "other"
	orderRun(t, []sqlStep{edit, read}, registryWrite(t, s, reveal), registry.ErrProtected)
	raw := registry.ExternalChange{Edit: registryEdit("CREATE"), ID: "src", Kind: "BANK", Name: "Local", Provider: "wire",
		AccountAlias: "acct", Assets: []string{"USD"}, Bank: registryDemoBank()}
	b := registryPreparation(t, raw).Bank()
	show := registry.Reveal{Edit: registryEdit("REVEAL"), Target: "EXTERNAL", ID: "src"}
	opSuccess(t, []sqlStep{edit, rowOf("RevealRegistryTarget", b.KeyID, b.Last4, b.Index, b.Ciphertext, ""), issue, audit}, registryWrite(t, s, show))
}

func TestRegistryPaymentAuthorization(t *testing.T) {
	s := registryOperator()
	m := registry.Movement{OperationID: "pay", LegID: "leg", Direction: "OUTBOUND", OwnerKind: "CUSTOMER", Party: "client", Currency: "USD", Amount: "10", Channel: "wire",
		LedgerKey: "bank", ExternalID: "src", ExternalRevision: 1, RecipientID: "target", RecipientRevision: 1, Proof: strings.Repeat("a", 64), RevealID: "issued", Session: "demo", At: sampleTime}
	lock := func(op ops.Operator, v registry.Movement) transactionCase {
		return func(f *Facts) error {
			b, e := f.LockRegistry(t.Context(), op, v)
			if e == nil && (b.LedgerKey != "bank" || b.Category != "BANK" || b.TargetRef != v.Proof || b.RecipientRevision != 1) {
				t.Fatal("unsafe binding")
			}
			return e
		}
	}
	guard := rowOf("ShareRegistry", "desk")
	opSuccess(t, []sqlStep{guard, rowOf("RegisterMovement", "BANK", "wire", "primary")}, lock(s, m))
	opFail(t, []sqlStep{guard, sqlError("RegisterMovement", pgx.ErrNoRows)}, lock(s, m), "NOT_FOUND")
	orderRun(t, nil, lock(s, registry.Movement{}), ErrInvalid)
	for _, g := range []string{"REGISTRY_READ", "CASH_REGISTER", "CASH_READ", "BENEFICIARY_READ", "BANK_REVEAL"} {
		bad := s
		bad.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(v string) bool { return v == g })
		opFail(t, nil, lock(bad, m), "FORBIDDEN")
	}
}

func TestRegistryPages(t *testing.T) {
	s := registryOperator()
	banks := func(s ops.Operator) transactionCase {
		return func(f *Facts) error {
			rows, e := f.BankBindings(t.Context(), s, "USD")
			if e == nil && (len(rows) != 1 || rows[0].Balance != "9") {
				t.Fatal("bank balances")
			}
			return e
		}
	}
	opSuccess(t, []sqlStep{rowOf("RegistryBankBindings", [][]any{{asJSON(registry.Account{Balance: "9"})}})}, banks(s))
	opFail(t, nil, banks(ops.Operator{}), "FORBIDDEN")
	var cursor string
	read := func(op ops.Operator, q registry.Query) transactionCase {
		return func(f *Facts) error {
			p, e := f.ReadRegistry(t.Context(), op, q)
			if e == nil {
				cursor = p.NextCursor
			}
			return e
		}
	}
	for _, name := range []string{"accounts", "externals", "dictionaries", "recipients"} {
		q := registry.Query{Resource: name, Limit: 1}
		data := rowOf("FetchRegistryPage", orderUS, []byte(`[{"id":2,"at":20,"item":{}},{"id":1,"at":10,"item":{}}]`))
		opSuccess(t, []sqlStep{data}, read(s, q))
		if cursor == "" {
			t.Fatal("missing next cursor")
		}
		q.Cursor = cursor
		opSuccess(t, []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte("[]"))}, read(s, q))
		if cursor != "" {
			t.Fatal("phantom page")
		}
		q.Cursor = ""
		c, _, e := pageFor(s, ops.Query{Resource: name, Section: q.Scope(), Limit: 1})
		if e != nil {
			t.Fatal(e)
		}
		c.Last = "invalid"
		q.Cursor = c.encode()
		opFail(t, nil, read(s, q), "INVALID_CONFIG")
	}
	q := registry.Query{Resource: "accounts"}
	orderRun(t, []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte("bad"))}, read(s, q), ErrInvalid)
	orderRun(t, []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte(`[{"item":"wrong"}]`))}, read(s, q), ErrInvalid)
	opFail(t, nil, read(ops.Operator{}, q), "FORBIDDEN")
	opFail(t, nil, read(s, registry.Query{}), "INVALID_CONFIG")
	q.Limit = 200
	opFail(t, nil, read(s, q), "INVALID_CONFIG")
}
