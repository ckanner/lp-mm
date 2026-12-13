package postgres

import (
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
)

func directoryAdmin() ops.Operator {
	s := registryOperator()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	return s
}

func TestRegistryConsoleAccess(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "DICTIONARY_MANAGE", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}, Accounts: []id.Account{{ID: "ac", Name: "client"}}}
	cmd := registry.DictionaryChange{Edit: registryEdit("CREATE"), Kind: "CURRENCY", Code: "USD", Name: "Dollar"}
	tk := authn.Issue()
	call := func(s *Store) error {
		data, e := s.RunOperations(t.Context(), r, authPolicy, tk, ops.Request{Command: cmd})
		if e == nil && data.(ops.Receipt).Audit.Kind != "DICTIONARY_MANAGE" {
			t.Fatal("bad audit")
		}
		return e
	}
	a := sessionSQL("LockSession", profile, 320000)
	b := sessionSQL("ReadSession", profile, 320000)
	steps := []sqlStep{a, clockSQL, limitSQL, countOf("SlideSession", 1), auditSQL, b, clockSQL, opClaim(), countOf("EditRegistry", 1), rowOf("RegistryDependencies", true), countOf("CreateRegistryCode", 1), countOf("SaveRegistryEvent", 1), opSave(), clockSQL, auditSQL}
	runAccess(t, steps, call, nil, 2)
}

func TestRegistryConsoleRead(t *testing.T) {
	s := directoryAdmin()
	q := ops.Query{Resource: "account-preview", Role: "CLIENT", Owner: "client", Subaccount: "SETTLEMENT", Currency: "USD"}
	opSuccess(t, nil, opRead(t, s, q))
	opFail(t, nil, opRead(t, registryOperator(), q), "FORBIDDEN")
	narrow := s
	narrow.AllParties = false
	opFail(t, nil, opRead(t, narrow, q), "FORBIDDEN")
	q.Role = "BANK"
	opFail(t, nil, opRead(t, narrow, q), "FORBIDDEN")
	q.Role = "invalid"
	opFail(t, nil, opRead(t, s, q), "INVALID_CONFIG")
	q = ops.Query{Resource: "externals", Search: "Bank", Limit: 50}
	var cursor string
	read := func(f *Facts) error {
		data, e := f.ReadOperations(t.Context(), s, q)
		if e == nil {
			p := data.(registry.Page)
			if len(p.Items.([]registry.External)) != 1 {
				t.Fatal("wrong number of returned accounts")
			}
			cursor = p.NextCursor
		}
		return e
	}
	data := func(items string) []sqlStep {
		return []sqlStep{rowOf("FetchRegistryPage", orderUS, []byte(items))}
	}
	// Expanded UTF-8 and escaped HTML characters are both accounted for on
	// the JSON wire. A cursor must refer to the last item actually returned.
	one := `{"id":3,"at":20,"item":{"name":"` + strings.Repeat("一", 12000) + `"}}`
	two := `{"id":2,"at":10,"item":{"name":"` + strings.Repeat("<", 6000) + `"}}`
	opSuccess(t, data("["+one+","+two+"]"), read)
	if cursor == "" {
		t.Fatal("wire size overflow")
	}
	q.Cursor = cursor
	opSuccess(t, data("["+two+"]"), read)
	if cursor != "" {
		t.Fatal("spurious cursor")
	}
	q.Search = "changed"
	opFail(t, nil, read, "INVALID_CONFIG")
	q.Cursor = ""
	huge := `[{"id":3,"at":10,"item":{"name":"` + strings.Repeat("&", 12000) + `"}}]`
	orderRun(t, data(huge), read, ErrInvalid)
}

func TestRegistryConsoleApply(t *testing.T) {
	s := directoryAdmin()
	k, e := registry.NewProtector("test", []byte("0123456789abcdef0123456789abcdef"))
	if e != nil || NewProtected(nil, k).protector != k {
		t.Fatal("missing protector")
	}
	var cmd ops.Command = registry.DictionaryChange{}
	var key *registry.Protector
	invoke := func(f *Facts) error {
		v, err := f.writeRegistry(t.Context(), s, "demo", key, cmd)
		if err != nil && v != nil {
			t.Fatal("provisional response")
		}
		if err == nil {
			x := v.(ops.RevealReceipt)
			if x.Disclosure == nil || x.Disclosure.Number != registryDemoBank().Number || x.Receipt.Audit.ResourceID != "b" {
				t.Fatal("missing authorized response")
			}
		}
		return err
	}
	opFail(t, nil, invoke, "INVALID_CONFIG")
	cmd = registry.Reveal{Edit: registryEdit("REVEAL"), Target: "EXTERNAL", ID: "b"}
	orderRun(t, nil, invoke, registry.ErrProtected)
	key = k
	s = registryOperator()
	opFail(t, nil, invoke, "FORBIDDEN")
	s = directoryAdmin()
	edit := countOf("EditRegistry", 1)
	ext := registry.ExternalChange{Edit: registryEdit("CREATE"), ID: "b", Kind: "BANK", Name: "Regional", Provider: "wire", AccountAlias: "bank1", Assets: []string{"USD"}, Bank: registryDemoBank()}
	bank := registryPreparation(t, ext).Bank()
	steps := []sqlStep{opClaim(), edit, rowOf("RevealRegistryTarget", bank.KeyID, bank.Last4, bank.Index, bank.Ciphertext, ""), rowOf("RecordRegistryReveal", nextHour), countOf("SaveRegistryEvent", 1), opSave()}
	opSuccess(t, steps, invoke)
	cmd = ext
	opFail(t, []sqlStep{opClaim(), edit, rowOf("RegistryDependencies", false)}, invoke, "INVALID_CONFIG")
	q := ops.Query{Resource: "operations", ID: "act"}
	prior := func(action, account string, revision int64) []sqlStep {
		return []sqlStep{rowOf("ReadOperation", action, "ok", revision, "", "", account, true, asJSON(ops.Receipt{OperationID: "act", Audit: &ops.Audit{}}), false)}
	}
	opSuccess(t, prior("EXTERNAL_MANAGE", "", 9), opRead(t, s, q))
	opSuccess(t, prior("BANK_REVEAL", "bank", 9), opRead(t, s, q))
	opFail(t, prior("BANK_REVEAL", "bank", 8), opRead(t, s, q), "FORBIDDEN")
	opFail(t, prior("BANK_REVEAL", "bank", 9), opRead(t, registryOperator(), q), "FORBIDDEN")
	s.AllAccounts = false
	opFail(t, prior("ACCOUNT_MANAGE", "", 9), opRead(t, s, q), "FORBIDDEN")
}

func TestRegistryReceiptOnly(t *testing.T) {
	s := directoryAdmin()
	key, e := registry.NewProtector("test", []byte("0123456789abcdef0123456789abcdef"))
	if e != nil {
		t.Fatal(e)
	}
	x := registry.Reveal{Edit: registryEdit("REVEAL"), Target: "EXTERNAL", ID: "b"}
	x.Reason = "1234-5678"
	intent, e := registry.Identify(s.Entity, "same", key, x)
	if e != nil {
		t.Fatal(e)
	}
	m, e := opAction(s, preparedCommand{protectedIntent: intent})
	if e != nil || m.digest == "" {
		t.Fatal("missing receipt identity")
	}
	session := "same"
	call := func(f *Facts) error {
		data, e := f.writeRegistry(t.Context(), s, session, key, x)
		if e != nil {
			if data != nil {
				t.Fatal("data returned on rejection")
			}
			return e
		}
		r, ok := data.(ops.RevealReceipt)
		if !ok || r.Disclosure != nil || r.Receipt.OperationID != "act" || r.Receipt.Audit.Reason != "原备注含长数字，已隐藏" {
			t.Fatal("second disclosure or unmasked historical receipt")
		}
		return nil
	}
	opFail(t, []sqlStep{opClaim()}, call, "INVALID_CONFIG")
	receipt := ops.Receipt{OperationID: "act", Audit: &ops.Audit{Section: "externals", Reason: x.Reason}}
	prior := []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), rowOf("ReadOperation", "BANK_REVEAL", m.digest, s.Revision, "", "", "", true, asJSON(receipt), false)}
	opSuccess(t, prior, call)
	session = "different"
	opFail(t, prior, call, "OPERATION_MISMATCH")
	session = "same"
	s.Revision++
	opFail(t, prior, call, "FORBIDDEN")
	s.Revision--
	s.AllParties = false
	opFail(t, prior, call, "FORBIDDEN")
	s = directoryAdmin()
	s.Actor = "other"
	opFail(t, []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), sqlError("ReadOperation", pgx.ErrNoRows)}, call, "OPERATION_MISMATCH")
}
