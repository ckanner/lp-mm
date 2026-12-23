package kyc

import "testing"

func TestSubmissionShape(t *testing.T) {
	good := Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Fields: map[string]string{"lastName": "x"}}
	company := good
	company.ApplicantType = "BUSINESS"
	if !good.Valid() || !company.Valid() {
		t.Fatal("valid submission")
	}
	for name, change := range map[string]func(*Submission){
		"request": func(s *Submission) { s.RequestID = "" }, "application": func(s *Submission) { s.ApplicationID = "a b" },
		"version": func(s *Submission) { s.Version = 0 }, "type": func(s *Submission) { s.ApplicantType = "" }, "fields": func(s *Submission) { s.Fields = nil },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
	for state, final := range map[State]bool{Unknown: false, Pending: false, Approved: true, Rejected: true, "OTHER": false} {
		if state.Final() != final {
			t.Error(state)
		}
	}
}
