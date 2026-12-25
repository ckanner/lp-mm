package postgres

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestKycDossier(t *testing.T) {
	s := authFor(t, nil)
	dossier := func(text string, version int64) sqlStep {
		return rowOf("KycDossier", "U1", "INDIVIDUAL", int32(3), s.vault.kyc.seal(kycVersionPlace("issuer", "U1", "A1", version, "INDIVIDUAL", 3), []byte(text)), int32(1))
	}
	key := strings.Repeat("k", 32)
	place := kycDocumentPlace("issuer", "U1", "D1", "passport", "", "image/png", 7, []byte{0xab}, "OBJ")
	papers := rowOf("KycDossierPapers", []any{"U1", "D1", "passport", "", "image/png", int32(7), []byte{0xab}, "OBJ", s.vault.kyc.seal(place, []byte(key)), int32(1)})
	mine := asked("SENDING", "w1", "", "", 1, 0)
	job := kyc.Job{Task: kyc.Send, ID: "A1", Version: 2, RequestID: "A1:2", Owner: "w1", Attempt: 1}
	text := `{"digest":"d","fields":{"firstName":"Ada"}}`

	var got kyc.Dossier
	read := func(s *WalletAuth) (err error) {
		got, err = channelOf(t, s, new([]inbox.Incident)).Dossier(t.Context(), job)
		return err
	}
	steps := []sqlStep{mine, dossier(text, 2), papers}
	walletPath(t, "dossier", steps, nil, read)
	want := kyc.Dossier{Fields: map[string]string{"firstName": "Ada"}, Papers: []kyc.Paper{{Document: kyc.Document{Slot: "passport"}, ID: "D1", MediaType: "image/png", SHA256: "ab", Size: 7}}}
	if err := walletRun(t, steps, nil, read); err != nil || !reflect.DeepEqual(got, want) {
		t.Error(got, err)
	}
	for name, step := range map[string]sqlStep{"of another version": dossier(text, 1), "no JSON": dossier("[", 2)} {
		if err := walletRun(t, []sqlStep{mine, step, papers}, nil, read); err != kyc.ErrSealed || !reflect.DeepEqual(got, kyc.Dossier{}) {
			t.Error(name, got, err)
		}
	}

	var held kyc.Held
	document := "D1"
	open := func(s *WalletAuth) (err error) {
		held, err = channelOf(t, s, new([]inbox.Incident)).Open(t.Context(), job, document)
		return err
	}
	view := countOf("ViewKycPaper", 1)
	walletPath(t, "document", []sqlStep{mine, papers, view}, nil, open)
	if err := walletRun(t, []sqlStep{mine, papers, view}, nil, open); err != nil || held.Key != ports.NewSecret(key) || held.Object != "OBJ" || held.UID != "U1" || !reflect.DeepEqual(held.Paper, want.Papers[0]) {
		t.Error("another document", err)
	}
	document = "D2"
	if err := walletRun(t, []sqlStep{mine, papers}, nil, open); err != walletauth.ErrMissing || held != (kyc.Held{}) {
		t.Error("a document of somebody else", err)
	}

	// Whoever has lost the request, or never had it, reads nothing.
	other := asked("SENDING", "w2", "", "", 1, 0)
	for name, step := range map[string]sqlStep{"lost": other, "gone": sqlError("LockKycStep", pgx.ErrNoRows)} {
		if err := walletRun(t, []sqlStep{step}, nil, read); err != walletauth.ErrConflict {
			t.Error(name, err)
		}
		if err := walletRun(t, []sqlStep{step}, nil, open); err != walletauth.ErrConflict {
			t.Error(name, err)
		}
	}
	job.Task, job.Attempt = kyc.Find, 5
	if err := walletRun(t, []sqlStep{asked("UNKNOWN", "w1", "", "", 1, 0)}, nil, open); err != walletauth.ErrConflict {
		t.Error("a search reads documents", err)
	}
}

func TestMarkKyc(t *testing.T) {
	at := kyc.Health{Status: "UNKNOWN", Code: kyc.Unconfigured}
	mark := func(s *WalletAuth) error { return s.MarkKyc(context.Background(), "sim", at) }
	walletPath(t, "mark", []sqlStep{countOf("MarkChannel", 1)}, nil, mark)
	// The account answers. That is not enough while it keeps an application from us.
	at = kyc.Health{Status: "ONLINE"}
	walletPath(t, "online", []sqlStep{rowOf("KycHidden", false), countOf("MarkChannel", 1)}, nil, mark)
	for hidden, want := range map[bool][]any{false: {"ONLINE", ""}, true: {"DEGRADED", kyc.Hidden}} {
		runs := &inboxRuns{t: t, args: map[string][]any{}, runs: []inboxRun{{steps: []sqlStep{rowOf("KycHidden", hidden), countOf("MarkChannel", 1)}}}}
		s := authFor(t, nil)
		s.store = New(runs)
		if err := mark(s); err != nil || !reflect.DeepEqual(runs.args["MarkChannel"][3:], want) {
			t.Error(hidden, runs.args["MarkChannel"], err)
		}
	}
}
