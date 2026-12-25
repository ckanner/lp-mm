package postgres

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

var (
	paperIn    = kyc.Paper{Document: kyc.Document{Slot: "ownerId", Owner: "O1"}, ID: "A1", MediaType: "image/png", SHA256: "ab", Size: 7}
	paperAs    = kyc.Sealed{Object: "OBJ", Key: ports.NewSecret(strings.Repeat("k", 32))}
	paperTerms = kyc.Terms{Most: 60, Fits: func(r kyc.Record) bool { return bytes.Equal(r.Content, draftText) }}
	proofTerms = kyc.Terms{Most: 5}
)

func paperRow(slot string, detached bool) sqlStep {
	return rowOf("KycPaper", slot, "O1", "image/png", int32(7), []byte{0xab}, "CLEAN", stamp(walletAt), detached)
}

func TestWalletAdmitPaper(t *testing.T) {
	var got kyc.Paper
	var found bool
	in, terms := paperIn, paperTerms
	ask := func(s *WalletAuth) (err error) {
		got, found, err = s.AdmitPaper(t.Context(), draftWriter, in, terms)
		return err
	}
	live, unknown, none := userRow("ACTIVE", 3, 1, true), sqlError("KycPaper", pgx.ErrNoRows), sqlError("KycPapersFull", pgx.ErrNoRows)
	idle := rowOf("KycUnderWay", false)
	steps := []sqlStep{live, unknown, idle, draftRow(t, "U1"), draftPapers, none}
	if err := walletRun(t, steps, nil, ask); err != nil || found || got != (kyc.Paper{}) {
		t.Error("refused", err)
	}
	// Whoever cannot be read decides nothing.
	for i, k := range steps[:5] {
		if err := walletRun(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), nil, ask); err != walletauth.ErrUnavailable {
			t.Error(k.name, err)
		}
	}
	full := rowOf("KycPapersFull", stamp(walletAt))
	walletPath(t, "too many", append(slices.Clone(steps[:5]), full), walletauth.Limited(walletAt), ask)
	walletPath(t, "no draft", []sqlStep{live, unknown, idle, sqlError("KycDraft", pgx.ErrNoRows)}, walletauth.ErrMissing, ask)
	walletPath(t, "under way", []sqlStep{live, unknown, rowOf("KycUnderWay", true)}, walletauth.ErrConflict, ask)
	walletPath(t, "unverified", []sqlStep{userRow("ACTIVE", 3, 1, false), unknown}, walletauth.ErrUnverified, ask)
	walletPath(t, "disabled", []sqlStep{userRow("DISABLED", 3, 1, true)}, walletauth.ErrUnauthenticated, ask)
	walletPath(t, "another identity", []sqlStep{userRow("ACTIVE", 4, 1, true)}, walletauth.ErrUnauthenticated, ask)
	terms.Fits = func(kyc.Record) bool { return false }
	walletPath(t, "another draft", steps[:5], walletauth.ErrInvalid, ask)

	// The same document again has its first answer, also if no other one may come.
	walletPath(t, "again", []sqlStep{live, paperRow("ownerId", false)}, nil, ask)
	want := paperIn
	want.Status, want.SentAt = "CLEAN", walletAt
	if _ = walletRun(t, []sqlStep{live, paperRow("ownerId", false)}, nil, ask); !found || got != want {
		t.Error("another answer", got)
	}
	walletPath(t, "replaced", []sqlStep{live, paperRow("ownerId", true)}, walletauth.ErrConflict, ask)
	for name, change := range map[string]func(*kyc.Paper){
		"slot": func(p *kyc.Paper) { p.Slot = "passport" }, "owner": func(p *kyc.Paper) { p.Owner = "O2" }, "media type": func(p *kyc.Paper) { p.MediaType = "image/jpeg" },
		"content": func(p *kyc.Paper) { p.SHA256 = "cd" }, "size": func(p *kyc.Paper) { p.Size = 8 },
	} {
		in = paperIn
		change(&in)
		if err := walletRun(t, []sqlStep{live, paperRow("ownerId", false)}, nil, ask); err != walletauth.ErrConflict || found || got != (kyc.Paper{}) {
			t.Error("another", name, err)
		}
	}
	// A proof asks for neither a verified address nor a draft.
	in, terms = paperIn, proofTerms
	if err := walletRun(t, []sqlStep{userRow("ACTIVE", 3, 1, false), unknown, none}, nil, ask); err != nil {
		t.Error("proof", err)
	}
}

func TestWalletAddPaper(t *testing.T) {
	var got kyc.Paper
	add := func(s *WalletAuth) (err error) {
		got, err = s.AddPaper(t.Context(), draftWriter, paperIn, proofTerms, paperAs)
		return err
	}
	start := []sqlStep{userRow("ACTIVE", 3, 1, true), sqlError("KycPaper", pgx.ErrNoRows), sqlError("KycPapersFull", pgx.ErrNoRows)}
	write := []sqlStep{rowOf("DetachKycPaper", []any{"A0"}), countOf("DeleteKycPaper", 1), rowOf("AddKycPaper", stamp(walletAt))}
	want := paperIn
	want.Status, want.SentAt = "QUARANTINED", walletAt
	if err := walletRun(t, append(slices.Clone(start), write...), nil, add); err != nil || got != want {
		t.Error("not added", err)
	}
	for i, k := range write {
		if err := walletRun(t, append(append(slices.Clone(start), write[:i]...), sqlError(k.name, io.EOF)), nil, add); err != walletauth.ErrUnavailable || got != (kyc.Paper{}) {
			t.Error(k.name, err)
		}
	}
	if err := walletRun(t, append(slices.Clone(start), write...), io.EOF, add); err != walletauth.ErrUnknown || got != (kyc.Paper{}) {
		t.Error("commit", err)
	}
	// The other request with this document was faster.
	if err := walletRun(t, []sqlStep{start[0], paperRow("ownerId", false)}, nil, add); err != nil || got.Status != "CLEAN" {
		t.Error("again", err)
	}
	if err := walletRun(t, []sqlStep{start[0], paperRow("ownerId", true)}, nil, add); err != walletauth.ErrConflict {
		t.Error("refused", err)
	}
}

func TestWalletDropPaper(t *testing.T) {
	drop := func(s *WalletAuth) error { return s.DropPaper(t.Context(), draftWriter, "A1") }
	live := userRow("ACTIVE", 3, 1, true)
	walletPath(t, "dropped", []sqlStep{live, paperRow("ownerId", false), rowOf("KycUnderWay", false), rowOf("DetachKycPaper", []any{"A1"}), countOf("DeleteKycPaper", 1)}, nil, drop)
	walletPath(t, "gone already", []sqlStep{live, paperRow("ownerId", true)}, nil, drop)
	walletPath(t, "under way", []sqlStep{live, paperRow("ownerId", false), rowOf("KycUnderWay", true)}, walletauth.ErrConflict, drop)
	walletPath(t, "proof", []sqlStep{live, paperRow("recoveryIdentity", false)}, walletauth.ErrMissing, drop)
	walletPath(t, "disabled", []sqlStep{userRow("DISABLED", 3, 1, true)}, walletauth.ErrUnauthenticated, drop)
	walletPath(t, "another identity", []sqlStep{userRow("ACTIVE", 4, 1, true)}, walletauth.ErrUnauthenticated, drop)
	if err := walletRun(t, []sqlStep{live, sqlError("KycPaper", pgx.ErrNoRows)}, nil, drop); err != walletauth.ErrMissing {
		t.Error("unknown", err)
	}
}

func TestWalletDesk(t *testing.T) {
	s := authFor(t, nil)
	key := strings.Repeat("k", 32)
	row := func(name, object string) sqlStep {
		place := kycDocumentPlace("issuer", "U1", "A1", "ownerId", "O1", "image/png", 7, []byte{0xab}, object)
		return rowOf(name, "U1", "A1", "ownerId", "O1", "image/png", int32(7), []byte{0xab}, "OBJ", s.vault.kyc.seal(place, []byte(key)), int32(1))
	}
	var got kyc.Held
	var found bool
	for name, next := range map[string]func(*WalletAuth) error{
		"NextUncheckedPaper": func(s *WalletAuth) (err error) {
			got, found, err = s.NextUnchecked(t.Context(), kyc.Held{})
			return err
		},
		"NextUselessPaper": func(s *WalletAuth) (err error) {
			got, found, err = s.NextUseless(t.Context(), kyc.Held{})
			return err
		},
	} {
		walletPath(t, name, []sqlStep{row(name, "OBJ")}, nil, next)
		_ = walletRun(t, []sqlStep{row(name, "OBJ")}, nil, next)
		if !found || got != (kyc.Held{UID: "U1", Paper: paperIn, Sealed: paperAs}) {
			t.Error(name, fmt.Sprint(got.Paper))
		}
		// The key of another object does not open. The document is found all the same.
		if err := walletRun(t, []sqlStep{row(name, "OTHER")}, nil, next); err != nil || !found || got.Object != "OBJ" || got.Key != (ports.Secret{}) {
			t.Error(name, "moved", err)
		}
		if err := walletRun(t, []sqlStep{sqlError(name, pgx.ErrNoRows)}, nil, next); err != nil || found {
			t.Error(name, "found nothing", err)
		}
	}
	h := kyc.Held{UID: "U1", Paper: paperIn}
	for rows, want := range map[int64]bool{0: false, 1: true} {
		decide := func(s *WalletAuth) (err error) {
			found, err = s.Decide(t.Context(), h, "CLEAN", "engine")
			return err
		}
		if walletPath(t, "decide", []sqlStep{countOf("DecideKycPaper", rows)}, nil, decide); found {
			t.Error("decided without a commit")
		}
		if _ = walletRun(t, []sqlStep{countOf("DecideKycPaper", rows)}, nil, decide); found != want {
			t.Error("decided", rows, found)
		}
	}
	retire := func(s *WalletAuth) (err error) {
		found, err = s.RetireProof(t.Context())
		return err
	}
	stale := []sqlStep{rowOf("StaleKycProof", "U1", "A1"), userRow("DISABLED", 9, 9, false), countOf("RetireKycProof", 1)}
	if walletPath(t, "retire", stale, nil, retire); found {
		t.Error("retired without a commit")
	}
	if _ = walletRun(t, stale, nil, retire); !found {
		t.Error("not retired")
	}
	if err := walletRun(t, []sqlStep{sqlError("StaleKycProof", pgx.ErrNoRows)}, nil, retire); err != nil || found {
		t.Error("retired nothing", err)
	}
	walletPath(t, "purge", []sqlStep{countOf("PurgeKycPaper", 1)}, nil, func(s *WalletAuth) error { return s.Purged(t.Context(), h) })
	var names []string
	need := func(objects ...string) func(*WalletAuth) error {
		return func(s *WalletAuth) (err error) {
			names, err = s.Needed(t.Context(), docstore.Clean, objects)
			return err
		}
	}
	walletPath(t, "needed", []sqlStep{rowOf("NeededKycObjects", []any{"OBJ"})}, nil, need("OBJ", "OTHER"))
	if _ = walletRun(t, []sqlStep{rowOf("NeededKycObjects", []any{"OBJ"})}, nil, need("OBJ", "OTHER")); !slices.Equal(names, []string{"OBJ"}) {
		t.Error(names)
	}
	if err := need()(authFor(t, nil)); err != nil || names != nil {
		t.Error("asked for nothing", err)
	}
}
