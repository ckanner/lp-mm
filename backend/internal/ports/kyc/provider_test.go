package kyc

import (
	"context"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func fields(pairs ...string) map[string]ports.Secret {
	out := map[string]ports.Secret{}
	for i := 0; i < len(pairs); i += 2 {
		out[pairs[i]] = ports.NewSecret(pairs[i+1])
	}
	return out
}

func TestSubmissionShape(t *testing.T) {
	good := Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: "L1", Fields: fields("lastName", "x"), Hold: func(context.Context, string) error { return nil }}
	company := good
	company.ApplicantType = "BUSINESS"
	company.Documents, company.Open = []Document{{DocumentID: "D1"}}, func(context.Context, string) ([]byte, error) { return nil, nil }
	if !good.Valid() || !company.Valid() {
		t.Fatal("valid submission")
	}
	for name, change := range map[string]func(*Submission){
		"request": func(s *Submission) { s.RequestID = "" }, "application": func(s *Submission) { s.ApplicationID = "a b" },
		"version": func(s *Submission) { s.Version = 0 }, "type": func(s *Submission) { s.ApplicantType = "" }, "fields": func(s *Submission) { s.Fields = nil }, "level": func(s *Submission) { s.Level = "" },
		"nobody holds it": func(s *Submission) { s.Hold = nil }, "closed documents": func(s *Submission) { s.Documents = []Document{{DocumentID: "D1"}} },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
	for state, final := range map[State]bool{Unknown: false, Pending: false, Approved: true, Rejected: true, RejectedFinal: true, "OTHER": false} {
		if state.Final() != final {
			t.Error(state)
		}
	}
}

func TestSubmissionCanonical(t *testing.T) {
	make := func() Submission {
		return Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "BUSINESS", Level: "L1", Fields: fields("a", "1", "b", "2"),
			Owners: []Owner{{OwnerID: "O1", Fields: fields("c", "3")}}, Documents: []Document{{"D1", "slot", "O1", "hash", "image/png"}}}
	}
	good := make().Canonical()
	for range 20 { // Map order must not matter.
		if make().Canonical() != good {
			t.Fatal("unstable")
		}
	}
	for name, change := range map[string]func(*Submission){
		"request": func(s *Submission) { s.RequestID = "R2" }, "application": func(s *Submission) { s.ApplicationID = "A2" }, "version": func(s *Submission) { s.Version = 2 },
		"type": func(s *Submission) { s.ApplicantType = "INDIVIDUAL" }, "level": func(s *Submission) { s.Level = "L2" }, "value": func(s *Submission) { s.Fields = fields("a", "9", "b", "2") },
		"name": func(s *Submission) { s.Fields = fields("a", "1", "z", "2") }, "fewer": func(s *Submission) { s.Fields = fields("a", "1") },
		"owner": func(s *Submission) { s.Owners[0].OwnerID = "O2" }, "owner value": func(s *Submission) { s.Owners[0].Fields = fields("c", "9") },
		"owners": func(s *Submission) { s.Owners = nil }, "document": func(s *Submission) { s.Documents[0].SHA256 = "other" },
		"kind of document": func(s *Submission) { s.Documents[0].MediaType = "image/jpeg" },
	} {
		other := make()
		change(&other)
		if other.Canonical() == good {
			t.Error("same content with another", name)
		}
	}
}

func TestRequest(t *testing.T) {
	if application, version, ok := Request("A:1:12"); application != "A:1" || version != 12 || !ok {
		t.Error(application, version, ok)
	}
	for _, id := range []string{"", "A1", "A1:", ":1", "A1:0", "A1:-1", "A1:+1", "A1:01", "A1:x", "A 1:1", "A1:99999999999999999999"} {
		if application, version, ok := Request(id); application != "" || version != 0 || ok {
			t.Error("accepted", id)
		}
	}
	if text := (Trouble{Code: "BUSY"}).Error(); !strings.HasSuffix(text, ": BUSY") {
		t.Error(text)
	}
}
