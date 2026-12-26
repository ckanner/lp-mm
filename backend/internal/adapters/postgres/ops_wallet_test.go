package postgres

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const reviewForms = `{"version":3,"individual":{"fields":[{"id":"firstName","tier":"PII"},{"id":"lastName","tier":"PII"},{"id":"residenceCountry","tier":"BASIC"},{"id":"passportNumber","tier":"SENSITIVE"}]},
"business":{"fields":[{"id":"companyName","tier":"PII"},{"id":"registrationCountry","tier":"BASIC"}],"owners":{"fields":[{"id":"name","tier":"PII"}]}}}`

// reviewDeskFor has the keys that the staff get, not those of the wallet.
// reviewGuide has a part of the list, for the few answers above.
const reviewGuide = `{"version":4,"individual":{"checklist":[{"id":"nameMatches","text":"Name"},{"id":"documentValid","text":"Document"}],"sections":[{"id":"NAME","fields":["firstName","lastName"]},{"id":"DOCUMENT","fields":["passportNumber"]}]},
"business":{"checklist":[{"id":"ownersComplete","text":"Owners"}],"sections":[{"id":"REGISTRATION","fields":["companyName"]}],"ownerSections":[{"id":"OWNER","fields":["name"]}]}}`

func reviewDeskFor(t *testing.T, with ...func(*Reviewing)) reviewDesk {
	t.Helper()
	forms, err := kyc.ReadArchive(reviewForms)
	first, one := ReviewKey(walletSecret(1))
	second, two := ReviewKey(walletSecret(2))
	keys, three := NewReviewKeys(first, second)
	guide, four := kyc.ReadGuide(reviewGuide, forms)
	if err = errors.Join(err, one, two, three, four); err != nil {
		t.Fatal(err)
	}
	s := New(nil)
	in := Reviewing{Forms: forms, Guide: guide, Views: kyc.ViewRules{Hour: 2, Day: 3}, Preview: true}
	for _, change := range with {
		change(&in)
	}
	s.ReviewWallet(keys, in)
	return s.reviews
}

func rowValues(row any) []any {
	v := reflect.ValueOf(row)
	out := make([]any, v.NumField())
	for i := range out {
		out[i] = v.Field(i).Interface()
	}
	return out
}

func listOf[T any](name string, rows ...T) sqlStep {
	out := sqlStep{step: step{name: name}}
	for _, row := range rows {
		out.values = append(out.values, rowValues(row))
	}
	return out
}

// These two are as in the other tests of the console, for answers of many rows.
func deskPath(t *testing.T, steps []sqlStep, fn transactionCase) {
	t.Helper()
	runSQL(t, steps, fn, nil)
	interruptSQL(t, steps, fn)
}

func deskFail(t *testing.T, steps []sqlStep, fn transactionCase, code string) {
	t.Helper()
	want := errors.New("matched " + code)
	runSQL(t, steps, func(f *Facts) error {
		err := fn(f)
		if failure, ok := errors.AsType[*ops.Failure](err); ok && failure.Code == code {
			return want
		}
		return err
	}, want)
}

func reviewerOf(role string, grants ...string) ops.Operator {
	return ops.Operator{Entity: "issuer", Actor: "ops-1", Role: role, Revision: 9, Grants: grants}
}

// individual is an application of a person as the wallet has sealed it, under its first key.
func individual(t *testing.T, status string) db.WalletApplicationRow {
	t.Helper()
	sealed := authFor(t, nil).kyc.seal(kycVersionPlace("issuer", "U1", "A1", 2, "INDIVIDUAL", 3), asJSON(map[string]any{"fields": map[string]string{"firstName": "Synthetic", "lastName": "Person", "residenceCountry": "SG", "passportNumber": "X12345678"}}))
	return db.WalletApplicationRow{NowUs: orderUS, Uid: "U1", Version: 2, ApplicantType: "INDIVIDUAL", SchemaVersion: 3, Purpose: "OPENING", Status: status, Revision: 3, SubmittedUs: orderUS, StatusUs: orderUS, PayloadCipher: sealed, PayloadKeyVersion: 1,
		RegisteredUs: orderUS, EmailMasked: "p***@example.test", UserStatus: "ACTIVE", Latest: 2, Events: []byte("[]"), Reviews: []byte("[]"), Steps: []byte("[]")}
}

func TestReviewKeys(t *testing.T) {
	whole := authFor(t, nil)
	desk := reviewDeskFor(t)
	place := []byte("place")
	if text, err := desk.keys.unseal(1, place, whole.kyc.seal(place, []byte("a form"))); err != nil || string(text) != "a form" {
		t.Error("cannot read what the wallet has sealed", err)
	}
	if text, err := whole.kyc.unseal(1, place, desk.keys.seal(place, []byte("a note"))); err != nil || string(text) != "a note" {
		t.Error("the wallet cannot read it", err)
	}
	// Mail, second factors and addresses are nobody's business here.
	if _, err := desk.keys.unseal(1, place, whole.vault.seal(place, []byte("a code"))); err == nil {
		t.Error("opens what is not part of an application")
	}
	good, err := ReviewKey(walletSecret(1))
	if err != nil || good.Version != 1 || len(good.Secret.Reveal()) != 32 || good.Secret.Reveal() == walletSecret(1).Secret.Reveal() {
		t.Error("gives away the key of the wallet", err)
	}
	for name, k := range map[string]VaultKey{"no version": {Secret: walletSecret(1).Secret}, "a short one": {Version: 1, Secret: ports.NewSecret("short")}} {
		if got, err := ReviewKey(k); err != ErrVaultKeys || got.Version != 0 {
			t.Error("derived from", name, err)
		}
	}
	long := VaultKey{Version: 1, Secret: ports.NewSecret(strings.Repeat("k", 33))}
	for name, k := range map[string][]VaultKey{"none": {{}}, "one of the wallet": {long}, "one twice": {good, good}} {
		if got, err := NewReviewKeys(k[0], k[1:]...); err != ErrVaultKeys || got != nil {
			t.Error("accepted", name, err)
		}
	}
}

func TestOpsWalletCustomers(t *testing.T) {
	desk := reviewDeskFor(t)
	at := individual(t, "PENDING_INTERNAL")
	person := db.WalletCustomersRow{Uid: "U1", RegisteredUs: orderUS, EmailMasked: at.EmailMasked, ApplicationID: "A1", Version: 2, ApplicantType: "INDIVIDUAL", SchemaVersion: 3, Status: "PENDING_INTERNAL", PayloadCipher: at.PayloadCipher, PayloadKeyVersion: 1, Balance: "12.5"}
	fresh := db.WalletCustomersRow{Uid: "U0", RegisteredUs: orderUS - 1, EmailMasked: "f***@example.test", Status: "UNSUBMITTED"}
	s := reviewerOf("ops-reader", id.WalletCustomers, "BALANCE_READ")
	q := ops.Query{Resource: "wallet-customers", Limit: 2}
	var got ops.WalletCustomerPage
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, desk, q)
		got, _ = out.(ops.WalletCustomerPage)
		return err
	}
	clock := rowOf("HedgeClock", orderUS)
	path := []sqlStep{clock, listOf("WalletCustomers", person, fresh)}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	twelve := "12.5"
	if want := (ops.WalletCustomer{UID: "U1", ApplicationID: "A1", Version: "2", Kind: "INDIVIDUAL", Name: "S*** P***", Content: "SHOWN", Country: "SG", Email: "p***@example.test", Balance: &twelve, Status: "PENDING_INTERNAL", Group: "PENDING", RegisteredAt: opStamp(orderUS)}); len(got.Items) != 2 || !reflect.DeepEqual(got.Items[0], want) {
		t.Fatalf("%+v", got)
	}
	if want := (ops.WalletCustomer{UID: "U0", Content: "NONE", Email: "f***@example.test", Status: "UNSUBMITTED", Group: "UNSUBMITTED", RegisteredAt: opStamp(orderUS - 1)}); got.Items[1] != want || got.NextCursor != "" || got.AsOf != opStamp(orderUS) {
		t.Fatalf("%+v", got)
	}
	// The next page begins behind the last one shown, for this list only.
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, heard: map[string][]any{}}
	list := func(steps ...sqlStep) error {
		tx.script, tx.steps = steps, nil
		for _, k := range steps {
			tx.steps = append(tx.steps, k.step)
		}
		return New(tx).WithinFacts(t.Context(), read)
	}
	older := fresh
	older.Uid = "U00"
	q = ops.Query{Resource: "wallet-customers", Limit: 2, Status: "OTHER", Kind: "BUSINESS", Search: "A1", From: "2026-01-01T00:00:00.000Z", Until: "2026-01-02T00:00:00.000Z"}
	if err := list(clock, listOf("WalletCustomers", person, fresh, older)); err != nil || len(got.Items) != 2 || got.NextCursor == "" {
		t.Fatal(err, got)
	}
	if h := tx.heard["WalletCustomers"]; h[0] != true || h[1] != "issuer" || !slices.Equal(h[2].([]string), []string{kyc.Suspended, kyc.Closed, kyc.Renewed}) || h[3] != "BUSINESS" || h[4] != "A1" || h[5] != int64(1767225600000000) || h[6] != int64(1767312000000000) || h[9] != int32(3) {
		t.Error("the list was asked for something else", h)
	}
	next := got.NextCursor
	q.Cursor = next
	s.Revision++ // Other rights, another list.
	deskFail(t, nil, read, "INVALID_CONFIG")
	s = reviewerOf("ops-reader", id.WalletCustomers)
	if err := list(clock, listOf("WalletCustomers", older)); err != nil {
		t.Fatal(err)
	}
	if h := tx.heard["WalletCustomers"]; h[0] != false || h[7] != fresh.RegisteredUs || h[8] != "U0" {
		t.Error("another page, or a balance for nobody", h)
	}
	for name, change := range map[string]func(*ops.Query){
		"group": func(q *ops.Query) { q.Status = "PENDING" }, "kind": func(q *ops.Query) { q.Kind = "" }, "search": func(q *ops.Query) { q.Search = "" }, "start": func(q *ops.Query) { q.From = "" }, "end": func(q *ops.Query) { q.Until = "" },
		"unknown group": func(q *ops.Query) { q.Status, q.Cursor = "ACTIVE", "" }, "unknown kind": func(q *ops.Query) { q.Kind, q.Cursor = "PERSON", "" }, "a name": func(q *ops.Query) { q.Search, q.Cursor = "a name", "" },
		"no time": func(q *ops.Query) { q.From, q.Cursor = "yesterday", "" }, "backwards": func(q *ops.Query) { q.Until, q.Cursor = q.From, "" }, "too many": func(q *ops.Query) { q.Limit, q.Cursor = 101, "" },
	} {
		whole := q
		change(&q)
		t.Log(name)
		deskFail(t, nil, read, "INVALID_CONFIG")
		q = whole
	}
	q = ops.Query{Resource: "wallet-customers"}
	for name, c := range map[string]struct {
		desk   reviewDesk
		change func(*db.WalletCustomersRow)
		want   string
	}{
		"no keys": {reviewDesk{Reviewing: desk.Reviewing}, func(*db.WalletCustomersRow) {}, "LOCKED"}, "a lost key": {desk, func(r *db.WalletCustomersRow) { r.PayloadKeyVersion = 7 }, "UNREADABLE"},
		"another customer": {desk, func(r *db.WalletCustomersRow) { r.Uid = "U2" }, "UNREADABLE"}, "no table": {reviewDesk{keys: desk.keys}, func(*db.WalletCustomersRow) {}, "UNKNOWN"},
	} {
		row := person
		c.change(&row)
		runSQL(t, []sqlStep{clock, listOf("WalletCustomers", row)}, func(f *Facts) error {
			page, err := f.walletCustomers(t.Context(), s, c.desk, q)
			if x := page.Items[0]; x.Content != c.want || x.Name != "" || x.Country != "" || x.Email != "p***@example.test" || x.Status != "PENDING_INTERNAL" {
				t.Errorf("%s: %+v", name, x)
			}
			return err
		}, nil)
	}
	s = reviewerOf("operator", "BALANCE_READ")
	deskFail(t, nil, read, "FORBIDDEN")
}

func TestOpsWalletApplication(t *testing.T) {
	desk := reviewDeskFor(t)
	s := reviewerOf("operator", id.WalletCompliance)
	q := ops.Query{Resource: "wallet-application", ID: "A1", Version: "2"}
	var got ops.WalletApplication
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, desk, q)
		got, _ = out.(ops.WalletApplication)
		if err == nil && f.opened != "wallet-application:A1:2" {
			t.Error("the record names", f.opened)
		}
		return err
	}
	row := individual(t, "SUSPENDED")
	row.AccountStatus = "SUSPENDED"
	row.Events = asJSON([]map[string]any{{"Revision": 3, "At": orderUS, "Actor": "ops-2", "Source": "OPERATOR", "From": "ACTIVE", "To": "SUSPENDED", "Code": "CHECK", "Reference": "CASE-1", "Reason": "", "Note": true, "Pair": ""},
		{"Revision": 4, "At": orderUS, "Actor": "ops-1", "Source": "OPERATOR", "From": "PENDING_INTERNAL", "To": "APPROVED_INTERNAL", "Reference": "CASE-2", "Checklist": 4, "Checked": "documentValid,nameMatches"}})
	row.Reviews = asJSON([]map[string]any{{"ID": "P1", "Kind": "RESUME", "Status": "PENDING", "Revision": 3, "By": "ops-2", "At": orderUS, "Due": orderUS + 1}})
	row.Steps = asJSON([]map[string]any{{"Step": "KYC_SUBMIT", "Status": "DONE", "Attempts": 2, "External": "0123456789abcdef", "Code": "", "Sent": orderUS, "Next": 0}})
	paper := db.WalletPapersRow{AttachmentID: "D1", Slot: "passport", MediaType: "image/jpeg", SizeBytes: 5, State: "CLEAN", UploadedUs: orderUS, ScannedUs: orderUS}
	health := rowOf("OpsKycHealth", rowValues(db.OpsKycHealthRow{Status: "DISCONNECTED", ErrorCode: "UNCONFIGURED", CheckedAt: stamp(walletAt)})...)
	path := []sqlStep{rowOf("WalletApplication", rowValues(row)...), listOf[db.WalletOwnersRow]("WalletOwners"), listOf("WalletPapers", paper), health, rowOf("KycDisputed", false)}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	when := opStamp(orderUS)
	looked := opStamp(walletAt.UnixMicro())
	want := ops.WalletApplication{AsOf: when, UID: "U1", ApplicationID: "A1", Version: "2", LatestVersion: "2", SchemaVersion: "3", Kind: "INDIVIDUAL", Purpose: "OPENING", Status: "SUSPENDED", Group: "OTHER", Revision: "3", SubmittedAt: when, StatusAt: when, RegisteredAt: when,
		Email: "p***@example.test", UserStatus: "ACTIVE", AccountStatus: "SUSPENDED", Content: "SHOWN",
		Fields: []ops.WalletField{{Field: "firstName", Tier: "PII", Section: "NAME", Value: "S***"}, {Field: "lastName", Tier: "PII", Section: "NAME", Value: "P***"}, {Field: "residenceCountry", Tier: "BASIC", Value: "SG"}, {Field: "passportNumber", Tier: "SENSITIVE", Section: "DOCUMENT", Value: "****5678"}},
		Owners: []ops.WalletOwner{},
		Papers: []ops.WalletPaper{{AttachmentID: "D1", Slot: "passport", MediaType: "image/jpeg", SizeBytes: "5", State: "CLEAN", UploadedAt: when, ScannedAt: &when}},
		Events: []ops.WalletEvent{{Revision: "3", At: when, Actor: "ops-2", Source: "OPERATOR", From: "ACTIVE", To: "SUSPENDED", ReasonCode: "CHECK", Reference: "CASE-1", HasNote: true, Checklist: []string{}},
			{Revision: "4", At: when, Actor: "ops-1", Source: "OPERATOR", From: "PENDING_INTERNAL", To: "APPROVED_INTERNAL", Reference: "CASE-2", ChecklistVersion: "4", Checklist: []string{"documentValid", "nameMatches"}}},
		Reviews: []ops.WalletReview{{PairID: "P1", Action: "RESUME", State: "PENDING", Revision: "3", ProposedBy: "ops-2", ProposedAt: when, DueAt: opStamp(orderUS + 1)}},
		Steps:   []ops.WalletStep{{Step: "KYC_SUBMIT", Status: "DONE", Attempts: "2", Applicant: "****abcdef", SentAt: &when}},
		Channel: ops.WalletChannel{Status: "DISCONNECTED", Code: "UNCONFIGURED", LastCheckAt: &looked}, Actions: []string{"RESUME"}, Preview: "READY", Unseen: []string{},
		Checklist: ops.WalletChecklist{Version: "4", Items: []ops.WalletCheck{{CheckID: "nameMatches", Text: "Name"}, {CheckID: "documentValid", Text: "Document"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s\nwant %s", asJSON(got), asJSON(want))
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "null,\"actions") {
		t.Fatal(err)
	}
	for _, secret := range []string{"Synthetic", "Person", "X12345678", "0123456789"} {
		if strings.Contains(string(raw), secret) {
			t.Error("shows", secret)
		}
	}
	waiting := slices.Clone(path[:4])
	open := individual(t, "PENDING_INTERNAL")
	waiting[0] = rowOf("WalletApplication", rowValues(open)...)
	deskPath(t, append(slices.Clone(waiting), unseenOf("D1")), read)
	if runSQL(t, append(slices.Clone(waiting), unseenOf("D1")), read, nil); !slices.Equal(got.Unseen, []string{"D1"}) || !slices.Equal(got.Actions, []string{"REJECT"}) {
		t.Error(got.Unseen, got.Actions)
	}
	if runSQL(t, append(slices.Clone(waiting), unseenOf()), read, nil); got.Unseen == nil || len(got.Unseen) != 0 || !slices.Equal(got.Actions, []string{"APPROVE", "REJECT"}) {
		t.Error(got.Unseen, got.Actions)
	}
	// Who asks what the provider says before there is one gets no answer, not a good one.
	silent := slices.Clone(path)
	silent[3] = sqlError("OpsKycHealth", pgx.ErrNoRows)
	silent[4] = rowOf("KycDisputed", true)
	if runSQL(t, silent, read, nil); got.Channel != (ops.WalletChannel{Status: "UNKNOWN"}) || len(got.Actions) != 0 || got.Actions == nil || !got.Disputed {
		t.Error(got.Channel, got.Actions, got.Disputed)
	}
	desk.keys = nil
	if runSQL(t, silent[:4], read, nil); got.Content != "LOCKED" || got.Fields == nil || len(got.Fields)+len(got.Actions) != 0 || got.Email == "" || len(got.Events) != 2 {
		t.Errorf("without keys: %+v", got)
	}
	desk = reviewDeskFor(t)
	for _, part := range []*[]byte{&row.Events, &row.Reviews, &row.Steps} {
		whole := *part
		*part = []byte("{")
		runSQL(t, []sqlStep{rowOf("WalletApplication", rowValues(row)...), path[1]}, read, ErrInvalid)
		*part = whole
	}
	deskFail(t, []sqlStep{sqlError("WalletApplication", pgx.ErrNoRows)}, read, "NOT_FOUND")
	for _, bad := range []string{"0", "x", "-1", "02"} {
		q.Version = bad
		deskFail(t, nil, read, "INVALID_CONFIG")
	}
	q.Version = ""
	runSQL(t, path, read, nil)
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, read, "FORBIDDEN")
}

// A company brings the people behind it. Half of them would look like all.
func TestOpsWalletOwners(t *testing.T) {
	desk := reviewDeskFor(t)
	vault := authFor(t, nil).kyc
	row := individual(t, "PENDING_INTERNAL")
	row.ApplicantType = "BUSINESS"
	row.PayloadCipher = vault.seal(kycVersionPlace("issuer", "U1", "A1", 2, "BUSINESS", 3), []byte(`{"fields":{"companyName":"Example","registrationCountry":"HK"}}`))
	owner := db.WalletOwnersRow{OwnerID: "O1", Principal: true, Percent: "60", Controls: true, DetailsKeyVersion: 1}
	place := kycOwnerPlace("issuer", "U1", "A1", 2, "O1", true, "60", true)
	owner.DetailsCipher = vault.seal(place, []byte(`{"name":"Synthetic"}`))
	read := func(row db.WalletApplicationRow, owner db.WalletOwnersRow) (out dossier) {
		t.Helper()
		runSQL(t, []sqlStep{rowOf("WalletApplication", rowValues(row)...), listOf("WalletOwners", owner)}, func(f *Facts) (err error) {
			out, err = f.walletApplication(t.Context(), "issuer", desk, "A1", 2)
			return err
		}, nil)
		return out
	}
	got := read(row, owner)
	if want := []ops.WalletOwner{{OwnerID: "O1", Principal: true, Controls: true, Percent: "60", Fields: []ops.WalletField{{Field: "name", Tier: "PII", Section: "OWNER", Value: "S***"}}}}; got.content != "SHOWN" || !reflect.DeepEqual(got.owners, want) || len(got.fields) != 2 {
		t.Fatalf("%+v", got)
	}
	unknown := owner
	unknown.DetailsCipher = vault.seal(place, []byte(`{"name":"Synthetic","other":"1"}`))
	lost := owner
	lost.DetailsKeyVersion = 7
	moved := owner
	moved.Percent = "10"
	form := row
	form.SchemaVersion = 4
	form.PayloadCipher = vault.seal(kycVersionPlace("issuer", "U1", "A1", 2, "BUSINESS", 4), []byte(`{"fields":{"companyName":"Example"}}`))
	broken := row
	broken.PayloadCipher = vault.seal(kycVersionPlace("issuer", "U1", "A1", 2, "BUSINESS", 3), []byte("{"))
	for name, c := range map[string]struct {
		row   db.WalletApplicationRow
		owner db.WalletOwnersRow
		want  string
	}{"an answer nobody knows": {row, unknown, "UNKNOWN"}, "a lost key": {row, lost, "UNREADABLE"}, "another share": {row, moved, "UNREADABLE"}, "a form nobody knows": {form, owner, "UNKNOWN"}, "no form": {broken, owner, "UNREADABLE"}} {
		if got := read(c.row, c.owner); got.content != c.want || got.fields != nil || got.owners != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestOpsWalletActions(t *testing.T) {
	step := func(status, code string) []walletStep {
		return []walletStep{{Step: "OTHER"}, {Step: "KYC_SUBMIT", Status: status, Code: code}}
	}
	closed, _, err := (&Facts{}).walletActions(t.Context(), "issuer", reviewDesk{}, dossier{WalletApplicationRow: db.WalletApplicationRow{Status: "PENDING_INTERNAL"}, content: "SHOWN"}, nil)
	if err != nil || !slices.Equal(closed, []string{"REJECT"}) {
		t.Error("approves what nobody has seen", closed, err)
	}
	for name, c := range map[string]struct {
		at    db.WalletApplicationRow
		state string
		steps []walletStep
		want  []string
	}{
		"waiting":          {db.WalletApplicationRow{Status: "PENDING_INTERNAL"}, "SHOWN", nil, []string{"APPROVE", "REJECT"}},
		"sealed":           {db.WalletApplicationRow{Status: "PENDING_INTERNAL"}, "LOCKED", nil, []string{}},
		"active":           {db.WalletApplicationRow{Status: "ACTIVE"}, "SHOWN", nil, []string{"SUSPEND"}},
		"active, sealed":   {db.WalletApplicationRow{Status: "ACTIVE"}, "UNREADABLE", nil, []string{"SUSPEND"}},
		"for good":         {db.WalletApplicationRow{Status: "REJECTED_KYC_VENDOR", RefusalFinal: true}, "SHOWN", nil, []string{"RELEASE"}},
		"for good, sealed": {db.WalletApplicationRow{Status: "REJECTED_KYC_VENDOR", RefusalFinal: true}, "UNKNOWN", nil, []string{}},
		"released":         {db.WalletApplicationRow{Status: "REJECTED_KYC_VENDOR", RefusalFinal: true, Released: true}, "SHOWN", nil, []string{}},
		"may correct":      {db.WalletApplicationRow{Status: "REJECTED_KYC_VENDOR"}, "SHOWN", nil, []string{}},
		"on its way":       {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("SENDING", ""), []string{}},
		"not known":        {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("UNKNOWN", ""), []string{}},
		"failed":           {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("FAILED", "REFUSED"), []string{"CLOSE", "RETRY"}},
		"lost":             {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("FAILED", kyc.Lost), []string{"CLOSE"}},
		"divergent":        {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("FAILED", kyc.Divergent), []string{"CLOSE"}},
		"queued":           {db.WalletApplicationRow{Status: kyc.PendingVendor}, "SHOWN", step("QUEUED", ""), []string{"CLOSE"}},
	} {
		got, disputed, err := (&Facts{}).walletActions(t.Context(), "issuer", reviewDesk{Reviewing: Reviewing{Preview: true}}, dossier{WalletApplicationRow: c.at, content: c.state}, c.steps)
		if err != nil || disputed || !slices.Equal(got, c.want) {
			t.Error(name, got, disputed, err)
		}
	}
}

func TestOpsWalletDecision(t *testing.T) {
	desk := reviewDeskFor(t)
	s := reviewerOf("operator", id.WalletCompliance)
	c := ops.WalletDecision{OperationID: "R1", ApplicationID: "A1", Version: "2", ExpectedVersion: "3", Action: "REJECT", ReasonCode: "TEST", Reference: "case-1", CustomerReason: "Send it again.", Note: "Blurred."}
	var got ops.Receipt
	write := func(f *Facts) (err error) {
		got, err = f.decideWallet(t.Context(), s, desk, c)
		return err
	}
	shown := func(status string) []sqlStep {
		return []sqlStep{rowOf("WalletApplication", rowValues(individual(t, status))...), listOf[db.WalletOwnersRow]("WalletOwners")}
	}
	fresh, alone := sqlError("KycReviewRequest", pgx.ErrNoRows), sqlError("KycPairRequest", pgx.ErrNoRows)
	path := slices.Concat([]sqlStep{opClaim()}, shown("PENDING_INTERNAL"), []sqlStep{held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, alone, countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt)), opSave()})
	runSQL(t, path, write, nil)
	if a := got.Audit; got.Status != "APPLIED" || got.OperationID != "R1" || a.Section != "wallet" || a.Kind != "WALLET_KYC_REJECT" || a.ResourceID != "A1" || a.OldValue != "PENDING_INTERNAL" || a.NewValue != "REJECTED_INTERNAL" || a.Version != "4" || a.Actor != "ops-1" || a.Reason != "TEST case-1" {
		t.Errorf("%+v", got.Audit)
	}
	if raw := string(asJSON(got)); strings.Contains(raw, "Blurred.") || strings.Contains(raw, "Send it again.") || strings.Contains(raw, "Synthetic") {
		t.Error("a receipt with a text", raw)
	}
	saved := asJSON(got)
	for i, k := range path {
		if k.err == nil { // The other two only say that nothing is there.
			runSQL(t, append(slices.Clone(path[:i]), sqlError(k.name, io.EOF)), write, io.EOF)
		}
	}
	// Again: the first answer, if it was the same in every word.
	digest := func() string {
		m, err := opAction(s, preparedCommand{protectedIntent: c.Intent(s.Entity)})
		if err != nil {
			t.Fatal(err)
		}
		return m.digest
	}
	prior := func(digest string) []sqlStep {
		return []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), rowOf("ReadOperation", "WALLET_KYC_REJECT", digest, int64(9), "", "", "", false, saved, false)}
	}
	vault := authFor(t, nil)
	note := vault.kyc.seal(vault.notePlace("U1", db.AddKycReviewParams{ApplicationID: "A1", Version: 2, Revision: 4, Actor: "ops-1", Source: "OPERATOR", FromStatus: "PENDING_INTERNAL", ToStatus: "REJECTED_INTERNAL", ReasonCode: "TEST",
		CustomerReason: "Send it again.", RequestID: "R1", Reference: "case-1"}), []byte("Blurred."))
	stored := rowOf("KycReviewRequest", "U1", "A1", int64(2), int64(4), "ops-1", "PENDING_INTERNAL", "REJECTED_INTERNAL", "TEST", "Send it again.", "case-1", "", note, int32(1), stamp(walletAt), int64(0), "")
	again := append(prior(digest()), stored)
	got = ops.Receipt{}
	if deskPath(t, again, write); got.Audit != nil {
		t.Error("an answer to a failure")
	}
	if runSQL(t, again, write, nil); got.Audit == nil || got.Audit.NewValue != "REJECTED_INTERNAL" {
		t.Errorf("%+v", got)
	}
	good := c
	for name, change := range map[string]func(){"note": func() { c.Note = "Fine." }, "reason": func() { c.CustomerReason = "Call us." }} {
		change()
		t.Log("another", name)
		deskFail(t, again, write, "OPERATION_MISMATCH")
		c = good
	}
	deskFail(t, append(prior(digest()), fresh, alone), write, "OPERATION_MISMATCH")
	c.ReasonCode = "OTHER"
	deskFail(t, again[:2], write, "OPERATION_MISMATCH")
	c = good
	// Without the keys nobody can say whether the note is the same.
	open := desk
	desk = reviewDesk{Reviewing: open.Reviewing}
	deskFail(t, again, write, kyc.Unopened)
	deskFail(t, slices.Concat(path[:1], shown("PENDING_INTERNAL")), write, kyc.Unopened)
	// Nobody approves where documents cannot be shown, nor before he has seen them all.
	c.Action, c.ReasonCode, c.CustomerReason, c.ChecklistVersion, c.Checklist = "APPROVE", "", "", "4", []string{"nameMatches", "documentValid"}
	desk = reviewDeskFor(t, func(r *Reviewing) { r.Preview = false })
	deskFail(t, path[:1], write, kyc.NoPreview)
	desk = open
	papers := listOf("WalletPapers", db.WalletPapersRow{AttachmentID: "D1", State: "CLEAN"})
	deskFail(t, slices.Concat(path[:1], shown("PENDING_INTERNAL"), []sqlStep{papers, unseenOf("D1")}), write, "KYC_REVIEW_INCOMPLETE")
	// Of what is decided nobody has to say that he has seen it.
	deskFail(t, slices.Concat(path[:1], shown("ACTIVE"), []sqlStep{held, reviewed("ACTIVE", 3, false, false), fresh, alone}), write, kyc.Conflict)
	pass := slices.Concat(path[:1], shown("PENDING_INTERNAL"), []sqlStep{papers, unseenOf(), held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, alone, countOf("AddKycStep", 1), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt)), opSave()})
	// Everything on the list of today, and nothing less.
	whole := c
	for _, change := range []func(){func() { c.Checklist = c.Checklist[:1] }, func() { c.ChecklistVersion = "3" }, func() { desk.Guide = kyc.Guide{} }} {
		keep := desk.Guide
		change()
		deskFail(t, slices.Concat(path[:1], shown("PENDING_INTERNAL")), write, "KYC_REVIEW_INCOMPLETE")
		c, desk.Guide = whole, keep
	}
	for _, i := range []int{3, 4} {
		runSQL(t, append(slices.Clone(pass[:i]), sqlError(pass[i].name, io.EOF)), write, io.EOF)
	}
	runSQL(t, pass, write, nil)
	if a := got.Audit; a.Kind != "WALLET_KYC_APPROVE" || a.NewValue != "APPROVED_INTERNAL" || a.Reason != "case-1" {
		t.Errorf("%+v", got.Audit)
	}
	desk, c = reviewDesk{Reviewing: open.Reviewing}, good
	// To stop an account nobody needs to read anything.
	c.Action, c.CustomerReason, c.Note = "SUSPEND", "", ""
	stop := slices.Concat(path[:1], shown("ACTIVE"), []sqlStep{held, reviewed("ACTIVE", 3, false, false), fresh, alone, countOf("SetWalletAccountStatus", 1), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt)), opSave()})
	if runSQL(t, stop, write, nil); got.Audit.NewValue != "SUSPENDED" {
		t.Errorf("%+v", got.Audit)
	}
	desk, c = open, good
	deskFail(t, slices.Concat(path[:4], []sqlStep{reviewed("PENDING_INTERNAL", 4, false, false), fresh, alone}), write, kyc.Stale)
	deskFail(t, slices.Concat(path[:4], []sqlStep{reviewed("ACTIVE", 3, false, false), fresh, alone}), write, kyc.Conflict)
	deskFail(t, slices.Concat(path[:1], []sqlStep{sqlError("WalletApplication", pgx.ErrNoRows)}), write, "NOT_FOUND")
	c.Note = "\x00"
	deskFail(t, nil, write, "INVALID_CONFIG")
	c = good
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, write, "FORBIDDEN")
	c.Note = "\x00" // Nobody without the right learns what is wrong with a decision.
	deskFail(t, nil, write, "FORBIDDEN")
}

// The first of two people gets a receipt that does not say why.
func TestOpsWalletProposal(t *testing.T) {
	desk, s := reviewDeskFor(t), reviewerOf("operator", id.WalletCompliance)
	c := ops.WalletDecision{OperationID: "R1", ApplicationID: "A1", Version: "2", ExpectedVersion: "3", Action: "RESUME", ReasonCode: "CLEARED", Reference: "case-1", Note: "Heard the customer."}
	var got ops.Receipt
	runSQL(t, []sqlStep{opClaim(), rowOf("WalletApplication", rowValues(individual(t, "SUSPENDED"))...), listOf[db.WalletOwnersRow]("WalletOwners"), held, reviewed("SUSPENDED", 3, false, false),
		sqlError("KycReviewRequest", pgx.ErrNoRows), sqlError("KycPairRequest", pgx.ErrNoRows), sqlError("LockKycPair", pgx.ErrNoRows), rowOf("KycDisputed", false), rowOf("AddKycPair", stamp(walletAt)), opSave()},
		func(f *Facts) (err error) {
			got, err = f.decideWallet(t.Context(), s, desk, c)
			return err
		}, nil)
	if a := got.Audit; got.Status != "SECOND_REVIEW_AWAITED" || a.OldValue != "SUSPENDED" || a.NewValue != "SUSPENDED / SECOND_REVIEW_AWAITED" || a.Version != "3" || a.Reason != "SECOND_REVIEW_AWAITED" {
		t.Errorf("%s %+v", got.Status, got.Audit)
	}
	if raw := string(asJSON(got)); strings.Contains(raw, "CLEARED") || strings.Contains(raw, "case-1") {
		t.Error("the second person can read the reasons", raw)
	}
}

func TestOpsWalletFailure(t *testing.T) {
	broken := &pgconn.PgError{Code: "40P01"}
	for name, c := range map[string]struct {
		refused walletauth.Refusal
		err     error
		code    string
		want    error
	}{
		"nothing": {}, "a refusal": {refused: refuse(kyc.BankOpen), code: kyc.BankOpen}, "one that takes back": {err: withdrawn{refuse(kyc.RequestOpen)}, code: kyc.RequestOpen}, "a deadlock": {err: broken, want: broken},
		"both": {refused: refuse(kyc.BankOpen), err: io.EOF, want: io.EOF}, "no keys": {err: ErrVaultKeys, code: kyc.Unopened}, "damaged": {err: errTampered, code: kyc.Unopened}, "an old key": {err: inbox.ErrIncomparable, code: kyc.Unopened},
	} {
		err := reviewFailure(c.refused, c.err)
		var failure *ops.Failure
		if errors.As(err, &failure); c.code != "" && (failure == nil || failure.Code != c.code) || c.code == "" && !errors.Is(err, c.want) || (err == nil) != (c.code == "" && c.want == nil) {
			t.Error(name, err)
		}
	}
}

// Both ways into the wallet pass the session of the console.
func TestOpsWalletSession(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "ops-1", Role: id.Operator, Grants: []string{id.WalletCompliance}}
	ticket := authn.Issue()
	in := ops.Request{Query: ops.Query{Resource: "wallet-customers"}}
	call := func(s *Store) error {
		_, err := s.RunOperations(t.Context(), r, authPolicy, ticket, in)
		return err
	}
	check := []sqlStep{sessionSQL("LockSession", profile, 320000), meterSQL, auditSQL, sessionSQL("ReadSession", profile, 320000)}
	runAccess(t, append(slices.Clone(check), rowOf("HedgeClock", orderUS), listOf[db.WalletCustomersRow]("WalletCustomers"), activeSQL), call, nil, 2)
	for _, c := range []struct {
		command ops.Command
		grant   string
	}{{ops.WalletDecision{}, id.WalletCompliance}, {ops.RecoveryDecision{}, id.WalletCompliance}, {ops.FieldView{}, id.WalletCompliance}, {ops.PaperView{}, id.WalletCompliance}, {ops.PolicyProposal{}, id.WalletPolicies}, {ops.PolicyDecision{}, id.WalletPolicies}, {ops.PolicyStop{}, id.WalletStops}} {
		in, profile.Grants = ops.Request{Command: c.command}, []string{c.grant}
		check := []sqlStep{sessionSQL("LockSession", profile, 320000), meterSQL, auditSQL, sessionSQL("ReadSession", profile, 320000)}
		var failure *ops.Failure
		runAccess(t, append(slices.Clone(check), auditSQL), func(s *Store) error {
			if err := call(s); !errors.As(err, &failure) || failure.Code != "INVALID_CONFIG" {
				t.Error(err)
			}
			return nil
		}, nil, 2)
	}
}
