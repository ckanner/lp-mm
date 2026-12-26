package postgres

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	payeeOwner   = walletauth.Session{UID: "U1", Email: walletEmail, Revision: 3}
	payeeContent = payees.Content{Label: "mine", Target: payees.Target{Rail: "USD_ABA", Holder: "h", Bank: "b", Number: "123456789", Code: "021000021"}, Full: ports.NewSecret("full"), Place: ports.NewSecret("place")}
	payeeEntry   = payees.Entry{ID: "B1", Number: "N1", Rail: "USD_ABA", Currency: "USD", Shown: "****6789", Content: payeeContent}
	payeeProof   = walletauth.Proof{Factor: "F1", Step: 7}
	payeeToken   = []byte("digest of the link")
	noTime       = pgtype.Timestamptz{}
)

// storedPayee is the record of payeeEntry, under the key of this version.
func storedPayee(t *testing.T, version int32, deleted pgtype.Timestamptz) (number, listed []any) {
	t.Helper()
	s := newKeyFor(t, New(nil), "issuer", version)
	sealed := s.vault.seal(payeePlace("issuer", "W1", "B1", "USD_ABA", "****6789"), payeeContent.Bytes())
	listed = []any{"W1", "B1", pgtype.Text{String: "N1", Valid: true}, "USD_ABA", sealed, version, "****6789", stamp(walletAt), true}
	number = append(slices.Clone(listed), deleted, payeeIntent(s.vault.keys[version].digest, "issuer", "W1", payeeContent), version)
	return number, listed
}

func textLog(t *testing.T) *strings.Builder {
	t.Helper()
	out, before := new(strings.Builder), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return out
}

func payerRow(status string, fund, factor bool, cools pgtype.Timestamptz) sqlStep {
	return rowOf("WalletPayer", "W1", status, fund, factor, cools)
}

func isPayee(t *testing.T, name string, got payees.Payee, verified, deleted bool) {
	t.Helper()
	want := payees.Payee{ID: "B1", Number: "N1", Label: "mine", Rail: "USD_ABA", Currency: "USD", Holder: "h", Bank: "b", Shown: "****6789", Verified: verified, CreatedAt: walletAt}
	if deleted {
		want.DeletedAt = walletAt
	}
	if got != want {
		t.Error(name, "another record", got.ID, got.CreatedAt, got.DeletedAt)
	}
}

// The first statements look for the number. Until they have, nobody may say that it
// is free, and once it was found nobody may say so either.
func TestWalletPayeeNumber(t *testing.T) {
	var got payees.Payee
	var found bool
	e := payeeEntry
	find := func(s *WalletAuth) (err error) {
		got, found, err = s.FindPayee(t.Context(), walletWho, payeeOwner, e)
		return err
	}
	live, ready := userRow("ACTIVE", 3, 1, true), payerRow("ACTIVE", true, true, noTime)
	fresh := []sqlStep{live, sqlError("WalletPayeeByNumber", pgx.ErrNoRows)}
	numberedPath(t, "free", 2, append(fresh, ready), nil, find)
	if err := walletRun(t, append(fresh, ready), nil, find); err != nil || found || got.ID != "" {
		t.Error("free", found, err)
	}
	soon := stamp(walletAt.Add(time.Hour))
	for name, c := range map[string]struct {
		steps []sqlStep
		want  error
	}{
		"disabled":         {[]sqlStep{userRow("DISABLED", 3, 1, true), fresh[1]}, walletauth.ErrUnauthenticated},
		"another identity": {[]sqlStep{userRow("ACTIVE", 4, 1, true), fresh[1]}, walletauth.ErrUnauthenticated},
		"no address":       {[]sqlStep{userRow("ACTIVE", 3, 1, false), fresh[1]}, walletauth.ErrUnverified},
		"no fund password": {append(fresh, payerRow("ACTIVE", false, false, noTime)), walletauth.ErrNoFundPassword},
		"no authenticator": {append(fresh, payerRow("ACTIVE", true, false, noTime)), walletauth.ErrNoFactor},
		"no account":       {append(fresh, payerRow("", true, true, noTime)), errKYC},
		"suspended":        {append(fresh, payerRow("SUSPENDED", true, true, soon)), errSuspended},
		"cooling":          {append(fresh, payerRow("ACTIVE", true, true, soon)), walletauth.Cooling(soon.Time)},
	} {
		if err := walletRun(t, c.steps, nil, find); err != c.want || found {
			t.Error(name, err)
		}
	}

	row, _ := storedPayee(t, 1, stamp(walletAt))
	stored := []sqlStep{live, rowOf("WalletPayeeByNumber", row...)}
	open := append(slices.Clone(stored), further(notLocked), further(notLocked))
	numberedPath(t, "again", len(open), open, nil, find)
	if err := walletRun(t, open, nil, find); err != nil || !found {
		t.Error("again", found, err)
	}
	isPayee(t, "again", got, true, true)
	event := countOf("AddWalletEvent", 1)
	locked := append(slices.Clone(stored), further(notLocked), further(soon)) // Its start is in the log.
	numberedPath(t, "locked", len(locked), locked, walletauth.Limited(soon.Time), find)
	e.Content.Label = "another"
	clash := slices.Concat(open, counted(notLocked, false), counted(notLocked, false), []sqlStep{event})
	numberedPath(t, "another content", len(clash), clash, walletauth.ErrConflict, find)
	// The fifth of a quarter of an hour, which is also the tenth of the day, starts both locks.
	last := slices.Concat(open, tallied(notLocked, false, 5), []sqlStep{event}, tallied(notLocked, false, 10), []sqlStep{event, event})
	numberedPath(t, "the last one", len(last), last, walletauth.ErrConflict, find)
	// The limit goes first, so that an old number tells nothing any more.
	if err := walletRun(t, locked, nil, find); err != walletauth.Limited(soon.Time) || found {
		t.Error("locked for another content", err)
	}
	// Without its key nobody can tell, whatever the content is.
	gone, _ := storedPayee(t, 9, noTime)
	out := textLog(t)
	unread := append([]sqlStep{live, rowOf("WalletPayeeByNumber", gone...)}, further(notLocked), further(notLocked), event)
	numberedPath(t, "no key", len(unread), unread, walletauth.ErrUnknown, find)
	if text := out.String(); !strings.Contains(text, "密钥版本读不到 what=number record=B1 version=9\n") {
		t.Error("nobody hears of the key", text)
	}
	// What does not open exists all the same.
	e = payeeEntry
	broken := slices.Clone(row)
	broken[4] = make([]byte, 40)
	if err := walletRun(t, append([]sqlStep{live, rowOf("WalletPayeeByNumber", broken...)}, further(notLocked), further(notLocked)), nil, find); err != walletauth.ErrUnknown || !strings.Contains(out.String(), "密文打不开 what=number record=B1 version=1\n") {
		t.Error("does not open", err, out)
	}
}

// addSteps are those of a new record, up to its first write and from there on.
func addSteps(t *testing.T) (before, writes []sqlStep) {
	t.Helper()
	s := authFor(t, nil)
	before = []sqlStep{userRow("ACTIVE", 3, 1, true), sqlError("WalletPayeeByNumber", pgx.ErrNoRows), payerRow("ACTIVE", true, true, noTime), rowOf("WalletCodeFresh", true), further(notLocked), further(notLocked),
		rowOf("WalletTargetToken", s.linkFor(1, "W1", payeeContent))}
	before = append(append(before, placeIs(t, false, 0)...), rowOf("WalletPayeePlace", "", int32(0)))
	return before, []sqlStep{countOf("SpendWalletCode", 1), countOf("UseWalletToken", 1), rowOf("AddWalletPayee", stamp(walletAt)), countOf("AddWalletEvent", 1)}
}

func TestWalletPayeeAdd(t *testing.T) {
	var got payees.Payee
	var found bool
	e, proof := payeeEntry, payeeProof
	add := func(s *WalletAuth) (err error) {
		got, found, err = s.AddPayee(t.Context(), walletWho, payeeOwner, e, payeeToken, proof)
		return err
	}
	before, writes := addSteps(t)
	all, event := slices.Concat(before, writes), countOf("AddWalletEvent", 1)
	numberedPath(t, "new", 2, all, nil, add)
	if err := walletRun(t, all, nil, add); err != nil || found {
		t.Error("new", found, err)
	}
	isPayee(t, "new", got, false, false)
	// A link under the key before is as good.
	older := slices.Clone(all)
	older[6] = rowOf("WalletTargetToken", authFor(t, nil).linkFor(2, "W1", payeeContent))
	if err := walletRun(t, older, nil, add); err != nil {
		t.Error("the link of another key", err)
	}
	row, _ := storedPayee(t, 1, noTime)
	again := append([]sqlStep{before[0], rowOf("WalletPayeeByNumber", row...)}, further(notLocked), further(notLocked))
	proof.Refusal, proof.Reason = walletauth.ErrCode, "BAD_CODE" // The same code a second time.
	numberedPath(t, "again", len(again), again, nil, add)
	if err := walletRun(t, again, nil, add); err != nil || !found {
		t.Error("again", found, err)
	}
	isPayee(t, "again", got, true, false)

	// Whoever lacks a secret learns nothing else.
	refused := func(name string, steps []sqlStep, want error) {
		t.Helper()
		numberedPath(t, name, 2, append(slices.Clone(steps), event), want, add)
	}
	refused("wrong code", before[:3], walletauth.ErrCode)
	proof = payeeProof
	refused("used code", append(slices.Clone(before[:3]), rowOf("WalletCodeFresh", false)), walletauth.ErrCode)
	// While a lock runs nothing is added to the log, which has its start.
	soon := stamp(walletAt.Add(time.Hour))
	numberedPath(t, "no looks at links left", 2, append(slices.Clone(before[:4]), further(soon), further(notLocked)), walletauth.Limited(soon.Time), add)
	proof = walletauth.Proof{Refusal: walletauth.Limited(soon.Time)}
	numberedPath(t, "no looks at secrets left", 2, before[:3], walletauth.Limited(soon.Time), add)
	proof = payeeProof
	link := func(subject string) []sqlStep {
		return append(slices.Clone(before[:6]), rowOf("WalletTargetToken", subject))
	}
	wrong := slices.Concat(counted(notLocked, false), counted(notLocked, false))
	refused("no link", append(link(""), wrong...), walletauth.ErrToken)
	other := payeeContent
	other.Full = ports.NewSecret("another target")
	refused("the link of another target", append(link(authFor(t, nil).linkFor(1, "W1", other)), wrong...), walletauth.ErrToken)
	refused("the link of another account", append(link(authFor(t, nil).linkFor(1, "W2", payeeContent)), wrong...), walletauth.ErrToken)
	out := textLog(t)
	refused("a link without its key", link("9:00"), walletauth.ErrToken)
	if text := out.String(); !strings.Contains(text, "密钥版本读不到 what=link record=\"\" version=9\n") {
		t.Error("nobody hears of the key", text)
	}
	place := func(saved string, unreadable int32) []sqlStep {
		return append(slices.Clone(before[:9]), rowOf("WalletPayeePlace", saved, unreadable))
	}
	refused("saved", place("B0", 0), payees.ErrSaved)
	refused("closed by the staff", append(slices.Clone(before[:7]), placeIs(t, true, 9)...), payees.ErrTarget)
	// It might be the same place.
	refused("closed under a key that is gone", append(slices.Clone(before[:7]), placeIs(t, false, 9)...), walletauth.ErrUnavailable)
	if !strings.Contains(out.String(), "密钥版本读不到 what=\"closed targets\" record=\"\" version=9\n") {
		t.Error("nobody hears of the key", out)
	}
	refused("saved under a key that is gone", place("B0", 9), walletauth.ErrUnavailable)
	if !strings.Contains(out.String(), "密钥版本读不到 what=\"saved targets\" record=\"\" version=9\n") {
		t.Error("nobody hears of the key", out)
	}
	e.Wrong = walletauth.Refusal{Code: "TARGET_INVALID"}
	refused("a wrong target", before[:9], e.Wrong)
	e.Wrong = nil

	// What the writes find takes everything back, and leaves its trace on its own.
	for name, c := range map[string]struct {
		at   int
		want error
	}{"code": {0, walletauth.ErrCode}, "link": {1, walletauth.ErrToken}} {
		late := slices.Concat(before, writes[:c.at], []sqlStep{countOf(writes[c.at].name, 0)})
		for _, trace := range []sqlStep{event, sqlError("AddWalletEvent", io.EOF)} {
			if err := walletRun(t, append(slices.Clone(late), trace), nil, add); err != c.want || got.ID != "" {
				t.Error(name, "was used meanwhile", err)
			}
		}
	}
	clash := &pgconn.PgError{Code: "23505", ConstraintName: "wallet_beneficiary_request"}
	if err := walletRun(t, slices.Concat(before, writes[:2], []sqlStep{sqlError("AddWalletPayee", clash)}), nil, add); err != walletauth.ErrUnknown {
		t.Error("the number was taken meanwhile", err)
	}
	clash.ConstraintName = "wallet_beneficiary_target"
	if err := walletRun(t, slices.Concat(before, writes[:2], []sqlStep{sqlError("AddWalletPayee", clash)}), nil, add); err != walletauth.ErrUnavailable {
		t.Error("the place was taken meanwhile", err)
	}
}

func TestWalletPayeeMail(t *testing.T) {
	var again time.Time
	e := payeeEntry
	mail := func(s *WalletAuth) (err error) {
		again, err = s.MailPayee(t.Context(), walletWho, payeeOwner, e, walletauth.Link{Digest: payeeToken, Purpose: "VERIFY_BENEFICIARY", Letter: walletauth.Letter{Template: "mail.verifyBeneficiary"}})
		return err
	}
	// Neither secret is needed yet, nor the end of the cooldown.
	soon := stamp(walletAt.Add(time.Hour))
	live, ready := userRow("ACTIVE", 3, 1, true), payerRow("ACTIVE", false, false, soon)
	all := slices.Concat([]sqlStep{live, ready, further(notLocked), countOf("PrepareWalletGuard", 1), countOf("TakeWalletTurn", 1), rowOf("WalletTurnEnds", soon)}, counted(notLocked, false),
		[]sqlStep{countOf("AddWalletToken", 1), countOf("AddWalletMail", 1), countOf("AddWalletEvent", 1)})
	walletPath(t, "letter", all, nil, mail)
	if err := walletRun(t, all, nil, mail); err != nil || !again.Equal(soon.Time) {
		t.Error("letter", again, err)
	}
	walletPath(t, "no account", []sqlStep{live, payerRow("", false, false, noTime)}, errKYC, mail)
	walletPath(t, "enough", append(slices.Clone(all[:2]), further(soon)), walletauth.Limited(soon.Time), mail)
	walletPath(t, "too soon", append(slices.Clone(all[:4]), countOf("TakeWalletTurn", 0), all[5]), walletauth.Limited(soon.Time), mail)
	e.Wrong = walletauth.Refusal{Code: "TARGET_INVALID"}
	walletPath(t, "a wrong target", all[:2], e.Wrong, mail)
}

func TestWalletPayeeReads(t *testing.T) {
	number, listed := storedPayee(t, 1, stamp(walletAt))
	var items []payees.Payee
	list := func(s *WalletAuth) (err error) {
		items, err = s.Payees(t.Context(), "U1", "", 3)
		return err
	}
	open, closed := placeIs(t, false, 0)[1], placeIs(t, true, 0)[1]
	page := []sqlStep{rowOf("WalletPayees", listed, listed), open}
	walletPath(t, "list", page, nil, list)
	if err := walletRun(t, page, nil, list); err != nil || len(items) != 2 {
		t.Fatal("list", len(items), err)
	}
	isPayee(t, "list", items[1], true, false)
	// What the staff have closed is left out, and more is read until the page is full.
	other := payeeContent
	other.Place = ports.NewSecret("elsewhere")
	free := slices.Clone(listed)
	free[1], free[4] = "B2", authFor(t, nil).vault.seal(payeePlace("issuer", "W1", "B2", "USD_ABA", "****6789"), other.Bytes())
	for name, c := range map[string]struct {
		steps []sqlStep
		want  int
	}{
		"nothing":             {[]sqlStep{rowOf("WalletPayees")}, 0},
		"only closed ones":    {[]sqlStep{rowOf("WalletPayees", listed, listed, listed), closed, rowOf("WalletPayees")}, 0},
		"a page of others":    {[]sqlStep{rowOf("WalletPayees", listed, free, listed), closed, rowOf("WalletPayees", free, listed, free), closed}, 3},
		"more than a page":    {[]sqlStep{rowOf("WalletPayees", listed, free, free), closed, rowOf("WalletPayees", free, free, free), closed}, 3},
		"the end of a page":   {[]sqlStep{rowOf("WalletPayees", free, listed, free), closed, rowOf("WalletPayees", listed), closed}, 2},
		"a full page at once": {[]sqlStep{rowOf("WalletPayees", free, free, free), closed}, 3},
	} {
		if err := walletRun(t, c.steps, nil, list); err != nil || len(items) != c.want || slices.ContainsFunc(items, func(p payees.Payee) bool { return p.ID != "B2" }) {
			t.Error(name, items, err)
		}
	}
	quiet := textLog(t)
	if err := walletRun(t, []sqlStep{rowOf("WalletPayees", listed), placeIs(t, false, 9)[1]}, nil, list); err != walletauth.ErrUnavailable || items != nil || !strings.Contains(quiet.String(), "密钥版本读不到 what=\"closed targets\" record=\"\" version=9\n") {
		t.Error("a list that cannot be compared", items, err, quiet)
	}
	var one payees.Payee
	look := func(s *WalletAuth) (err error) {
		one, err = s.PayeeByNumber(t.Context(), "U1", "N1")
		return err
	}
	walletPath(t, "lookup", []sqlStep{rowOf("WalletPayeeByNumber", number...)}, nil, look)
	if err := walletRun(t, []sqlStep{rowOf("WalletPayeeByNumber", number...)}, nil, look); err != nil {
		t.Error("lookup", err)
	}
	isPayee(t, "lookup", one, true, true)
	if err := walletRun(t, []sqlStep{sqlError("WalletPayeeByNumber", pgx.ErrNoRows)}, nil, look); err != walletauth.ErrMissing {
		t.Error("lookup of nothing", err)
	}
	// One that does not open is not a missing one.
	number, listed = storedPayee(t, 9, noTime)
	torn, bent := storedPayee(t, 1, noTime)
	torn[4], bent[4] = make([]byte, 40), make([]byte, 40)
	for want, c := range map[string]struct {
		step sqlStep
		call func(*WalletAuth) error
	}{
		"收款方式所用的密钥版本读不到 what=list record=B1 version=9\n": {rowOf("WalletPayees", listed), list}, "收款方式所用的密钥版本读不到 what=lookup record=B1 version=9\n": {rowOf("WalletPayeeByNumber", number...), look},
		"收款方式的密文打不开 what=list record=B1 version=1\n": {rowOf("WalletPayees", bent), list}, "收款方式的密文打不开 what=lookup record=B1 version=1\n": {rowOf("WalletPayeeByNumber", torn...), look},
	} {
		out := textLog(t)
		if err := walletRun(t, []sqlStep{c.step}, nil, c.call); err != walletauth.ErrUnavailable || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "6789") {
			t.Error(want, err, out)
		}
	}
}

func TestWalletPayeeDelete(t *testing.T) {
	drop := func(s *WalletAuth) error { return s.DeletePayee(t.Context(), walletWho, payeeOwner, "B1") }
	live := userRow("ACTIVE", 3, 1, true)
	walletPath(t, "delete", []sqlStep{live, countOf("DeleteWalletPayee", 1), countOf("AddWalletEvent", 1)}, nil, drop)
	walletPath(t, "again", []sqlStep{live, countOf("DeleteWalletPayee", 0), rowOf("WalletPayeeDeleted", true)}, nil, drop)
	walletPath(t, "nothing there", []sqlStep{live, countOf("DeleteWalletPayee", 0), rowOf("WalletPayeeDeleted", false)}, walletauth.ErrMissing, drop)
	walletPath(t, "disabled", []sqlStep{userRow("DISABLED", 3, 1, true)}, walletauth.ErrUnauthenticated, drop)
	walletPath(t, "another identity", []sqlStep{userRow("ACTIVE", 4, 1, true)}, walletauth.ErrUnauthenticated, drop)
}

// Every digest is good for one purpose of one customer under one key.
func TestWalletPayeeDigests(t *testing.T) {
	key, seen := []byte("a key"), map[string]bool{}
	other := payeeContent
	other.Full, other.Place = payeeContent.Place, payeeContent.Full
	labelled := payeeContent
	labelled.Label = "another"
	for _, d := range []string{
		string(payeeIntent(key, "issuer", "W1", payeeContent)), string(payeeIntent(key, "issuer", "W1", labelled)), string(payeeIntent(key, "issuer", "W2", payeeContent)), string(payeeIntent(key, "other", "W1", payeeContent)),
		string(payeeIntent([]byte("another"), "issuer", "W1", payeeContent)), string(payeeWhere(key, "issuer", payeeContent)), string(payeeWhere(key, "other", payeeContent)), string(payeeWhere([]byte("another"), "issuer", payeeContent)), string(payeeWhere(key, "issuer", other)),
		payeeLink(key, "issuer", "W1", payeeContent), payeeLink(key, "issuer", "W2", payeeContent), payeeLink(key, "issuer", "W1", other),
	} {
		if seen[d] {
			t.Error("two meanings of one digest")
		}
		seen[d] = true
	}
	renamed := payeeContent // The same place under another name.
	renamed.Full = ports.NewSecret("another name")
	if !slices.Equal(payeeWhere(key, "issuer", renamed), payeeWhere(key, "issuer", payeeContent)) {
		t.Error("the name is a part of the place")
	}
	if payeeLink(key, "issuer", "W1", labelled) != payeeLink(key, "issuer", "W1", payeeContent) || !slices.Equal(payeeWhere(key, "issuer", labelled), payeeWhere(key, "issuer", payeeContent)) {
		t.Error("the label is a part of the target")
	}
}

// Whatever does not open, or not to what its digests say, stays as it is.
func TestWalletRekeyPayees(t *testing.T) {
	old, next := newKeyFor(t, New(nil), "issuer", 1), newKeyFor(t, New(nil), "issuer", 2, 1)
	sealed := old.vault.seal(payeePlace("issuer", "W1", "B1", "USD_ABA", "****6789"), payeeContent.Bytes())
	key := old.vault.keys[1].digest
	intent, place := payeeIntent(key, "issuer", "W1", payeeContent), payeeWhere(key, "issuer", payeeContent)
	run := func(intent []byte, held int32, sealed, place []byte, version int32, steps ...sqlStep) ([]int64, []any) {
		t.Helper()
		all := append([]sqlStep{rowOf("NextWalletPayeeKey", "B1", "W1", "USD_ABA", "****6789", intent, held, sealed, int32(1), place, version)}, steps...)
		tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: slices.Clone(all), heard: map[string][]any{}}
		for _, k := range all {
			tx.steps = append(tx.steps, k.step)
		}
		s := newKeyFor(t, New(tx), "issuer", 2, 1)
		var moved []int64
		if err := s.store.WithinFacts(t.Context(), func(f *Facts) error {
			at, n, err := s.rekeyPayee(t.Context(), f, "")
			if moved = n; at != "B1" {
				t.Error("goes on from", at)
			}
			return err
		}); err != nil || len(tx.script) != 0 {
			t.Fatal(err, len(tx.script))
		}
		return moved, tx.heard["RekeyWalletPayee"]
	}
	moves := countOf("RekeyWalletPayee", 1)
	fresh := next.vault.keys[2].digest
	moved, sent := run(intent, 1, sealed, place, 1, moves)
	if !slices.Equal(moved, []int64{1}) || !slices.Equal(sent[2].([]byte), payeeWhere(fresh, "issuer", payeeContent)) || !slices.Equal(sent[3].([]byte), payeeIntent(fresh, "issuer", "W1", payeeContent)) {
		t.Error("moved to something else", moved)
	}
	if text, err := next.vault.unseal(2, payeePlace("issuer", "W1", "B1", "USD_ABA", "****6789"), sent[0].([]byte)); err != nil || string(text) != string(payeeContent.Bytes()) {
		t.Error("does not open under the next key", err)
	}
	// One that a withdrawal has written has no intent, and gets none.
	if moved, sent = run(nil, 0, sealed, place, 1, moves); !slices.Equal(moved, []int64{1}) || sent[3].([]byte) != nil {
		t.Error("made an intent up", moved)
	}
	for name, stay := range map[string]func() []int64{
		"text":              func() []int64 { n, _ := run(intent, 1, make([]byte, 40), place, 1); return n },
		"place":             func() []int64 { n, _ := run(intent, 1, sealed, intent, 1); return n },
		"key of the place":  func() []int64 { n, _ := run(intent, 1, sealed, place, 9); return n },
		"intent":            func() []int64 { n, _ := run(place, 1, sealed, place, 1); return n },
		"key of the intent": func() []int64 { n, _ := run(intent, 9, sealed, place, 1); return n },
		"no content": func() []int64 {
			n, _ := run(intent, 1, old.vault.seal(payeePlace("issuer", "W1", "B1", "USD_ABA", "****6789"), []byte("x")), place, 1)
			return n
		},
	} {
		if stay() != nil {
			t.Error("moved with a wrong", name)
		}
	}
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: []sqlStep{sqlError("NextWalletPayeeKey", io.EOF)}}
	tx.steps = append(tx.steps, tx.script[0].step)
	s := newKeyFor(t, New(tx), "issuer", 2, 1)
	if err := s.store.WithinFacts(t.Context(), func(f *Facts) error { _, _, err := s.rekeyPayee(t.Context(), f, ""); return err }); !errors.Is(err, io.EOF) {
		t.Error("no row", err)
	}
}
