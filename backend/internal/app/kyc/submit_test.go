package kyc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	director = "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f"
	chair    = "7d2e9c41-5b3a-4f6d-8c7e-1f2a3b4c5d6e"
)

// finished is a complete form of the shared samples, saved with its documents.
func finished(t *testing.T, name string) (Form, Record) {
	t.Helper()
	var samples struct{ Forms map[string]sampleForm }
	if err := json.Unmarshal([]byte(source(t, "examples/kyc.json")), &samples); err != nil {
		t.Fatal(err)
	}
	from := samples.Forms[name]
	f := Form{Type: from.ApplicantType, Fields: from.Fields}
	for _, o := range from.Owners {
		f.Owners = append(f.Owners, Owner{o.OwnerID, o.Fields})
	}
	r := Record{ID: "P1", Type: f.Type, Revision: 4, Schema: 3}
	for i, d := range from.Documents {
		r.Papers = append(r.Papers, Paper{Document: Document{d.Slot, d.OwnerID}, ID: fmt.Sprint("D", i), MediaType: "image/png", SHA256: fmt.Sprint("s", i), Status: "CLEAN"})
	}
	return f, r
}

func deskFor(t *testing.T) (*drawer, Service) {
	t.Helper()
	store := &drawer{at: Standing{Status: Submitted}}
	return store, Service{Store: store, Matrix: shared(t), Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
}

func TestSubmit(t *testing.T) {
	store, s := deskFor(t)
	form, record := finished(t, "company")
	// The browser may keep a share that its customer has taken back as a blank.
	form.Owners[1].Fields["percent"] = " "
	record.Content = sealable(form)
	store.record = record
	store.at = Standing{ID: "P1", Type: Business, Status: Submitted, Version: 2, SubmittedAt: time.Unix(1, 0)}
	in := Request{Key: "S1", ID: "P1", Revision: 4}
	got, err := s.Submit(t.Context(), writer, in)
	if err != nil || !reflect.DeepEqual(got.Standing, store.at) || len(got.Stages) != 4 || got.Stages[0] != (Stage{Name: "INTERNAL", Status: "IN_PROGRESS"}) || store.wanted != in || !slices.Equal(store.asked, []string{"U1"}) {
		t.Fatal("another answer", err, store.wanted)
	}
	v := store.version
	var content struct {
		Digest string
		Fields map[string]string
	}
	if err := json.Unmarshal(v.Content, &content); err != nil || content.Digest != v.Digest || len(v.Digest) != 64 || !maps.Equal(content.Fields, form.Fields) {
		t.Error("another content", err)
	}
	if !slices.Equal(v.Papers, []string{"D0", "D1", "D2", "D3", "D4", "D5", "D6"}) || len(v.Owners) != 2 {
		t.Fatal("parts are missing", v.Papers, len(v.Owners))
	}
	for i, want := range []Share{{ID: director, Principal: true, Percent: "25.00"}, {ID: chair, Controls: true}} {
		var fields map[string]string
		if err := json.Unmarshal(v.Owners[i].Content, &fields); err != nil || !maps.Equal(fields, form.Owners[i].Fields) {
			t.Error("another owner", err)
		}
		if want.Content = v.Owners[i].Content; !reflect.DeepEqual(v.Owners[i], want) {
			t.Error("another share", want.ID, v.Owners[i].Percent)
		}
	}
	for _, shown := range []any{v, v.Owners[0]} {
		if text := fmt.Sprintf("%v %+v %#v", shown, shown, shown); strings.Contains(text, "Sample") || strings.Contains(text, v.Digest) {
			t.Error("printed", text)
		}
	}

	// The digest stands for the answers, the owners and the very documents.
	digest := func(change func(*Form, *Record)) string {
		t.Helper()
		f, r := finished(t, "company")
		f.Owners[1].Fields["percent"] = " "
		change(&f, &r)
		r.Content = sealable(f)
		out, err := s.version(r)
		if err != nil {
			t.Fatal(err)
		}
		return out.Digest
	}
	if digest(func(*Form, *Record) {}) != v.Digest {
		t.Error("the same application has two digests")
	}
	for name, change := range map[string]func(*Form, *Record){
		"answer":   func(f *Form, _ *Record) { f.Fields["website"] = "sample.test" },
		"owner":    func(f *Form, _ *Record) { f.Owners[0].Fields["idNumber"] = "X00000009" },
		"document": func(_ *Form, r *Record) { r.Papers[0].ID = "D9" },
		"purpose": func(_ *Form, r *Record) {
			r.Papers[0].Document, r.Papers[1].Document = r.Papers[1].Document, r.Papers[0].Document
		},
		"owner of a document": func(_ *Form, r *Record) { r.Papers[5].Owner, r.Papers[6].Owner = chair, director },
		"content of the file": func(_ *Form, r *Record) { r.Papers[0].SHA256 = "s9" },
		"kind of the file":    func(_ *Form, r *Record) { r.Papers[0].MediaType = "image/jpeg" },
	} {
		if digest(change) == v.Digest {
			t.Error("the digest does not cover the", name)
		}
	}

	store.err = Refusal{Code: "CONFLICT"}
	got, err = s.Submit(t.Context(), writer, in)
	if refused(t, "store", err, "CONFLICT"); got.Stages != nil {
		t.Error("an answer beside the refusal")
	}
}

func TestSubmitRefusals(t *testing.T) {
	store, s := deskFor(t)
	const passport, proof = "attachments.passport", "owners." + chair + ".attachments.ownerId"
	for _, c := range []struct {
		name, form string
		change     func(*Form, *Record)
		code       string
		fields     []string
	}{
		{"complete", "america", func(*Form, *Record) {}, "", nil},
		{"saved under an older version", "america", func(_ *Form, r *Record) { r.Schema = 2 }, Stale, nil},
		{"answers missing", "america", func(f *Form, _ *Record) { delete(f.Fields, "ssn"); f.Fields["declaration"] = "false" }, Incomplete, []string{"ssn", "declaration"}},
		{"born tomorrow", "america", func(f *Form, _ *Record) { f.Fields["birthDate"] = "2026-12-25" }, Incomplete, []string{"birthDate"}},
		{"document missing", "america", func(_ *Form, r *Record) { r.Papers = r.Papers[1:] }, Incomplete, []string{passport}},
		{"document nobody asked for", "america", func(_ *Form, r *Record) {
			r.Papers = append(r.Papers, Paper{Document: Document{Slot: "chinaIdFront"}, Status: "QUARANTINED"})
		}, Incomplete, []string{"attachments.chinaIdFront"}},
		{"owner left out", "company", func(f *Form, _ *Record) { f.Owners[0].Fields["principal"] = "false" }, Incomplete, []string{"owners"}},
		{"not judged yet", "company", func(_ *Form, r *Record) { r.Papers[0].Status, r.Papers[6].Status = "QUARANTINED", "QUARANTINED" }, Pending, []string{"attachments.incorporation", proof}},
		{"harmful", "company", func(_ *Form, r *Record) { r.Papers[6].Status = "REJECTED" }, Incomplete, []string{proof}},
		// To wait does not help while something has to change.
		{"harmful and not judged", "america", func(_ *Form, r *Record) { r.Papers[0].Status, r.Papers[1].Status = "REJECTED", "QUARANTINED" }, Incomplete, []string{passport}},
		{"harmful and not wanted", "america", func(f *Form, r *Record) {
			r.Papers = append(r.Papers, Paper{Document: Document{Slot: "chinaIdFront"}, Status: "REJECTED"})
		}, Incomplete, []string{"attachments.chinaIdFront"}},
	} {
		form, record := finished(t, c.form)
		c.change(&form, &record)
		record.Content = sealable(form)
		store.record = record
		_, err := s.Submit(t.Context(), writer, Request{})
		if c.code == "" {
			if err != nil {
				t.Error(c.name, err)
			}
			continue
		}
		if refused(t, c.name, err, c.code, c.fields...); store.version.Content != nil {
			t.Error("a version of a refused draft", c.name)
		}
	}
	store.record.Schema, store.record.Content = 3, []byte("nothing")
	_, err := s.Submit(t.Context(), writer, Request{})
	refused(t, "unreadable", err, Unavailable)
}

// Every status of the contract has its place, so a new one cannot be forgotten.
func TestReadProgress(t *testing.T) {
	store, s := deskFor(t)
	var values struct{ KycStatuses, KycStages, StageStatuses []string }
	if err := json.Unmarshal([]byte(source(t, "wallet-values.json")), &values); err != nil {
		t.Fatal(err)
	}
	reached := map[string]time.Time{}
	for i, status := range values.KycStatuses {
		reached[status] = time.Unix(int64(i), 0)
	}
	want := map[string]string{
		"PENDING_INTERNAL":     "IN_PROGRESS WAITING WAITING WAITING",
		"REJECTED_INTERNAL":    "REJECTED@REJECTED_INTERNAL WAITING WAITING WAITING",
		"APPROVED_INTERNAL":    "APPROVED@APPROVED_INTERNAL WAITING WAITING WAITING",
		"PENDING_KYC_VENDOR":   "APPROVED@APPROVED_INTERNAL IN_PROGRESS WAITING WAITING",
		"REJECTED_KYC_VENDOR":  "APPROVED@APPROVED_INTERNAL REJECTED@REJECTED_KYC_VENDOR WAITING WAITING",
		"APPROVED_KYC_VENDOR":  "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR WAITING WAITING",
		"PENDING_VA_PROVIDER":  "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR IN_PROGRESS WAITING",
		"REJECTED_VA_PROVIDER": "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR REJECTED@REJECTED_VA_PROVIDER WAITING",
		"VA_OPENED":            "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED WAITING",
		"ALLOCATING_ADDRESSES": "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED IN_PROGRESS",
		"PROVISIONING_REVIEW":  "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED IN_PROGRESS",
		"ACTIVE":               "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED APPROVED@ACTIVE",
		"SUSPENDED":            "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED APPROVED@ACTIVE",
		Closed:                 "APPROVED@APPROVED_INTERNAL APPROVED@APPROVED_KYC_VENDOR APPROVED@VA_OPENED REJECTED@CLOSED",
		Unsubmitted:            "",
	}
	if len(values.KycStatuses) != len(want) || len(position) != len(want)-1 {
		t.Fatal("another set of statuses", values.KycStatuses)
	}
	for _, status := range values.KycStatuses {
		if status == Closed {
			delete(reached, "ACTIVE") // Such an account is suspended instead.
		}
		store.at = Standing{ID: "P1", Status: status, Reason: "a word", Reached: reached}
		got, err := s.ReadProgress(t.Context(), writer)
		var said []string
		for i, k := range got.Stages {
			if k.Name != values.KycStages[i] || !slices.Contains(values.StageStatuses, k.Status) {
				t.Error("not in the contract", k)
			}
			word := k.Status
			for name, at := range reached {
				if !k.DecidedAt.IsZero() && at.Equal(k.DecidedAt) {
					word += "@" + name
				}
			}
			said = append(said, word)
		}
		if err != nil || got.Status != status || got.Reason != "a word" || strings.Join(said, " ") != want[status] {
			t.Error(status, said, err)
		}
	}
	// An application is closed wherever it was, and the rest of it never comes.
	delete(reached, "APPROVED_KYC_VENDOR")
	store.at = Standing{Status: Closed, Reached: reached}
	got, err := s.ReadProgress(t.Context(), writer)
	if err != nil || got.Stages[0].Status != "APPROVED" || got.Stages[1].Status != "REJECTED" || !got.Stages[1].DecidedAt.Equal(reached[Closed]) || got.Stages[2].Status != "WAITING" || got.Stages[3].Status != "WAITING" {
		t.Error("closed early", got.Stages, err)
	}
	// What the store found a moment later is about the next status.
	for status, again := range map[string]bool{"REJECTED_INTERNAL": true, "PENDING_INTERNAL": false, "SUSPENDED": false, Unsubmitted: false} {
		s.Banking = again
		store.at = Standing{Status: status, Again: status != Unsubmitted}
		if got, err = s.ReadProgress(t.Context(), writer); err != nil || got.Again != again || got.Banking != again {
			t.Error("another future", status, got.Again, got.Banking, err)
		}
	}
	store.at.Again, store.at.Status = false, "REJECTED_INTERNAL"
	if got, err = s.ReadProgress(t.Context(), writer); err != nil || got.Again {
		t.Error("released by nobody", err)
	}
	store.at.Status = "SOMETHING_ELSE"
	_, err = s.ReadProgress(t.Context(), writer)
	refused(t, "unknown status", err, Unavailable)
	store.err = errors.New("broken")
	if _, err = s.ReadProgress(t.Context(), writer); err != store.err || !slices.Equal(slices.Compact(store.asked), []string{"U1"}) {
		t.Error("store", err)
	}
}

// The name is the one of the documents, without the blanks of a missing part.
func TestLegalName(t *testing.T) {
	for _, c := range []struct{ kind, content, want string }{
		{"INDIVIDUAL", `{"fields":{"firstName":"Ada","lastName":"Example","companyName":"Other Ltd"}}`, "Ada Example"},
		{"INDIVIDUAL", `{"fields":{"firstName":"Ada","middleName":" M. ","lastName":"Example"}}`, "Ada M. Example"},
		{"BUSINESS", `{"fields":{"firstName":"Ada","companyName":"Example Trading Ltd","companyNativeName":"X"}}`, "Example Trading Ltd"},
		{"INDIVIDUAL", `{"digest":"d"}`, ""}, {"BUSINESS", "", ""},
	} {
		if got := LegalName(c.kind, []byte(c.content)); got.Reveal() != c.want {
			t.Errorf("%s %s: %q", c.kind, c.content, got.Reveal())
		}
	}
}
