package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
)

var submission = kyc.Request{Key: "S1", ID: "P1", Revision: 4}

// beginsOnce has lost its database after the first transaction.
type beginsOnce struct{ *scriptTx }

func (b beginsOnce) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if b.begin > 0 {
		b.beginErr = io.EOF
	}
	return b.scriptTx.BeginTx(ctx, opts)
}

func TestWalletSubmit(t *testing.T) {
	var got kyc.Standing
	var judged int
	var refusal error
	in := submission
	submit := func(s *WalletAuth) (err error) {
		got, err = s.Submit(t.Context(), draftWriter, in, func(r kyc.Record) (kyc.Version, error) {
			if judged++; !reflect.DeepEqual(r, draftRecord) {
				t.Error("judged another draft", r.ID)
			}
			return kyc.Version{Digest: "d1", Content: []byte("{}"), Owners: []kyc.Share{{ID: "O1", Principal: true, Percent: "25.5"}, {ID: "O2", Controls: true}}, Papers: []string{"A1"}}, refusal
		})
		return err
	}
	live, fresh, idle := userRow("ACTIVE", 3, 1, true), sqlError("KycSubmission", pgx.ErrNoRows), rowOf("KycUnderWay", false)
	ask := []sqlStep{live, fresh, idle, draftRow(t, "U1"), draftPapers}
	steps := func(last sqlStep) []sqlStep {
		return append(slices.Clone(ask), last, rowOf("AddKycApplication", stamp(walletAt)), countOf("AddKycOwner", 1), countOf("AddKycOwner", 1), countOf("BindKycPapers", 1), countOf("AddKycSubmitted", 1))
	}
	first := steps(sqlError("KycStanding", pgx.ErrNoRows))
	want := kyc.Standing{ID: "P1", Type: "BUSINESS", Status: "PENDING_INTERNAL", Version: 1, SubmittedAt: walletAt}
	if err := walletRun(t, first, nil, submit); err != nil || !reflect.DeepEqual(got, want) || judged != 1 {
		t.Error("the first version", got, err)
	}
	next := steps(rowOf("KycStanding", "P1", int64(2), "BUSINESS", "REJECTED_INTERNAL", stamp(walletAt)))
	numberedPath(t, "next", 2, next, nil, submit)
	if err := walletRun(t, next, nil, submit); err != nil || got.Version != 3 {
		t.Error("the next version", got.Version, err)
	}
	if err := walletRun(t, first, io.EOF, submit); err != walletauth.ErrUnknown || !reflect.DeepEqual(got, kyc.Standing{}) {
		t.Error("commit", got, err)
	}

	// The same request again. Its version may be refused by now, and so may be
	// another one after it.
	judged = 0
	old := rowOf("KycSubmission", "P1", int64(2), "BUSINESS", int64(4), stamp(walletAt))
	want.Version = 2
	numberedPath(t, "again", 2, []sqlStep{live, old}, nil, submit)
	if err := submit(authFor(t, &scriptTx{fakeTx: &fakeTx{t: t, beginErr: io.EOF}})); err != walletauth.ErrUnknown {
		t.Error("nobody has looked for the number", err)
	}
	for _, user := range []sqlStep{live, userRow("ACTIVE", 3, 1, false)} {
		if err := walletRun(t, []sqlStep{user, old}, nil, submit); err != nil || !reflect.DeepEqual(got, want) {
			t.Error("another answer", got, err)
		}
	}
	for name, other := range map[string]kyc.Request{"draft": {Key: "S1", ID: "P1", Revision: 5}, "application": {Key: "S1", ID: "P2", Revision: 4}} {
		in = other
		if err := walletRun(t, []sqlStep{live, old}, nil, submit); err != walletauth.ErrConflict || got.ID != "" {
			t.Error("the key of another", name, err)
		}
	}
	in = submission

	stale := walletauth.Refusal{Code: kyc.Stale}
	numberedPath(t, "disabled", 1, []sqlStep{userRow("DISABLED", 3, 1, true)}, walletauth.ErrUnauthenticated, submit)
	numberedPath(t, "another identity", 1, []sqlStep{userRow("ACTIVE", 4, 1, true)}, walletauth.ErrUnauthenticated, submit)
	if err := walletRun(t, []sqlStep{userRow("ACTIVE", 3, 1, false), fresh}, nil, submit); err != walletauth.ErrUnverified {
		t.Error("unverified", err)
	}
	if err := walletRun(t, []sqlStep{live, fresh, rowOf("KycUnderWay", true)}, nil, submit); err != walletauth.ErrConflict {
		t.Error("under way", err)
	}
	if err := walletRun(t, []sqlStep{live, fresh, idle, sqlError("KycDraft", pgx.ErrNoRows)}, nil, submit); err != walletauth.ErrMissing {
		t.Error("no draft", err)
	}
	in.ID = "P2"
	if err := walletRun(t, ask[:4], nil, submit); err != walletauth.ErrMissing {
		t.Error("the number of another application", err)
	}
	in = submission
	for _, in.Revision = range []int64{3, 5} {
		if err := walletRun(t, ask[:4], nil, submit); err != stale {
			t.Error("another revision", err)
		}
	}
	in = submission
	if err := walletRun(t, []sqlStep{live, fresh, idle, draftRow(t, "U2")}, nil, submit); err != walletauth.ErrUnavailable || judged != 0 {
		t.Error("judged what does not open", judged, err)
	}
	again := []sqlStep{live, fresh, sqlError("KycUnderWay", &pgconn.PgError{Code: "40P01"}), sqlError("LockWalletUser", io.EOF)}
	if err := walletRun(t, again, nil, submit); err != walletauth.ErrUnknown {
		t.Error("the second try has not looked for the number", err)
	}
	// Nor has one that does not even begin. The lock of the first one is gone.
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: again[:3]}
	for _, k := range tx.script {
		tx.steps = append(tx.steps, k.step)
	}
	s := authFor(t, tx)
	s.store = New(beginsOnce{tx})
	if err := submit(s); err != walletauth.ErrUnknown || tx.begin != 2 {
		t.Error("the second try has not begun", tx.begin, err)
	}
	refusal = kyc.Refusal{Code: kyc.Incomplete, Fields: []string{"ssn"}}
	if err := walletRun(t, ask, nil, submit); !reflect.DeepEqual(err, refusal) || got.ID != "" {
		t.Error("refused", err)
	}
	// Whoever cannot be sure of the end does not hand on the reason either.
	if err := walletRun(t, ask, io.EOF, submit); err != walletauth.ErrUnknown {
		t.Error("refused without an end", err)
	}
}

// What is written opens at its own place and nowhere else.
func TestWalletSubmitSeals(t *testing.T) {
	s := authFor(t, nil)
	v := s.vault.kyc
	place := kycVersionPlace("issuer", "U1", "P1", 2, "BUSINESS", 3)
	owner := kycOwnerPlace("issuer", "U1", "P1", 2, "O1", true, "25.5", false)
	for name, c := range map[string]struct{ at, other []byte }{
		"customer":    {place, kycVersionPlace("issuer", "U2", "P1", 2, "BUSINESS", 3)},
		"version":     {place, kycVersionPlace("issuer", "U1", "P1", 1, "BUSINESS", 3)},
		"type":        {place, kycVersionPlace("issuer", "U1", "P1", 2, "INDIVIDUAL", 3)},
		"schema":      {place, kycVersionPlace("issuer", "U1", "P1", 2, "BUSINESS", 2)},
		"owner":       {owner, kycOwnerPlace("issuer", "U1", "P1", 2, "O2", true, "25.5", false)},
		"principal":   {owner, kycOwnerPlace("issuer", "U1", "P1", 2, "O1", false, "25.5", false)},
		"share":       {owner, kycOwnerPlace("issuer", "U1", "P1", 2, "O1", true, "50", false)},
		"control":     {owner, kycOwnerPlace("issuer", "U1", "P1", 2, "O1", true, "25.5", true)},
		"other table": {place, owner},
	} {
		sealed := v.seal(c.at, []byte("text"))
		if text, err := v.unseal(1, c.at, sealed); err != nil || !bytes.Equal(text, []byte("text")) {
			t.Error("does not open", name, err)
		}
		if _, err := v.unseal(1, c.other, sealed); err == nil {
			t.Error("opens for another", name)
		}
	}
}

func TestWalletStanding(t *testing.T) {
	var got kyc.Standing
	read := func(s *WalletAuth) (err error) {
		got, err = s.Standing(t.Context(), "U1")
		return err
	}
	row := rowOf("KycStanding", "P1", int64(2), "INDIVIDUAL", "REJECTED_INTERNAL", stamp(walletAt))
	event := func(to, reason string, after time.Duration) []any {
		return []any{to, reason, stamp(walletAt.Add(after))}
	}
	busy, idle := rowOf("KycUnderWay", true), rowOf("KycUnderWay", false)
	steps := []sqlStep{row, idle, rowOf("KycReviews", event("PENDING_INTERNAL", "", 0), event("REJECTED_INTERNAL", "Send it again.", time.Hour))}
	walletPath(t, "read", steps, nil, read)
	_ = walletRun(t, steps, nil, read)
	want := kyc.Standing{ID: "P1", Type: "INDIVIDUAL", Status: "REJECTED_INTERNAL", Reason: "Send it again.", Version: 2, SubmittedAt: walletAt, Again: true,
		Reached: map[string]time.Time{"PENDING_INTERNAL": walletAt, "REJECTED_INTERNAL": walletAt.Add(time.Hour)}}
	if !reflect.DeepEqual(got, want) {
		t.Error("another standing", got)
	}
	// A word on anything but the present refusal is not for this answer, and an
	// account that was stopped for a while is as old as it was.
	steps = []sqlStep{rowOf("KycStanding", "P1", int64(2), "INDIVIDUAL", "ACTIVE", stamp(walletAt)), busy,
		rowOf("KycReviews", event("ACTIVE", "", 0), event("SUSPENDED", "Under review.", time.Hour), event("ACTIVE", "Welcome back.", 2*time.Hour))}
	if err := walletRun(t, steps, nil, read); err != nil || got.Reason != "" || got.Again || !got.Reached["ACTIVE"].Equal(walletAt) {
		t.Error("another history", got, err)
	}
	if err := walletRun(t, []sqlStep{sqlError("KycStanding", pgx.ErrNoRows)}, nil, read); err != nil || !reflect.DeepEqual(got, kyc.Standing{Status: "UNSUBMITTED"}) {
		t.Error("nothing submitted", got, err)
	}
	if err := walletRun(t, steps, errors.New("lost"), read); err != walletauth.ErrUnavailable && err != walletauth.ErrUnknown {
		t.Error("commit", err)
	}
}
