package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// inboxRuns scripts several transactions, each with its own commit result.
type inboxRun struct {
	steps  []sqlStep
	commit error
}
type inboxRuns struct {
	t    *testing.T
	runs []inboxRun
	txs  []*inboxRunTx
	args map[string][]any
}
type inboxRunTx struct {
	*scriptTx
	all *inboxRuns
}

func (s *inboxRuns) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	s.t.Helper()
	if len(s.runs) == 0 {
		s.t.Fatal("one transaction too many")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	run := s.runs[0]
	s.runs = s.runs[1:]
	tx := &inboxRunTx{&scriptTx{fakeTx: &fakeTx{t: s.t, commitErr: run.commit}, script: run.steps}, s}
	for _, k := range run.steps {
		tx.steps = append(tx.steps, k.step)
	}
	s.txs = append(s.txs, tx)
	_, err := tx.BeginTx(ctx, opts)
	return tx, err
}
func (tx *inboxRunTx) seen(args []any) {
	if len(tx.steps) > 0 {
		tx.all.args[tx.steps[0].name] = args
	}
}
func (tx *inboxRunTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.seen(args)
	return tx.scriptTx.QueryRow(ctx, sql, args...)
}
func (tx *inboxRunTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.seen(args)
	return tx.scriptTx.Exec(ctx, sql, args...)
}
func (tx *inboxRunTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.seen(args)
	k := tx.next(sql, args)
	rows := &riskRows{}
	for _, v := range k.values {
		rows.data = append(rows.data, v.([]any))
	}
	return rows, k.err
}

// done checks that everything scripted has happened, and how it ended.
func (s *inboxRuns) done(commits ...bool) {
	s.t.Helper()
	var got []bool
	for _, tx := range s.txs {
		got = append(got, tx.commit == 1)
		if len(tx.script) != 0 {
			s.t.Error("statements left", tx.steps)
		}
	}
	if len(s.runs) != 0 || !slices.Equal(got, commits) {
		s.t.Error("transactions left", len(s.runs), "committed", got)
	}
}

func run(steps ...sqlStep) inboxRun { return inboxRun{steps: steps} }

var (
	inboxRetry = inbox.Retry{Limit: 3, First: time.Second, Max: 10 * time.Second, Lease: time.Minute}
	inboxKey   = inbox.Key{Provider: "sim", EventID: "e1"}
	inboxPlace = place{eventsTable, "issuer", inboxKey, "PAYOUT", "payout:sim:P1"}
	deadlock   = &pgconn.PgError{Code: "40P01"}
	raceLost   = &pgconn.PgError{Code: "40001"}
)

func vaultKey1(t *testing.T, version int32) VaultKey {
	t.Helper()
	sum := sha256.Sum256(fmt.Append(nil, t.Name(), version))
	return VaultKey{Version: version, Secret: ports.NewSecret(string(sum[:]))}
}

func scriptInbox(t *testing.T, runs ...inboxRun) (*Inbox, *inboxRuns) {
	t.Helper()
	vault, err := NewVault(vaultKey1(t, 2), vaultKey1(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	source := &inboxRuns{t: t, runs: runs, args: map[string][]any{}}
	s, err := NewInbox(New(source), "issuer", vault, inboxRetry)
	if err != nil {
		t.Fatal(err)
	}
	return s, source
}

func inboxEvent(t *testing.T) inbox.Event {
	raw := []byte("{\"holder\":\"Ada Example\"}")
	at := time.Date(2026, 12, 24, 1, 2, 3, 4000, time.UTC)
	return inbox.Event{Key: inboxKey, Digest: sha256.Sum256(raw), Raw: raw, Kind: ports.EventPayout, OccurredAt: at, Evidence: inbox.Evidence{
		Detail: map[string]string{"note": "a\x00b"}, Counterparty: ports.NewSecret("Ada Example"), Content: map[string]ports.Secret{"target": ports.NewSecret("0001")},
		Fact: inbox.Fact{Subject: "payout:sim:P1", Stage: inbox.Open, Outcome: "PARTIAL", Progress: decimalValue(t, "600"), Registered: true, Unverified: true, At: at,
			Cost: ports.Money{Asset: "TRX", Value: decimalValue(t, "1.5")}}}}
}

// stored is the row that Receive has written, in the state given by change.
func stored(t *testing.T, change func(row []any)) sqlStep {
	t.Helper()
	s, _ := scriptInbox(t)
	p, err := s.sealed(inboxEvent(t))
	if err != nil {
		t.Fatal(err)
	}
	row := []any{p.Kind, p.Subject, p.ContentHmac, p.KeyVersion, p.RawCipher, p.KeyVersion, p.EvidenceCipher, p.KeyVersion, p.CounterpartyCipher, p.CounterpartyKeyVersion.Int32,
		p.OccurredAt, "RECEIVED", int32(0), int32(0), false, "", "", false, ""}
	if change != nil {
		change(row)
	}
	return rowOf("LockChannelEvent", row...)
}

const (
	atSum, atSumVersion, atRaw, atRawVersion, atSeen, atName, atState, atAttempts = 2, 3, 4, 5, 6, 8, 11, 12
	atSeenVersion                                                                 = 7
	atFailures, atBusy, atDisposition, atReference, atUnverified, atConflict      = 13, 14, 15, 16, 17, 18
)

func processed(row []any) {
	row[atState], row[atAttempts], row[atDisposition], row[atReference], row[atUnverified], row[atConflict] = "PROCESSED", int32(1), "TRIGGERED", "J1", true, "c1"
}
func suspended(row []any) { row[atState], row[atAttempts] = "SUSPENDED", int32(1) }

func TestVaultKeys(t *testing.T) {
	good := vaultKey1(t, 1)
	for name, keys := range map[string][]VaultKey{
		"missing": {{Version: 1}}, "short": {{Version: 1, Secret: ports.NewSecret(strings.Repeat("k", 31))}}, "zero": {{Version: 1, Secret: ports.NewSecret(strings.Repeat("\x00", 32))}},
		"unnumbered": {{Secret: good.Secret}}, "twice": {good, good}, "short older": {good, {Version: 2, Secret: ports.NewSecret("short")}},
	} {
		if v, err := NewVault(keys[0], keys[1:]...); v != nil || !errors.Is(err, ErrVaultKeys) {
			t.Error(name, err)
		}
	}
	v, err := NewVault(good)
	if err != nil {
		t.Fatal(err)
	}
	closed := v.close(inboxPlace, "raw", []byte("text"))
	if open, err := v.open(inboxPlace, "raw", 1, closed); err != nil || string(open) != "text" {
		t.Fatal(string(open), err)
	}
	refuse := func(name string, at place, column string, text []byte) {
		t.Helper()
		if open, err := v.open(at, column, 1, text); open != nil || !errors.Is(err, errTampered) {
			t.Error(name, err)
		}
	}
	for name, move := range map[string]func(*place){
		"another event": func(p *place) { p.key.EventID = "e2" }, "another provider": func(p *place) { p.key.Provider = "bank" },
		"another table": func(p *place) { p.table = conflictsTable }, "another entity": func(p *place) { p.entity = "other" },
		"another kind": func(p *place) { p.kind = "TRANSFER" }, "another subject": func(p *place) { p.subject = "payout:sim:P2" },
	} {
		at := inboxPlace
		move(&at)
		refuse(name, at, "raw", closed)
	}
	refuse("another column", inboxPlace, "evidence", closed)
	refuse("cut", inboxPlace, "raw", closed[:5])
	for i := range closed {
		altered := slices.Clone(closed)
		altered[i] ^= 1
		refuse("altered", inboxPlace, "raw", altered)
	}
	a, _ := v.sum(inboxKey, 1, ports.Digest{1})
	b, _ := v.sum(inbox.Key{Provider: "sim", EventID: "e2"}, 1, ports.Digest{1})
	if slices.Equal(a, b) || slices.Equal(v.close(inboxPlace, "raw", []byte("text")), closed) {
		t.Error("equal texts can be recognised")
	}
	if text := fmt.Sprintf("%v %+v %#v %#v", v, v, v, good); strings.Contains(text, good.Secret.Reveal()) {
		t.Error("the key was printed")
	}
	store := New(&fakeTx{t: t})
	for name, build := range map[string]func() (*Inbox, error){
		"no vault":  func() (*Inbox, error) { return NewInbox(store, "issuer", nil, inboxRetry) },
		"no key":    func() (*Inbox, error) { return NewInbox(store, "issuer", &Vault{}, inboxRetry) },
		"no store":  func() (*Inbox, error) { return NewInbox(nil, "issuer", v, inboxRetry) },
		"no entity": func() (*Inbox, error) { return NewInbox(store, "", v, inboxRetry) },
		"no policy": func() (*Inbox, error) { return NewInbox(store, "issuer", v, inbox.Retry{}) },
	} {
		want := inbox.ErrUnconfigured
		if name == "no vault" || name == "no key" {
			want = ErrVaultKeys
		}
		if s, err := build(); s != nil || !errors.Is(err, want) {
			t.Error(name, err)
		}
	}
}

func TestInboxReceive(t *testing.T) {
	e := inboxEvent(t)
	old := func(row []any) {
		s, _ := scriptInbox(t)
		sum, err := s.vault.sum(e.Key, 1, e.Digest)
		if err != nil {
			t.Fatal(err)
		}
		row[atSum], row[atSumVersion] = sum, int32(1)
	}
	other := func(row []any) { row[atSum] = make([]byte, 32) }
	for name, tc := range map[string]struct {
		runs    []inboxRun
		want    error
		state   inbox.State
		commits []bool
	}{
		"new":              {[]inboxRun{run(countOf("StoreChannelEvent", 1))}, nil, inbox.Received, []bool{true}},
		"repeated":         {[]inboxRun{run(countOf("StoreChannelEvent", 0), stored(t, processed))}, nil, inbox.Processed, []bool{true}},
		"under an old key": {[]inboxRun{run(countOf("StoreChannelEvent", 0), stored(t, old))}, nil, inbox.Received, []bool{true}},
		"other content":    {[]inboxRun{run(countOf("StoreChannelEvent", 0), stored(t, other), countOf("StoreChannelConflict", 1))}, inbox.ErrConflict, "", []bool{true}},
		"conflict unsaved": {[]inboxRun{run(countOf("StoreChannelEvent", 0), stored(t, other), sqlError("StoreChannelConflict", io.EOF))}, io.EOF, "", []bool{false}},
		"another entity":   {[]inboxRun{run(countOf("StoreChannelEvent", 0), sqlError("LockChannelEvent", pgx.ErrNoRows))}, inbox.ErrConflict, "", []bool{true}},
		"lookup failed":    {[]inboxRun{run(countOf("StoreChannelEvent", 0), sqlError("LockChannelEvent", io.EOF))}, io.EOF, "", []bool{false}},
		"key gone":         {[]inboxRun{run(countOf("StoreChannelEvent", 0), stored(t, func(row []any) { row[atSumVersion] = int32(7) }))}, inbox.ErrIncomparable, "", []bool{false}},
		"refused":          {[]inboxRun{run(sqlError("StoreChannelEvent", &pgconn.PgError{Code: "23514"}))}, inbox.ErrInvalid, "", []bool{false}},
		"commit unknown":   {[]inboxRun{{[]sqlStep{countOf("StoreChannelEvent", 1)}, io.EOF}, run(countOf("StoreChannelEvent", 0), stored(t, nil))}, nil, inbox.Received, []bool{true, true}},
		"deadlock": {[]inboxRun{run(sqlError("StoreChannelEvent", deadlock)), run(sqlError("StoreChannelEvent", raceLost)), run(countOf("StoreChannelEvent", 1))}, nil, inbox.Received,
			[]bool{false, false, true}},
		"receiver changed": {[]inboxRun{run(sqlError("StoreChannelEvent", &pgconn.PgError{Code: "LP014", ConstraintName: "wallet_deposit_receiver"})), run(countOf("StoreChannelEvent", 1))}, nil, inbox.Received,
			[]bool{false, true}},
		"three deadlocks": {[]inboxRun{run(sqlError("StoreChannelEvent", deadlock)), run(sqlError("StoreChannelEvent", deadlock)), run(sqlError("StoreChannelEvent", deadlock))}, deadlock, "",
			[]bool{false, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			// The keys follow from the name of the test that made the row.
			s, source := scriptInbox(t, tc.runs...)
			s.vault = parentVault(t)
			r, err := s.Receive(t.Context(), e)
			if !errors.Is(err, tc.want) || r.State != tc.state || (err == nil) != (string(r.Event.Raw) == string(e.Raw)) {
				t.Fatal(r.State, err)
			}
			source.done(tc.commits...)
			var missing *inbox.Incomparable
			if errors.As(err, &missing) && (missing.Subject != "payout:sim:P1" || !slices.Equal(missing.Missing, []int32{7})) {
				t.Error(missing)
			}
			if name == "repeated" && r.Result != (inbox.Result{Disposition: inbox.Triggered, Reference: "J1", Unverified: true, CostConflict: "c1"}) {
				t.Error(r.Result)
			}
			for _, args := range source.args {
				if text := fmt.Sprintf("%s", args); strings.Contains(text, "Ada Example") || strings.Contains(text, "u0000") {
					t.Error("stored in the clear", len(text)) // It is binary.
				}
			}
		})
	}
	s, source := scriptInbox(t)
	e.OccurredAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.Receive(t.Context(), e); !errors.Is(err, inbox.ErrInvalid) {
		t.Error(err)
	}
	source.done()
}

// The same number with other content is filed beside the event. Neither text opens
// in the place of the other, and a row that was relabelled does not open at all.
func TestInboxPlaces(t *testing.T) {
	later := inboxEvent(t)
	later.Raw = []byte("{\"holder\":\"Someone Else\"}")
	later.Digest, later.Fact.Subject, later.Kind = sha256.Sum256(later.Raw), "transfer:sim:T1", ports.EventTransfer
	s, source := scriptInbox(t, run(countOf("StoreChannelEvent", 0), stored(t, nil), countOf("StoreChannelConflict", 1)))
	if _, err := s.Receive(t.Context(), later); !errors.Is(err, inbox.ErrConflict) {
		t.Fatal(err)
	}
	source.done(true)
	filed := source.args["StoreChannelConflict"][4].([]byte)
	beside := inboxPlace
	beside.table = conflictsTable
	if raw, err := s.vault.open(beside, "raw", 2, filed); err != nil || string(raw) != string(later.Raw) {
		t.Fatal("the conflict cannot be read", err)
	}
	first, err := s.sealed(inboxEvent(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.vault.open(beside, "raw", 2, first.RawCipher); !errors.Is(err, errTampered) {
		t.Error("the event was read as a conflict", err)
	}
	row := db.LockChannelEventRow{Kind: first.Kind, Subject: first.Subject, RawCipher: first.RawCipher, RawKeyVersion: 2, EvidenceCipher: first.EvidenceCipher, EvidenceKeyVersion: 2,
		CounterpartyCipher: first.CounterpartyCipher, CounterpartyKeyVersion: 2}
	if e, err := s.open(inboxKey, row); err != nil || string(e.Raw) != string(inboxEvent(t).Raw) {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*db.LockChannelEventRow){
		"conflict as the event": func(r *db.LockChannelEventRow) { r.RawCipher = filed }, "relabelled": func(r *db.LockChannelEventRow) { r.Kind = "TRANSFER" },
		"about another payout": func(r *db.LockChannelEventRow) { r.Subject = "payout:sim:P2" }, "columns exchanged": func(r *db.LockChannelEventRow) { r.RawCipher, r.CounterpartyCipher = r.CounterpartyCipher, r.RawCipher },
	} {
		altered := row
		change(&altered)
		if e, err := s.open(inboxKey, altered); e.Raw != nil || !errors.Is(err, errTampered) {
			t.Error(name, err)
		}
	}
	s.entity = "other"
	if _, err := s.open(inboxKey, row); !errors.Is(err, errTampered) {
		t.Error("another entity read it", err)
	}
}

// parentVault holds the keys of the outer test.
func parentVault(t *testing.T) *Vault {
	t.Helper()
	parent, _, _ := strings.Cut(t.Name(), "/")
	key := func(version int32) VaultKey {
		sum := sha256.Sum256(fmt.Append(nil, parent, version))
		return VaultKey{Version: version, Secret: ports.NewSecret(string(sum[:]))}
	}
	v, err := NewVault(key(2), key(1))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestInboxConsume(t *testing.T) {
	broken := errors.New("handler")
	missing := &inbox.Incomparable{Subject: "payout:sim:P1", Missing: []int32{1}}
	begin := func() inboxRun { return run(stored(t, nil), countOf("BeginChannelAttempt", 1)) }
	failed := func(state string) inboxRun { return run(rowOf("FailChannelAttempt", state)) }
	busy := func(row []any) { row[atBusy], row[atAttempts], row[atFailures] = true, int32(1), int32(1) }
	column := func(at int, v any) inboxRun {
		return run(stored(t, func(row []any) { row[at] = v }), countOf("BeginChannelAttempt", 1))
	}
	seen := func(text string) inboxRun {
		return column(atSeen, parentVault(t).close(inboxPlace, "evidence", []byte(text)))
	}
	const received, suspend, finished = inbox.Received, inbox.Suspended, inbox.Processed
	for name, tc := range map[string]struct {
		runs     []inboxRun
		apply    error
		want     error
		state    inbox.State
		attempts int
		replay   bool
		commits  []bool
		code     string // With the refund, if an attempt was written as failed.
	}{
		"processed":         {[]inboxRun{begin(), run(stored(t, busy), countOf("FinishChannelEvent", 1))}, nil, nil, finished, 1, false, []bool{true, true}, ""},
		"unknown":           {[]inboxRun{run(sqlError("LockChannelEvent", pgx.ErrNoRows))}, nil, inbox.ErrMissing, "", 0, false, []bool{false}, ""},
		"no connection":     {[]inboxRun{run(sqlError("LockChannelEvent", io.EOF))}, nil, io.EOF, "", 0, false, []bool{false}, ""},
		"not counted":       {[]inboxRun{run(stored(t, nil), sqlError("BeginChannelAttempt", io.EOF))}, nil, io.EOF, received, 1, false, []bool{false}, ""},
		"count unknown":     {[]inboxRun{{[]sqlStep{stored(t, nil), countOf("BeginChannelAttempt", 1)}, io.EOF}}, nil, ErrCommitUnknown, received, 1, false, []bool{true}, ""},
		"replay":            {[]inboxRun{run(stored(t, processed))}, nil, nil, finished, 1, true, []bool{true}, ""},
		"replay sealed":     {[]inboxRun{run(stored(t, func(row []any) { processed(row); row[atRawVersion] = int32(7) }))}, nil, inbox.ErrIncomparable, finished, 1, true, []bool{true}, ""},
		"already suspended": {[]inboxRun{run(stored(t, suspended))}, nil, inbox.ErrSuspended, suspend, 1, false, []bool{true}, ""},
		"never came back": {[]inboxRun{run(stored(t, func(row []any) { row[atFailures], row[atAttempts] = int32(3), int32(3) }), countOf("SuspendChannelEvent", 1))}, nil,
			inbox.ErrSuspended, suspend, 3, false, []bool{true}, ""},
		"not suspended":       {[]inboxRun{run(stored(t, func(row []any) { row[atFailures] = int32(3) }), sqlError("SuspendChannelEvent", io.EOF))}, nil, io.EOF, received, 0, false, []bool{false}, ""},
		"busy, then done":     {[]inboxRun{run(stored(t, busy)), run(stored(t, processed))}, nil, nil, finished, 1, true, []bool{true, true}, ""},
		"busy, then failed":   {[]inboxRun{run(stored(t, busy)), run(stored(t, suspended))}, nil, inbox.ErrSuspended, suspend, 1, false, []bool{true, true}, ""},
		"busy, without a key": {[]inboxRun{run(stored(t, busy)), run(stored(t, busy))}, missing, inbox.ErrIncomparable, received, 1, false, []bool{true, false}, ""},
		"without a key":       {[]inboxRun{begin(), run(stored(t, busy)), failed("RECEIVED")}, missing, inbox.ErrIncomparable, received, 1, false, []bool{true, false, true}, "KEY_MISSING 1"},
		"handler failed":      {[]inboxRun{begin(), run(stored(t, busy)), failed("RECEIVED")}, broken, broken, received, 1, false, []bool{true, false, true}, "HANDLER_FAILED 0"},
		"handler gave up":     {[]inboxRun{begin(), run(stored(t, busy)), failed("SUSPENDED")}, broken, broken, suspend, 1, false, []bool{true, false, true}, "HANDLER_FAILED 0"},
		"finished meanwhile":  {[]inboxRun{begin(), run(stored(t, busy)), run(sqlError("FailChannelAttempt", pgx.ErrNoRows), stored(t, processed))}, broken, broken, received, 1, false, []bool{true, false, true}, "HANDLER_FAILED 0"},
		"erased meanwhile":    {[]inboxRun{begin(), run(stored(t, busy)), run(sqlError("FailChannelAttempt", pgx.ErrNoRows), sqlError("LockChannelEvent", pgx.ErrNoRows))}, broken, inbox.ErrMissing, received, 1, false, []bool{true, false, false}, "HANDLER_FAILED 0"},
		"report had worked": {[]inboxRun{begin(), run(stored(t, busy)), {[]sqlStep{rowOf("FailChannelAttempt", "SUSPENDED")}, io.EOF}, run(sqlError("FailChannelAttempt", pgx.ErrNoRows), stored(t, suspended))}, broken, broken, suspend, 1, false,
			[]bool{true, false, true, true}, "HANDLER_FAILED 0"},
		"not postponed":  {[]inboxRun{begin(), run(stored(t, busy)), run(sqlError("FailChannelAttempt", io.EOF))}, broken, io.EOF, received, 1, false, []bool{true, false, false}, "HANDLER_FAILED 0"},
		"result refused": {[]inboxRun{begin(), run(stored(t, busy), sqlError("FinishChannelEvent", io.EOF)), failed("RECEIVED")}, nil, io.EOF, received, 1, false, []bool{true, false, true}, "HANDLER_FAILED 0"},
		"lock lost":      {[]inboxRun{begin(), run(sqlError("LockChannelEvent", io.EOF)), failed("RECEIVED")}, nil, io.EOF, received, 1, false, []bool{true, false, true}, "HANDLER_FAILED 0"},
		"commit had worked": {[]inboxRun{begin(), {[]sqlStep{stored(t, busy), countOf("FinishChannelEvent", 1)}, io.EOF}, run(stored(t, processed))}, nil, nil, finished, 1, true,
			[]bool{true, true, true}, ""},
		"commit had failed": {[]inboxRun{begin(), {[]sqlStep{stored(t, busy), countOf("FinishChannelEvent", 1)}, io.EOF}, run(stored(t, busy), countOf("FinishChannelEvent", 1))}, nil, nil, finished, 1, false,
			[]bool{true, true, true}, ""},
		"raw replaced":      {[]inboxRun{column(atRaw, []byte("other")), failed("RECEIVED")}, nil, errTampered, received, 1, false, []bool{true, true}, "HANDLER_FAILED 0"},
		"evidence replaced": {[]inboxRun{column(atSeen, []byte("other")), failed("RECEIVED")}, nil, errTampered, received, 1, false, []bool{true, true}, "HANDLER_FAILED 0"},
		"name replaced":     {[]inboxRun{column(atName, []byte("other")), failed("RECEIVED")}, nil, errTampered, received, 1, false, []bool{true, true}, "HANDLER_FAILED 0"},
		"event sealed":      {[]inboxRun{run(stored(t, func(row []any) { row[atRawVersion], row[atSeenVersion], row[atName+1] = int32(8), int32(7), int32(8) }), countOf("BeginChannelAttempt", 1)), failed("RECEIVED")}, nil, inbox.ErrIncomparable, received, 1, false, []bool{true, true}, "KEY_MISSING 1"},
		"evidence garbled":  {[]inboxRun{seen("{"), failed("RECEIVED")}, nil, errTampered, received, 1, false, []bool{true, true}, "HANDLER_FAILED 0"},
		"evidence empty":    {[]inboxRun{seen("{}"), failed("RECEIVED")}, nil, errTampered, received, 1, false, []bool{true, true}, "HANDLER_FAILED 0"},
	} {
		t.Run(name, func(t *testing.T) {
			s, source := scriptInbox(t, tc.runs...)
			s.vault = parentVault(t)
			result := inbox.Result{Disposition: inbox.Triggered, Reference: "J2"}
			r, err := s.Consume(t.Context(), inboxKey, func(_ context.Context, _ *InboxTx, e inbox.Event) (inbox.Result, error) {
				want := inboxEvent(t)
				if e.Key != want.Key || e.Digest != want.Digest || e.Kind != want.Kind || !e.OccurredAt.Equal(want.OccurredAt) || e.Counterparty != want.Counterparty ||
					e.Content["target"] != want.Content["target"] || e.Detail["note"] != "a\x00b" || !sameFact(e.Fact, want.Fact) {
					t.Errorf("%+v", e)
				}
				return result, tc.apply
			})
			if !errors.Is(err, tc.want) || r.State != tc.state && tc.state != "" || r.Attempts != tc.attempts || r.Replay != tc.replay {
				t.Fatal(r.State, r.Attempts, r.Replay, err)
			}
			source.done(tc.commits...)
			switch {
			case tc.replay:
				result = inbox.Result{Disposition: inbox.Triggered, Reference: "J1", Unverified: true, CostConflict: "c1"}
			case tc.state != finished:
				result = inbox.Result{}
			}
			if r.Result != result {
				t.Error(r.Result)
			}
			var gone *inbox.Incomparable
			if name == "event sealed" && (!errors.As(err, &gone) || gone.Subject != "payout:sim:P1" || !slices.Equal(gone.Missing, []int32{7, 8})) {
				t.Error("which keys", err)
			}
			code := ""
			if args := source.args["FailChannelAttempt"]; args != nil {
				code = fmt.Sprint(args[0], " ", args[1])
			}
			if code != tc.code {
				t.Error("recorded", code)
			}
		})
	}
	// The caller gives up while the handler runs. The delay is written all the same.
	s, source := scriptInbox(t, begin(), run(stored(t, busy)), failed("RECEIVED"))
	ctx, cancel := context.WithCancel(t.Context())
	r, err := s.Consume(ctx, inboxKey, func(ctx context.Context, _ *InboxTx, _ inbox.Event) (inbox.Result, error) {
		cancel()
		return inbox.Result{}, errors.Join(ctx.Err(), deadlock) // Not repeated either.
	})
	if args := source.args["FailChannelAttempt"]; !errors.Is(err, context.Canceled) || r.State != received || len(args) == 0 || args[0] != "INTERRUPTED" {
		t.Error(r.State, err, args)
	}
	source.done(true, false, true)
	if got := source.args["BeginChannelAttempt"]; got[0] != time.Minute.Microseconds() || got[1] != time.Second.Microseconds() {
		t.Error("lease and delay", got)
	}
}

func sameFact(a, b inbox.Fact) bool {
	return a.Subject == b.Subject && a.Stage == b.Stage && a.Outcome == b.Outcome && a.Progress == b.Progress && a.Registered == b.Registered && a.Unverified == b.Unverified &&
		a.At.Equal(b.At) && a.Cost == b.Cost && a.CostAt.Equal(b.CostAt) && a.CostStage == b.CostStage && a.CostProgress == b.CostProgress &&
		slices.Equal(a.CostConflicts, b.CostConflicts) && a.Source == b.Source
}

func TestInboxQueue(t *testing.T) {
	two := []any{[]any{"sim", "e1"}, []any{"sim", "e2"}}
	for _, name := range []string{"PendingChannelEvents", "ClaimChannelEvents"} {
		list := func(s *Inbox, limit int) ([]inbox.Key, error) {
			if name == "ClaimChannelEvents" {
				return s.Claim(t.Context(), limit)
			}
			return s.Pending(t.Context(), limit)
		}
		s, source := scriptInbox(t, run(sqlError(name, deadlock)), run(rowOf(name, two...)))
		if keys, err := list(s, 5000); err != nil || !slices.Equal(keys, []inbox.Key{inboxKey, {Provider: "sim", EventID: "e2"}}) || source.args[name][1] != int32(1000) {
			t.Error(name, keys, err, source.args[name])
		}
		source.done(false, true)
		s, source = scriptInbox(t, run(sqlError(name, io.EOF)))
		if keys, err := list(s, -1); !errors.Is(err, io.EOF) || keys != nil || source.args[name][1] != int32(0) {
			t.Error(name, keys, err)
		}
		source.done(false)
	}

	oldest := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	s, source := scriptInbox(t, run(rowOf("ChannelBacklog", int64(3), int64(2), int64(1), stamp(oldest))), run(rowOf("ChannelBacklog", int64(0), int64(0), int64(0), pgtype.Timestamptz{})),
		run(sqlError("ChannelBacklog", io.EOF)))
	for _, want := range []inbox.Backlog{{Waiting: 3, KeyMissing: 2, Suspended: 1, Oldest: oldest}, {}} {
		if b, err := s.Backlog(t.Context()); err != nil || b != want {
			t.Error(b, err)
		}
	}
	if b, err := s.Backlog(t.Context()); !errors.Is(err, io.EOF) || b != (inbox.Backlog{}) {
		t.Error(b, err)
	}
	source.done(true, true, false)

	for name, tc := range map[string]struct {
		steps []sqlStep
		want  error
	}{
		"released":  {[]sqlStep{stored(t, suspended), countOf("ReleaseChannelEvent", 1)}, nil},
		"processed": {[]sqlStep{stored(t, processed)}, inbox.ErrInvalid},
		"unknown":   {[]sqlStep{sqlError("LockChannelEvent", pgx.ErrNoRows)}, inbox.ErrMissing},
		"refused":   {[]sqlStep{stored(t, suspended), sqlError("ReleaseChannelEvent", io.EOF)}, io.EOF},
	} {
		s, source := scriptInbox(t, run(tc.steps...))
		if err := s.Release(t.Context(), inboxKey, "operator", "case-1"); !errors.Is(err, tc.want) {
			t.Error(name, err)
		}
		source.done(tc.want == nil)
	}
	s, source = scriptInbox(t)
	for _, who := range [][2]string{{"", "case-1"}, {"operator", ""}} {
		if err := s.Release(t.Context(), inboxKey, who[0], who[1]); !errors.Is(err, inbox.ErrInvalid) {
			t.Error(who, err)
		}
	}
	source.done()

	// Nothing shows how this commit ended, so the caller has to decide.
	s, source = scriptInbox(t, inboxRun{commit: io.EOF})
	if err := s.Within(t.Context(), func(context.Context, *InboxTx) error { return nil }); !errors.Is(err, ErrCommitUnknown) {
		t.Error(err)
	}
	source.done(true)
}

func TestInboxFact(t *testing.T) {
	at := time.Date(2026, 12, 24, 1, 2, 3, 4000, time.UTC)
	sum := strings.Repeat("ab", 32)
	row := []any{"FINAL", "SUCCEEDED", "1000", true, true, stamp(at), "TRX", "1.5", stamp(at.Add(time.Second)), "OPEN", "600", []string{"c1"}, "QUERY", "e1"}
	raw, err := hex.DecodeString(sum)
	if err != nil {
		t.Fatal(err)
	}
	fact := inbox.Fact{Subject: "payout:sim:P1", Stage: inbox.Final, Outcome: "SUCCEEDED", Progress: decimalValue(t, "1000"), Registered: true, Unverified: true, At: at,
		Content: map[string]inbox.Seal{"target": {Version: 2, Sum: ports.NewSecret(sum)}}, Cost: ports.Money{Asset: "TRX", Value: decimalValue(t, "1.5")}, CostAt: at.Add(time.Second),
		CostStage: inbox.Open, CostProgress: decimalValue(t, "600"), CostConflicts: []string{"c1"}, Source: inbox.Source{Channel: inbox.Query, Reference: "e1"}}
	steps := []sqlStep{countOf("OpenChannelFact", 1), rowOf("LockChannelFact", row...), rowOf("ChannelFactSeals", []any{"target", raw, int32(2)}),
		countOf("SaveChannelFact", 1), countOf("SaveChannelSeal", 1)}
	both := func(ctx context.Context, x *InboxTx) error {
		got, err := x.Fact(ctx, fact.Subject)
		if err != nil {
			return err
		}
		if !sameFact(got, fact) || got.Content["target"] != fact.Content["target"] {
			t.Errorf("%+v", got)
		}
		return x.SetFact(ctx, fact)
	}
	s, source := scriptInbox(t, run(steps...))
	if err := s.Within(t.Context(), both); err != nil {
		t.Error(err)
	}
	source.done(true)
	for i, k := range steps {
		s, source := scriptInbox(t, run(append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF))...))
		// A handler that ignores the failure still commits nothing.
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error { _ = both(ctx, x); return nil }); !errors.Is(err, io.EOF) {
			t.Error(k.name, err)
		}
		source.done(false)
	}
	unread, late, garbled := fact, fact, fact
	unread.Stage, late.CostStage = 4, 4
	garbled.Content = map[string]inbox.Seal{"target": {Version: 2, Sum: ports.NewSecret("no digest")}}
	for name, tc := range map[string]struct {
		fact  inbox.Fact
		steps []sqlStep
	}{"stage": {unread, nil}, "cost stage": {late, nil}, "seal": {garbled, []sqlStep{countOf("SaveChannelFact", 1)}}, "nothing locked": {fact, []sqlStep{countOf("SaveChannelFact", 0)}}} {
		s, source := scriptInbox(t, run(tc.steps...))
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error { return x.SetFact(ctx, tc.fact) }); !errors.Is(err, ErrInvalid) {
			t.Error(name, err)
		}
		source.done(false)
	}
	// Without a cost nothing is stored about one, and no list is not NULL.
	s, source = scriptInbox(t, run(countOf("SaveChannelFact", 1)))
	if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error {
		return x.SetFact(ctx, inbox.Fact{Subject: "payout:sim:P1", Stage: inbox.Open, Progress: amount.Decimal{}})
	}); err != nil {
		t.Error(err)
	}
	for _, v := range source.args["SaveChannelFact"] {
		if list, ok := v.([]string); ok && list == nil {
			t.Error("the list of contradictions is NULL")
		}
	}
	source.done(true)
}

// A message registers its question behind the guard. The answer to it is the last
// write, and whoever has lost the question loses the whole answer.
// A worker gets one question at a time, and its answer counts while nobody else has
// taken the question over.
func TestInboxNextQuestion(t *testing.T) {
	yes := true
	of := Wanted{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer, Recorded: &yes}
	until := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	claimed := rowOf("ClaimChannelLookup", int32(4), stamp(until), int32(3), []int64{9})
	id := ports.TransferID{Env: "sandbox", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: "abc", LineIndex: 2}
	want := inbox.Question{Lookup: inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer, Reference: "T1", Recorded: true, Transfer: id}, ID: 7, Owner: "w1", Attempt: 4, Misses: 3, Cases: []int64{9}, Until: until}
	s, source := scriptInbox(t, run(rowOf("NextChannelLookup", int64(7), "T1", true, "vault", "USDT", "TRC20", "abc", int32(2)), claimed))
	if got, found, err := s.Question(t.Context(), "w1", of, time.Minute); err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Error(got, found, err)
	}
	source.done(true)
	if got := source.args["NextChannelLookup"]; !slices.Equal(got, []any{"issuer", "sim", "sandbox", "TRANSFER", pgtype.Bool{Bool: true, Valid: true}}) {
		t.Error(got)
	}
	if got := source.args["ClaimChannelLookup"]; !slices.Equal(got, []any{"w1", time.Minute.Microseconds(), int64(7)}) {
		t.Error(got)
	}
	of.Kind, of.Recorded = ports.EventPayout, nil
	s, source = scriptInbox(t, run(rowOf("NextChannelLookup", int64(8), "P1", false, "", "", "", "", int32(0)), claimed))
	if got, found, err := s.Question(t.Context(), "w1", of, time.Minute); err != nil || !found || got.Transfer != (ports.TransferID{}) || got.Recorded || got.Reference != "P1" {
		t.Error(got, found, err)
	}
	source.done(true)
	if got := source.args["NextChannelLookup"][4]; got != (pgtype.Bool{}) {
		t.Error(got)
	}
	for name, c := range map[string]struct {
		steps  []sqlStep
		want   error
		commit bool
	}{
		"nothing is due": {[]sqlStep{sqlError("NextChannelLookup", pgx.ErrNoRows)}, nil, true},
		"no answer":      {[]sqlStep{sqlError("NextChannelLookup", io.EOF)}, io.EOF, false},
		"no claim":       {[]sqlStep{rowOf("NextChannelLookup", int64(8), "P1", false, "", "", "", "", int32(0)), sqlError("ClaimChannelLookup", io.EOF)}, io.EOF, false},
	} {
		s, source := scriptInbox(t, run(c.steps...))
		if got, found, err := s.Question(t.Context(), "w1", of, time.Minute); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || found || !reflect.DeepEqual(got, inbox.Question{}) {
			t.Error(name, got, found, err)
		}
		source.done(c.commit)
	}
	for _, bad := range []struct {
		worker string
		lease  time.Duration
	}{{"", time.Minute}, {"w1", 0}} {
		s, source := scriptInbox(t)
		if _, found, err := s.Question(t.Context(), bad.worker, of, bad.lease); found || !errors.Is(err, inbox.ErrInvalid) {
			t.Error(bad, err)
		}
		source.done()
	}
	for rows, want := range map[int64]error{1: nil, 0: inbox.ErrTaken} {
		s, source := scriptInbox(t, run(countOf("SettleChannelLookup", rows)))
		// Whoever ignores it still writes nothing.
		err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error {
			_ = x.Settle(ctx, inbox.Question{ID: 7, Owner: "w1", Attempt: 4}, deposits.End{Result: "FINAL", Wait: time.Minute, Missed: true, Returned: []int64{9}})
			return nil
		})
		if !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Error(rows, err)
		}
		source.done(rows == 1)
		if got := source.args["SettleChannelLookup"]; !reflect.DeepEqual(got, []any{true, []int64{9}, pgtype.Text{String: "FINAL", Valid: true}, time.Minute.Microseconds(), inbox.Gap.Microseconds(), int64(7), "w1", int32(4)}) {
			t.Error(got)
		}
	}
}

func TestInboxQuestions(t *testing.T) {
	id := ports.TransferID{Env: "sandbox", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: "ABC", LineIndex: 2}
	about := inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer, Reference: "T1", Recorded: true, Transfer: id}
	columns := []any{pgtype.Text{String: "vault", Valid: true}, pgtype.Text{String: "USDT", Valid: true}, pgtype.Text{String: "TRC20", Valid: true},
		pgtype.Text{String: "abc", Valid: true}, pgtype.Int4{Int32: 2, Valid: true}}
	for _, c := range []struct {
		rows int64
		want bool
	}{{1, true}, {0, false}} {
		s, source := scriptInbox(t, run(countOf("GuardChannel", 1), countOf("AskChannelLookup", c.rows)))
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error {
			if err := x.Guard(ctx, "deposit/T1"); err != nil {
				return err
			}
			noted, err := x.Trigger(ctx, about, 1<<40)
			if noted != c.want {
				t.Error(c.rows, noted)
			}
			return err
		}); err != nil {
			t.Error(err)
		}
		source.done(true)
		if got := source.args["GuardChannel"]; !slices.Equal(got, []any{"issuer", "deposit/T1"}) {
			t.Error(got)
		}
		if got := source.args["AskChannelLookup"]; !reflect.DeepEqual(got, slices.Concat([]any{"issuer", "sim", "sandbox", "TRANSFER", "T1", true, int32(1), []int64(nil), int64(0), inbox.Gap.Microseconds()}, columns, []any{int32(1 << 30)})) {
			t.Error(got)
		}
	}
	// A question of ours is no message, unless it is the decision of a case.
	for _, cases := range [][]int64{nil, {7}} {
		s, source := scriptInbox(t, run(countOf("AskChannelLookup", 1)))
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error {
			return x.Ask(ctx, inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventPayout, Reference: "P1"}, time.Minute, cases...)
		}); err != nil {
			t.Error(err)
		}
		source.done(true)
		if got := source.args["AskChannelLookup"]; !reflect.DeepEqual(got, []any{"issuer", "sim", "sandbox", "PAYOUT", "P1", false, int32(len(cases)), cases, time.Minute.Microseconds(), inbox.Gap.Microseconds(),
			pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, pgtype.Int4{}, int32(math.MaxInt32)}) {
			t.Error(got)
		}
	}
	for _, missed := range []bool{false, true} {
		s, source := scriptInbox(t, run(countOf("SettleChannelLookup", 1)))
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error {
			return x.Settle(ctx, inbox.Question{ID: 5, Owner: "w1", Attempt: 3}, deposits.End{Wait: time.Minute, Missed: missed, Returned: []int64{7}})
		}); err != nil {
			t.Error(err)
		}
		source.done(true)
		if got := source.args["SettleChannelLookup"]; !reflect.DeepEqual(got, []any{missed, []int64{7}, pgtype.Text{}, time.Minute.Microseconds(), inbox.Gap.Microseconds(), int64(5), "w1", int32(3)}) {
			t.Error(got)
		}
	}
	about.Transfer.LineIndex = 1 << 31
	s, source := scriptInbox(t, run())
	if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error { return x.Ask(ctx, about, 0) }); !errors.Is(err, ErrInvalid) {
		t.Error("another line would be asked for", err)
	}
	source.done(false)
	about.Transfer = id
	for name, do := range map[string]func(context.Context, *InboxTx) error{
		"GuardChannel":     func(ctx context.Context, x *InboxTx) error { return x.Guard(ctx, "deposit/T1") },
		"AskChannelLookup": func(ctx context.Context, x *InboxTx) error { _, err := x.Trigger(ctx, about, 1); return err },
		"SettleChannelLookup": func(ctx context.Context, x *InboxTx) error {
			return x.Settle(ctx, inbox.Question{}, deposits.End{Result: "FINAL"})
		},
	} {
		s, source := scriptInbox(t, run(sqlError(name, io.EOF)))
		// A listener that ignores the failure still commits nothing.
		if err := s.Within(t.Context(), func(ctx context.Context, x *InboxTx) error { _ = do(ctx, x); return nil }); !errors.Is(err, io.EOF) {
			t.Error(name, err)
		}
		source.done(false)
	}
}
