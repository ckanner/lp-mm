//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxtest"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type inboxTx = *postgres.InboxTx

// inboxKeys are made for one test and given to the processes it starts.
type inboxKeys struct{ Vault, Seal map[int32]string }

func newInboxKeys() inboxKeys {
	k := inboxKeys{map[int32]string{}, map[int32]string{}}
	for v := range int32(2) {
		k.Vault[v+1], k.Seal[v+1] = rand.Text()+rand.Text(), rand.Text()+rand.Text()
	}
	return k
}

func (k inboxKeys) vault(t *testing.T, current int32, older ...int32) *postgres.Vault {
	t.Helper()
	key := func(v int32) postgres.VaultKey {
		return postgres.VaultKey{Version: v, Secret: ports.NewSecret(k.Vault[v])}
	}
	var rest []postgres.VaultKey
	for _, v := range older {
		rest = append(rest, key(v))
	}
	out, err := postgres.NewVault(key(current), rest...)
	requireOK(t, err)
	return out
}

func (k inboxKeys) sealer(t *testing.T, current int32, older ...int32) *inbox.Sealer {
	t.Helper()
	key := func(v int32) inbox.SealKey { return inbox.SealKey{Version: v, Secret: ports.NewSecret(k.Seal[v])} }
	var rest []inbox.SealKey
	for _, v := range older {
		rest = append(rest, key(v))
	}
	out, err := inbox.NewSealer(key(current), rest...)
	requireOK(t, err)
	return out
}

// inboxCase is one schema with the wallet accounts that the handlers post to.
type inboxCase struct {
	*walletTables
	keys inboxKeys
}

func openInbox(t *testing.T) *inboxCase {
	t.Helper()
	c := &inboxCase{openTables(t, "00041_wallet_cashflows"), newInboxKeys()}
	// What follows from a message is a journal here, without a deposit that names it.
	c.run(t, unexplained)
	requireOK(t, c.ledger(t).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		for _, a := range []postgres.Account{{Key: "wallet:inbox-vault", Category: "CUSTODY", Owner: "vault", Subaccount: "main"},
			{Key: "wallet:inbox-client", Category: "CLIENT", Owner: "w1", Subaccount: "wallet_available"}} {
			a.Entity, a.Currency, a.Scope = "issuer", "USDT", postgres.ScopeWallet
			if _, err := f.OpenAccount(t.Context(), a); err != nil {
				return err
			}
		}
		return nil
	}))
	return c
}

// ledger opens a pool of its own, as another process would.
func (c *inboxCase) ledger(t *testing.T) *postgres.Store {
	t.Helper()
	return postgres.New(inboxPool(t, c.cfg.RuntimeParams["search_path"]))
}

func inboxPool(t *testing.T, schema string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	if _, err := isolatedConfig(t, os.Getenv("LPMM_TEST_DSN")); err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 6
	cfg.ConnConfig.RuntimeParams = map[string]string{"statement_timeout": "10000", "lock_timeout": "8000", "search_path": schema}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	requireOK(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func (c *inboxCase) inbox(t *testing.T, retry inbox.Retry, vault *postgres.Vault) *postgres.Inbox {
	t.Helper()
	out, err := postgres.NewInbox(c.ledger(t), "issuer", vault, retry)
	requireOK(t, err)
	return out
}

// book posts a journal in the transaction of the fact. Every call has a number of
// its own, so a second effect would show instead of being taken for a repeat.
func book(ctx context.Context, x inboxTx, effect, value string) error {
	_, err := x.Post(ctx, postgres.Journal{Entity: "issuer", Kind: "WALLET_DEPOSIT", Reference: effect + ":" + rand.Text(), Purpose: "inbox", Actor: "inbox",
		Lines: []postgres.Entry{{Account: "wallet:inbox-vault", Currency: "USDT", Side: "D", Amount: value}, {Account: "wallet:inbox-client", Currency: "USDT", Side: "C", Amount: value}}})
	return err
}

func (c *inboxCase) booked(ctx context.Context) (out []string, err error) {
	var text string
	err = c.b.QueryRow(ctx, "SELECT coalesce(jsonb_agg(regexp_replace(reference,':[^:]*$','') ORDER BY id),'[]') FROM journals").Scan(&text)
	return out, errors.Join(err, json.Unmarshal([]byte(text), &out))
}

func (c *inboxCase) register(t *testing.T, table, column string, version int) {
	t.Helper()
	c.run(t, fmt.Sprintf("INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('%s','%s',%d,'owner','case-1')", table, column, version))
}

// payment is a report about a payment of 1000, of which so much has been paid.
func payment(id, payout, paid string, stage inbox.Stage) inbox.Event {
	raw := []byte("{\"id\":\"" + id + "\",\"account\":\"000123456789\",\"holder\":\"Ada Example\"}")
	value, err := amount.Parse(paid, 6)
	if err != nil {
		panic(err)
	}
	outcome := map[inbox.Stage]string{inbox.Open: "PARTIAL", inbox.Final: "SUCCEEDED"}[stage]
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	return inbox.Event{Key: inbox.Key{Provider: "sim", EventID: id}, Digest: sha256.Sum256(raw), Raw: raw, Kind: ports.EventPayout, OccurredAt: at,
		Evidence: inbox.Evidence{Detail: map[string]string{"payout_id": payout}, Counterparty: ports.NewSecret("Ada Example"),
			Content: map[string]ports.Secret{"target": ports.NewSecret("000123456789"), "network": ports.NewSecret("USD_ABA")},
			Fact:    inbox.Fact{Subject: "payout:sim:" + payout, Stage: stage, Outcome: outcome, Progress: value, At: at}}}
}

// settle books what one report adds to the last one.
func settle(ctx context.Context, x inboxTx, change inbox.Change) (string, error) {
	rest, err := change.After.Progress.Sub(change.Before.Progress)
	if err == nil && rest.Sign() > 0 {
		err = book(ctx, x, change.After.Subject, rest.String())
	}
	return "J-" + change.Source.Reference, err
}

// listens knows everything that a message may name. It runs under the guard, and
// before the question is written.
func listens(knows func(context.Context, inboxTx, inbox.Event) error) inbox.Listener[inboxTx] {
	l := inbox.Listener[inboxTx]{Environment: "sandbox", Rules: map[ports.EventKind]inbox.Rule[inboxTx]{}}
	for _, kind := range []ports.EventKind{ports.EventDecision, ports.EventAccount, ports.EventPayout, ports.EventTransfer, ports.EventScreening} {
		l.Rules[kind] = inbox.Rule[inboxTx]{Lock: func(e inbox.Event) string { return e.Fact.Subject }, Knows: func(ctx context.Context, x inboxTx, e inbox.Event) (inbox.Standing, error) {
			return inbox.Recorded, knows(ctx, x, e)
		}}
	}
	return l
}

func familiar(context.Context, inboxTx, inbox.Event) error { return nil }

// asker is one process, and a provider that confirms whatever its messages say.
type asker struct {
	*inbox.Service[inboxTx]
	merger *inbox.Merger[inboxTx]
	store  *postgres.Inbox
}

func (c *inboxCase) service(t *testing.T, store *postgres.Inbox, sealer *inbox.Sealer, handle inbox.Handler[inboxTx], alarm inbox.Alarm) asker {
	t.Helper()
	merger, err := inbox.NewMerger(sealer, handle, alarm)
	requireOK(t, err)
	out, err := inbox.New(store, merger, listens(familiar))
	requireOK(t, err)
	return asker{out, merger, store}
}

// learn records the answer to a question that this message has caused.
func (a asker) learn(ctx context.Context, e inbox.Event) (out inbox.Result, err error) {
	err = a.store.Within(ctx, func(ctx context.Context, x inboxTx) (err error) {
		if err = x.Guard(ctx, e.Fact.Subject); err == nil {
			out, err = a.merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query, Reference: e.Key.EventID}, e.Evidence)
		}
		return err
	})
	return out, err
}

// tell delivers a message and asks the question that it causes.
func (a asker) tell(ctx context.Context, e inbox.Event) (inbox.Record, error) {
	r, err := a.Accept(ctx, e)
	if err == nil && !r.Replay && r.Result.Disposition == inbox.Triggered {
		r.Result, err = a.learn(ctx, e)
	}
	return r, err
}

// noted is what one more message leaves behind before anybody has asked.
const noted = "NOT EXISTS (SELECT FROM channel_facts) AND NOT EXISTS (SELECT FROM journals)"

// asked compares the questions as "reference:triggers", in the order of their
// bytes, whatever the collation of the database is. If they differ it tells the
// numbers and states of the events, and nothing that a message says.
func (c *inboxCase) asked(t *testing.T, want ...string) {
	t.Helper()
	list := func(sql string) []string {
		rows, err := c.b.Query(t.Context(), sql)
		requireOK(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		requireOK(t, err)
		slices.Sort(out)
		return out
	}
	if got := list("SELECT reference||':'||triggers FROM channel_lookups"); !slices.Equal(got, want) {
		t.Fatalf("questions %q, not %q; events %q", got, want, list(`SELECT format('%s state=%s attempts=%s failures=%s leased=%s error=%s result=%s',
 delivery_event_id,state,attempts,failures,lease_until IS NOT NULL,last_error,disposition) FROM channel_webhook_events`))
	}
}

func unheard(context.Context, inbox.Incident) {}

var quick = inbox.Retry{Limit: 3, First: time.Millisecond, Max: 5 * time.Millisecond, Lease: 400 * time.Millisecond}

func TestWalletInboxContract(t *testing.T) {
	c := openInbox(t)
	c.register(t, "channel_fact_seals", "seal_hmac_key_version", 2)
	retry := inbox.Retry{Limit: 4, First: time.Hour, Max: 3 * time.Hour, Lease: 5 * time.Hour}
	store := c.inbox(t, retry, c.keys.vault(t, 1))
	inboxtest.Store[inboxTx]{
		Store: store, Within: store.Within, Grace: 300 * time.Millisecond, Retry: retry,
		Post:    func(ctx context.Context, x inboxTx, effect string) error { return book(ctx, x, effect, "1") },
		Effects: c.booked,
		Conflicts: func(ctx context.Context, key inbox.Key) (n int, err error) {
			return n, c.b.QueryRow(ctx, "SELECT count(*) FROM channel_webhook_conflicts WHERE provider=$1 AND delivery_event_id=$2", key.Provider, key.EventID).Scan(&n)
		},
		Questions: func(ctx context.Context, q inbox.Lookup) (n int, err error) {
			return n, c.b.QueryRow(ctx, "SELECT coalesce(max(triggers),0) FROM channel_lookups WHERE ended_at IS NULL AND (provider,environment,kind,reference,recorded)=($1,$2,$3,$4,$5)",
				q.Provider, q.Environment, string(q.Kind), q.Reference, q.Recorded).Scan(&n)
		},
		Later: func(ctx context.Context, d time.Duration) error {
			_, err := c.a.Exec(ctx, "UPDATE channel_webhook_events SET due_at=due_at-$1::bigint*interval '1 microsecond',lease_until=lease_until-$1::bigint*interval '1 microsecond' WHERE state='RECEIVED'", d.Microseconds())
			return err
		},
	}.Run(t.Context(), t)
}

// Only so many questions about things without a record of ours are open at once, and
// each message still counts for the one it has caused.
func TestWalletInboxRoom(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	store := c.inbox(t, quick, c.keys.vault(t, 1))
	ask := func(q inbox.Lookup, want bool) {
		t.Helper()
		requireOK(t, store.Within(ctx, func(ctx context.Context, x inboxTx) error {
			noted, err := x.Trigger(ctx, q, 2)
			if noted != want {
				t.Fatal(q, noted)
			}
			return err
		}))
	}
	about := movement("T1")
	with := func(change func(*inbox.Lookup)) inbox.Lookup { q := about; change(&q); return q }
	second, third := with(func(q *inbox.Lookup) { q.Reference = "T2" }), with(func(q *inbox.Lookup) { q.Reference = "T3" })
	ask(about, true)
	ask(second, true)
	ask(third, false)
	ask(about, true) // It has its place already.
	for _, other := range []func(*inbox.Lookup){func(q *inbox.Lookup) { q.Kind, q.Transfer = ports.EventPayout, ports.TransferID{} }, func(q *inbox.Lookup) { q.Environment = "production" }, func(q *inbox.Lookup) { q.Provider = "other" }} {
		ask(with(other), true)
	}
	third.Recorded = true
	ask(third, true)
	// Now there is a record of the first one, so there is room again.
	about.Recorded = true
	ask(about, true)
	fourth := with(func(q *inbox.Lookup) { q.Reference, q.Recorded = "T4", false })
	ask(fourth, true)
	about.Recorded = false
	ask(about, true) // The record is not forgotten.
	expect(t, c.b, "(SELECT array_agg(reference||':'||triggers||':'||recorded ORDER BY reference)=ARRAY['T1:4:true','T2:1:false','T3:1:true','T4:1:false'] FROM channel_lookups WHERE (provider,environment,kind)=('sim','sandbox','TRANSFER'))")
	c.run(t, "UPDATE channel_lookups SET claimed_triggers=triggers,result='CLOSED',ended_at=now() WHERE reference='T2'")
	ask(with(func(q *inbox.Lookup) { q.Reference, q.Recorded = "T5", false }), true)
	ask(second, false)
}

// Forty reports about eight payments arrive in any order and are consumed by four
// workers at once. Each is processed by one of them and counts for its question.
// The forty answers are recorded just as wildly, and every payment is booked once
// in full.
func TestWalletInboxWorkers(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	retry := inbox.Retry{Limit: 50, First: time.Millisecond, Max: time.Millisecond, Lease: 30 * time.Second}
	receiver := c.inbox(t, retry, c.keys.vault(t, 1))
	reports := make(chan inbox.Event, 40)
	for i := range 40 {
		step := (i*7)%5 + 1 // Not in the order of the amounts.
		stage := inbox.Open
		if step == 5 {
			stage = inbox.Final
		}
		e := payment(fmt.Sprint("e", i), fmt.Sprint("P", i%8), fmt.Sprint(step*200), stage)
		_, err := receiver.Receive(ctx, e)
		requireOK(t, err)
		reports <- e
	}
	close(reports)
	var mu sync.Mutex
	handled := map[string]int{}
	count := func(id string) {
		mu.Lock()
		handled[id]++
		mu.Unlock()
	}
	var workers, answers sync.WaitGroup
	all := make([]asker, 4)
	for i := range all {
		s := c.service(t, c.inbox(t, retry, c.keys.vault(t, 1)), c.keys.sealer(t, 1), func(ctx context.Context, x inboxTx, change inbox.Change) (string, error) {
			count("answer " + change.Source.Reference)
			return settle(ctx, x, change)
		}, unheard)
		var err error
		s.Service, err = inbox.New(s.store, s.merger, listens(func(_ context.Context, _ inboxTx, e inbox.Event) error { count(e.Key.EventID); return nil }))
		requireOK(t, err)
		all[i] = s
		workers.Go(func() {
			for {
				n, err := s.Resume(ctx, 3)
				if err != nil {
					t.Error(err)
					return
				}
				if n == 0 {
					return
				}
			}
		})
	}
	workers.Wait()
	if len(handled) != 40 {
		t.Error("not every message was heard", handled)
	}
	expect(t, c.b, "(SELECT count(*)=40 AND bool_and(state='PROCESSED' AND attempts=1 AND lease_until IS NULL) FROM channel_webhook_events)")
	expect(t, c.b, "(SELECT count(*)=8 AND bool_and(triggers=5 AND ended_at IS NULL) FROM channel_lookups) AND "+noted)
	for _, s := range all {
		answers.Go(func() {
			for e := range reports {
				if _, err := s.learn(ctx, e); err != nil {
					t.Error(err)
				}
			}
		})
	}
	answers.Wait()
	for id, n := range handled {
		if n != 1 {
			t.Error("handled more than once", id, n)
		}
	}
	expect(t, c.b, "(SELECT count(*)=8 AND bool_and(stage='FINAL' AND progress=1000) FROM channel_facts)")
	expect(t, c.b, "(SELECT count(*)=8 AND bool_and(total=1000) FROM (SELECT sum(amount) total FROM entries JOIN journals j ON j.id=journal_id WHERE side='D' GROUP BY regexp_replace(reference,':[^:]*$','')) s)")
}

// Two handlers lock two subjects crosswise. PostgreSQL ends one of them, and the
// same call runs it again without another attempt or a second effect.
func TestWalletInboxDeadlock(t *testing.T) {
	// The first reports wait for each other's placeholder, later ones for the row.
	for name, known := range map[string]bool{"first reports": false, "known subjects": true} {
		t.Run(name, func(t *testing.T) {
			c := openInbox(t)
			if known {
				c.run(t, "INSERT INTO channel_facts(entity_id,subject) VALUES('issuer','payout:sim:P0'),('issuer','payout:sim:P1')")
			}
			c.crosswise(t)
		})
	}
}

func (c *inboxCase) crosswise(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	store := c.inbox(t, quick, c.keys.vault(t, 1))
	var ready, done sync.WaitGroup
	ready.Add(2)
	var runs [2]int
	for i := range 2 {
		e := payment(fmt.Sprint("e", i), fmt.Sprint("P", i), "1000", inbox.Final)
		_, err := store.Receive(ctx, e)
		requireOK(t, err)
		done.Go(func() {
			r, err := store.Consume(ctx, e.Key, func(ctx context.Context, x inboxTx, _ inbox.Event) (inbox.Result, error) {
				runs[i]++
				if err := book(ctx, x, e.Fact.Subject, "1"); err != nil {
					return inbox.Result{}, err
				}
				if _, err := x.Fact(ctx, fmt.Sprint("payout:sim:P", i)); err != nil {
					return inbox.Result{}, err
				}
				if runs[i] == 1 {
					ready.Done()
					ready.Wait()
				}
				_, err := x.Fact(ctx, fmt.Sprint("payout:sim:P", 1-i))
				return inbox.Result{Disposition: inbox.Triggered}, err
			})
			if err != nil || r.State != inbox.Processed || r.Attempts != 1 {
				t.Error(r.State, r.Attempts, err)
			}
		})
	}
	done.Wait()
	effects, err := c.booked(ctx)
	if requireOK(t, err); runs[0]+runs[1] != 3 || len(effects) != 2 {
		t.Fatal("runs", runs, "effects", effects)
	}
}

// While one process works on an event past its lease, a second one waits and then
// finds the result. A recoverer passes over the event without waiting.
func TestWalletInboxSameNumber(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	retry := quick
	retry.Lease = time.Millisecond
	first, second := c.inbox(t, retry, c.keys.vault(t, 1)), c.inbox(t, retry, c.keys.vault(t, 1))
	e := payment("e1", "P1", "1000", inbox.Final)
	_, err := first.Receive(ctx, e)
	requireOK(t, err)
	var waiting sync.WaitGroup
	r, err := first.Consume(ctx, e.Key, func(ctx context.Context, x inboxTx, e inbox.Event) (inbox.Result, error) {
		waiting.Go(func() {
			r, err := second.Consume(ctx, e.Key, func(context.Context, inboxTx, inbox.Event) (inbox.Result, error) {
				t.Error("handled twice at once")
				return inbox.Result{}, errors.New("too many")
			})
			if err != nil || !r.Replay || r.Result.Reference != "J1" {
				t.Error(r.State, r.Replay, r.Result.Reference, err)
			}
		})
		blocked, n := "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE '%channel_webhook_events%'", 0
		for until := time.Now().Add(5 * time.Second); n == 0 && time.Now().Before(until) && !t.Failed(); time.Sleep(5 * time.Millisecond) {
			requireOK(t, c.b.QueryRow(ctx, blocked).Scan(&n))
		}
		if n == 0 {
			t.Error("the second process did not wait")
		}
		soon, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if keys, err := second.Claim(soon, 10); err != nil || len(keys) != 0 {
			t.Error("claimed", keys, err)
		}
		return inbox.Result{Disposition: inbox.Triggered, Reference: "J1"}, book(ctx, x, e.Fact.Subject, "1")
	})
	waiting.Wait()
	if err != nil || r.State != inbox.Processed || r.Attempts != 1 {
		t.Fatal(r.State, r.Attempts, err)
	}
	effects, err := c.booked(ctx)
	if requireOK(t, err); len(effects) != 1 {
		t.Fatal(effects)
	}
}

const inboxVictim = "LPMM_INBOX_VICTIM"

type victim struct {
	Schema, Step string
	Keys         inboxKeys
}

// dying is a store whose process may end between the question and the commit.
type dying struct {
	*postgres.Inbox
	die func(string)
}

func (d dying) Consume(ctx context.Context, key inbox.Key, do func(context.Context, inboxTx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	return d.Inbox.Consume(ctx, key, func(ctx context.Context, x inboxTx, e inbox.Event) (inbox.Result, error) {
		d.die("attempt counted")
		out, err := do(ctx, x, e)
		d.die("question written")
		return out, err
	})
}

// TestWalletInboxVictim is the process that TestWalletInboxCrash kills.
func TestWalletInboxVictim(t *testing.T) {
	if os.Getenv(inboxVictim) == "" {
		return // Only its parent gives it something to do.
	}
	var v victim
	requireOK(t, json.Unmarshal([]byte(os.Getenv(inboxVictim)), &v))
	die := func(step string) {
		if step == v.Step {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	store, err := postgres.NewInbox(postgres.New(inboxPool(t, v.Schema)), "issuer", v.Keys.vault(t, 1), quick)
	requireOK(t, err)
	merger, err := inbox.NewMerger(v.Keys.sealer(t, 1), func(ctx context.Context, x inboxTx, change inbox.Change) (string, error) {
		die("fact written")
		return settle(ctx, x, change)
	}, unheard)
	requireOK(t, err)
	e := payment("e1", "P1", "1000", inbox.Final)
	_, err = store.Receive(t.Context(), e)
	requireOK(t, err)
	die("received")
	service, err := inbox.New(dying{store, die}, merger, listens(func(context.Context, inboxTx, inbox.Event) error { die("guard taken"); return nil }))
	requireOK(t, err)
	_, err = service.Accept(t.Context(), e)
	requireOK(t, err)
	die("committed")
	requireOK(t, store.Within(t.Context(), func(ctx context.Context, x inboxTx) error {
		_, err := merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query, Reference: e.Key.EventID}, e.Evidence)
		die("effects written")
		return err
	}))
	die("answered")
	t.Fatal("still alive after", v.Step)
}

func (c *inboxCase) kill(t *testing.T, step string) {
	t.Helper()
	task, err := json.Marshal(victim{c.cfg.RuntimeParams["search_path"], step, c.keys})
	requireOK(t, err)
	self := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWalletInboxVictim$")
	self.Env = append(os.Environ(), inboxVictim+"="+string(task), "TMPDIR="+t.TempDir())
	out, err := self.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("%s: the process was not killed: %v\n%s", step, err, out)
	}
}

// The process is killed between any two steps. Nothing is lost, nothing is done
// twice, and the next process finishes the event once its lease is over. The
// question is there exactly when the event is processed, and the effects are there
// exactly when the answer is.
func TestWalletInboxCrash(t *testing.T) {
	for step, want := range map[string]struct {
		attempts           int
		finished, answered bool
	}{"received": {0, false, false}, "attempt counted": {1, false, false}, "guard taken": {1, false, false}, "question written": {1, false, false}, "committed": {1, true, false},
		"fact written": {1, true, false}, "effects written": {1, true, false}, "answered": {1, true, true}} {
		t.Run(step, func(t *testing.T) {
			c := openInbox(t)
			ctx := t.Context()
			c.kill(t, step)
			effects, err := c.booked(ctx)
			requireOK(t, err)
			var state string
			var attempts, facts, questions int
			requireOK(t, c.b.QueryRow(ctx, "SELECT state,attempts,(SELECT count(*) FROM channel_facts),(SELECT count(*) FROM channel_lookups WHERE triggers=1) FROM channel_webhook_events").Scan(&state, &attempts, &facts, &questions))
			if attempts != want.attempts || (state == "PROCESSED") != want.finished || (questions == 1) != want.finished || len(effects) != facts || (facts == 1) != want.answered {
				t.Fatal("after the crash", state, attempts, questions, effects, facts)
			}
			s := c.service(t, c.inbox(t, quick, c.keys.vault(t, 1)), c.keys.sealer(t, 1), settle, unheard)
			until := time.Now().Add(10 * time.Second)
			for n := 0; n == 0 && !want.finished; time.Sleep(20 * time.Millisecond) {
				n, err = s.Resume(ctx, 10)
				if requireOK(t, err); time.Now().After(until) {
					t.Fatal("the event never became due")
				}
			}
			e := payment("e1", "P1", "1000", inbox.Final)
			r, err := s.Accept(ctx, e) // The provider repeats it.
			if requireOK(t, err); !r.Replay || r.Result != (inbox.Result{Disposition: inbox.Triggered, Reference: "P1"}) {
				t.Fatal(r.Replay, r.Result)
			}
			c.asked(t, "P1:1")
			expect(t, c.b, "(SELECT bool_and(kind='PAYOUT' AND recorded AND ended_at IS NULL) FROM channel_lookups)")
			for _, first := range []bool{!want.answered, false} {
				expected := inbox.Result{Disposition: inbox.Unchanged}
				if first {
					expected = inbox.Result{Disposition: inbox.Applied, Reference: "J-e1"}
				}
				if got, err := s.learn(ctx, e); err != nil || got != expected {
					t.Fatal(got, err)
				}
			}
			effects, err = c.booked(ctx)
			if requireOK(t, err); !slices.Equal(effects, []string{"payout:sim:P1"}) {
				t.Fatal(effects)
			}
		})
	}
	// An event that kills every process stops by itself and waits for a person.
	t.Run("poison", func(t *testing.T) {
		c := openInbox(t)
		for range quick.Limit {
			c.kill(t, "attempt counted")
			c.run(t, "UPDATE channel_webhook_events SET due_at=now(),lease_until=now()")
		}
		var heard []inbox.Incident
		s := c.service(t, c.inbox(t, quick, c.keys.vault(t, 1)), c.keys.sealer(t, 1), settle, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) })
		if n, err := s.Resume(t.Context(), 10); n != 0 || !errors.Is(err, inbox.ErrSuspended) || len(heard) != 1 || heard[0].Kind != inbox.NeedsPerson || heard[0].Subject != "payout:sim:P1" {
			t.Fatal(n, err, heard)
		}
		c.run(t, "UPDATE channel_webhook_events SET due_at=now()") // The claim before had moved it.
		if n, err := s.Resume(t.Context(), 10); n != 0 || err != nil || len(heard) != 1 {
			t.Fatal("a suspended event was tried again", n, err, heard)
		}
		expect(t, c.b, "(SELECT state='SUSPENDED' AND attempts=3 AND last_error='INTERRUPTED' FROM channel_webhook_events) AND NOT EXISTS (SELECT FROM journals)")
	})
}

// committing is a pool that lets the test act at each commit. It knows the session of
// the transaction that has begun last.
type committing struct {
	*pgxpool.Pool
	pid    uint32
	commit func(store func() error) error
}

type committingTx struct {
	pgx.Tx
	pool *committing
}

func (w *committing) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := w.Pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	w.pid = tx.Conn().PgConn().PID()
	return committingTx{tx, w}, nil
}

func (x committingTx) Commit(ctx context.Context) error {
	return x.pool.commit(func() error { return x.Tx.Commit(ctx) })
}

// watch opens a store on such a pool. Until the test says otherwise it only commits.
func (c *inboxCase) watch(t *testing.T) (*committing, *postgres.Inbox) {
	t.Helper()
	w := &committing{Pool: inboxPool(t, c.cfg.RuntimeParams["search_path"]), commit: func(store func() error) error { return store() }}
	store, err := postgres.NewInbox(postgres.New(w), "issuer", c.keys.vault(t, 1), quick)
	requireOK(t, err)
	return w, store
}

// sever ends the session of the open transaction and no other. PostgreSQL only
// sends a signal, so this waits until the session is gone.
func (c *inboxCase) sever(t *testing.T, w *committing) {
	t.Helper()
	expect(t, c.a, "pg_terminate_backend($1)", w.pid)
	for until, n := time.Now().Add(10*time.Second), 1; n > 0; time.Sleep(time.Millisecond) {
		if requireOK(t, c.a.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE pid=$1", w.pid).Scan(&n)); time.Now().After(until) {
			t.Fatal("the session does not end")
		}
	}
}

// The connection breaks while a message is being heard. The attempt counts, its
// question is gone, and the next one succeeds.
func TestWalletInboxConnectionLost(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	broken := false
	pool, store := c.watch(t)
	s := c.service(t, store, c.keys.sealer(t, 1), settle, unheard)
	var err error
	s.Service, err = inbox.New(store, s.merger, listens(func(ctx context.Context, x inboxTx, _ inbox.Event) error {
		_, err := x.Trigger(ctx, inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventPayout, Reference: "lost", Recorded: true}, 0)
		if !broken {
			broken = true
			c.sever(t, pool)
		}
		return err
	}))
	requireOK(t, err)
	e := payment("e1", "P1", "1000", inbox.Final)
	if r, err := s.Accept(ctx, e); err == nil || r.State != inbox.Received || !broken {
		t.Fatal("nothing was lost", r.State, err)
	}
	c.asked(t)
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		backlog, err := store.Backlog(ctx)
		if requireOK(t, err); backlog.Waiting == 0 {
			break
		}
		if backlog.KeyMissing != 0 {
			t.Fatal("no key is missing", backlog)
		}
		if _, err := s.Resume(ctx, 10); err != nil || time.Now().After(until) {
			t.Fatal("not finished", err)
		}
	}
	c.asked(t, "P1:1", "lost:1")
	expect(t, c.b, "(SELECT state='PROCESSED' AND attempts=2 FROM channel_webhook_events) AND "+noted)
	_, err = s.learn(ctx, e)
	requireOK(t, err)
	effects, err := c.booked(ctx)
	if requireOK(t, err); !slices.Equal(effects, []string{"payout:sim:P1"}) {
		t.Fatal(effects)
	}
}

// Accept commits three times: the event, the attempt and the question. Each commit
// is lost once on its way to the database, and once only its answer is lost. The
// lease may be over by then, and another process takes the event. However it ends,
// one message is one trigger, and only a message with a number of its own is
// another one.
func TestWalletInboxLostCommit(t *testing.T) {
	const (
		before  = "never stored"
		after   = "answer lost"
		overdue = "stored, then the lease is over"
		both    = "never stored, then the lease is over"
	)
	const event, attempt, question = 1, 2, 3
	for _, k := range []struct {
		commit int
		how    string
		// How often the event was tried, and how often its message was heard.
		attempts, heard int
		failed, replay  bool
	}{
		{event, before, 1, 1, false, false}, {event, after, 1, 1, false, false},
		{attempt, before, 1, 1, true, true}, {attempt, after, 2, 1, true, true}, {attempt, overdue, 2, 1, false, true},
		{question, before, 1, 2, false, false}, {question, after, 1, 1, false, true}, {question, both, 2, 2, false, true},
	} {
		t.Run(fmt.Sprint(k.commit, " ", k.how), func(t *testing.T) {
			c := openInbox(t)
			ctx := t.Context()
			heard, commits := 0, 0
			process := func(store *postgres.Inbox) asker {
				s := c.service(t, store, c.keys.sealer(t, 1), settle, unheard)
				var err error
				s.Service, err = inbox.New(store, s.merger, listens(func(context.Context, inboxTx, inbox.Event) error { heard++; return nil }))
				requireOK(t, err)
				return s
			}
			pool, store := c.watch(t)
			s, other := process(store), process(c.inbox(t, quick, c.keys.vault(t, 1)))
			takeover := func() {
				c.run(t, "UPDATE channel_webhook_events SET due_at=now(),lease_until=now()")
				if n, err := other.Resume(ctx, 10); n != 1 || err != nil {
					t.Fatal("not taken over", n, err)
				}
			}
			pool.commit = func(store func() error) error {
				if commits++; commits != k.commit {
					return store()
				}
				lost := k.how == before || k.how == both
				if lost {
					c.sever(t, pool)
				}
				err := store()
				if lost != (err != nil) {
					t.Fatal("the commit", err)
				}
				if k.how == overdue || k.how == both {
					takeover()
				}
				if k.how == after {
					return errors.New("the answer to a stored commit is lost")
				}
				return err
			}
			e := payment("e1", "P1", "1000", inbox.Final)
			r, err := s.Accept(ctx, e)
			if k.failed != (err != nil) || k.failed && !errors.Is(err, postgres.ErrCommitUnknown) || commits < k.commit {
				t.Fatal(r.State, commits, err)
			}
			if k.failed {
				c.asked(t)
				takeover()
			}
			for range 2 { // The provider has heard nothing and repeats it.
				if !k.failed && (r.State != inbox.Processed || r.Replay != k.replay || r.Result != (inbox.Result{Disposition: inbox.Triggered, Reference: "P1"})) {
					t.Fatal(r.State, r.Replay, r.Result)
				}
				c.asked(t, "P1:1")
				r, err = s.Accept(ctx, e)
				requireOK(t, err)
				k.failed, k.replay = false, true
			}
			if heard != k.heard {
				t.Error("heard", heard)
			}
			expect(t, c.b, "(SELECT state='PROCESSED' AND attempts=$1 AND lease_until IS NULL FROM channel_webhook_events) AND "+noted, k.attempts)
			due := "SELECT due_at FROM channel_lookups"
			var first, second time.Time
			requireOK(t, c.b.QueryRow(ctx, due).Scan(&first))
			_, err = s.Accept(ctx, payment("e2", "P1", "1000", inbox.Final))
			requireOK(t, err)
			c.asked(t, "P1:2") // The same question, and no sooner or later than before.
			if requireOK(t, c.b.QueryRow(ctx, due).Scan(&second)); !first.Equal(second) {
				t.Error("due", first, second)
			}
		})
	}
}

// Without the old key nothing is decided and people are told. That concerns the
// answers, and the events that nobody can open. With it, one attempt is enough. Nothing readable is stored or reported.
func TestWalletInboxKeys(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	var heard []inbox.Incident
	alarm := func(_ context.Context, i inbox.Incident) { heard = append(heard, i) }
	retry := quick
	retry.Limit = 2
	service := func(vault *postgres.Vault, sealer *inbox.Sealer) (*postgres.Inbox, asker) {
		store := c.inbox(t, retry, vault)
		return store, c.service(t, store, sealer, settle, alarm)
	}
	_, old := service(c.keys.vault(t, 1), c.keys.sealer(t, 1))
	_, err := old.tell(ctx, payment("e1", "P1", "200", inbox.Open))
	requireOK(t, err)

	due := func() { c.run(t, "UPDATE channel_webhook_events SET due_at=now() WHERE state='RECEIVED'") }
	store, without := service(c.keys.vault(t, 1), c.keys.sealer(t, 2))
	next := payment("e2", "P1", "600", inbox.Open)
	_, err = store.Receive(ctx, next)
	requireOK(t, err)
	for range 4 { // More often than the limit.
		if got, again := without.learn(ctx, next); got != (inbox.Result{}) || !errors.Is(again, inbox.ErrIncomparable) {
			t.Fatal(got, again)
		}
	}
	expect(t, c.b, "(SELECT progress=200 FROM channel_facts)")
	// The event itself cannot be opened either.
	store2, blind := service(c.keys.vault(t, 2), c.keys.sealer(t, 2, 1))
	var closed error
	for range 3 {
		due()
		var n int
		if n, closed = blind.Resume(ctx, 10); n != 0 || !errors.Is(closed, inbox.ErrIncomparable) {
			t.Fatal(n, closed)
		}
	}
	if _, repeated := blind.Accept(ctx, payment("e2", "P1", "600", inbox.Open)); !errors.Is(repeated, inbox.ErrIncomparable) {
		t.Fatal("compared without the key", repeated)
	}
	// The queue of another entity shows nothing of it.
	other, err := postgres.NewInbox(c.ledger(t), "other", c.keys.vault(t, 2, 1), retry)
	requireOK(t, err)
	due()
	claimed, err := other.Claim(ctx, 10)
	requireOK(t, err)
	pending, err := other.Pending(ctx, 10)
	requireOK(t, err)
	backlog, err := other.Backlog(ctx)
	if requireOK(t, err); len(claimed)+len(pending) != 0 || backlog != (inbox.Backlog{}) {
		t.Fatal(claimed, pending, backlog)
	}
	if err := other.Release(ctx, inbox.Key{Provider: "sim", EventID: "e2"}, "operator", "case-1"); !errors.Is(err, inbox.ErrMissing) {
		t.Fatal(err)
	}
	if len(heard) != 8 || heard[0].Subject != "payout:sim:P1" || !slices.Equal(heard[0].Missing, []int32{1}) || heard[6].Source != (inbox.Source{Channel: inbox.Webhook, Reference: "e2"}) || !reflect.DeepEqual(heard[6], heard[7]) {
		t.Fatal(heard)
	}
	for _, s := range []*postgres.Inbox{store, store2} {
		if b, err := s.Backlog(ctx); err != nil || b.Waiting != 1 || b.KeyMissing != 1 || b.Suspended != 0 || time.Since(b.Oldest) > time.Minute {
			t.Fatal(b, err)
		}
	}
	_, both := service(c.keys.vault(t, 2, 1), c.keys.sealer(t, 2, 1))
	due()
	if n, err := both.Resume(ctx, 10); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if got, err := both.learn(ctx, next); got.Disposition != inbox.Applied || err != nil {
		t.Fatal(got, err)
	}
	// The next key counts only once its owner has registered it.
	expect(t, c.b, "(SELECT bool_and(seal_hmac_key_version=1) FROM channel_fact_seals) AND NOT EXISTS (SELECT FROM wallet_rekeys)")
	// Nor does the key of another table count.
	c.register(t, "wallet_users", "email_hmac_key_version", 2)
	_, err = both.tell(ctx, payment("e3", "P1", "600", inbox.Open))
	requireOK(t, err)
	expect(t, c.b, "(SELECT bool_and(seal_hmac_key_version=1) FROM channel_fact_seals)")
	c.register(t, "channel_fact_seals", "seal_hmac_key_version", 2)
	_, err = both.tell(ctx, payment("e4", "P1", "600", inbox.Open))
	requireOK(t, err)
	expect(t, c.b, "(SELECT count(*)=2 AND bool_and(seal_hmac_key_version=2) FROM channel_fact_seals) AND (SELECT count(*)=2 FROM wallet_rekeys WHERE table_name='channel_fact_seals')")
	// A key that is one version ahead has to wait as well.
	requireOK(t, store2.Within(ctx, func(ctx context.Context, x inboxTx) error {
		f, err := x.Fact(ctx, "payout:sim:P1")
		requireOK(t, err)
		f.Content["target"] = inbox.Seal{Version: 3, Sum: ports.NewSecret(strings.Repeat("ab", 32))}
		return x.SetFact(ctx, f)
	}))
	expect(t, c.b, "(SELECT bool_and(seal_hmac_key_version=2) FROM channel_fact_seals)")
	// Once the registration is closed, the seals that are left keep their key.
	_, err = old.tell(ctx, payment("e5", "P2", "0", inbox.Open))
	requireOK(t, err)
	c.run(t, "UPDATE wallet_key_versions SET closed_at=now() WHERE table_name='channel_fact_seals'")
	_, err = both.tell(ctx, payment("e6", "P2", "0", inbox.Open))
	requireOK(t, err)
	expect(t, c.b, "(SELECT count(*)=2 AND bool_and(seal_hmac_key_version=1) FROM channel_fact_seals WHERE subject='payout:sim:P2')")
	// Under the new key an old number is still told apart from other content.
	_, err = both.tell(ctx, payment("e1", "P1", "200", inbox.Open))
	requireOK(t, err)
	altered := payment("e1", "P1", "200", inbox.Open)
	altered.Raw = []byte("other content")
	altered.Digest = sha256.Sum256(altered.Raw)
	for range 2 {
		if _, err := both.Accept(ctx, altered); !errors.Is(err, inbox.ErrConflict) {
			t.Fatal(err)
		}
	}
	expect(t, c.b, "(SELECT count(*)=1 AND bool_and(content_hmac_key_version=1 AND raw_key_version=2) FROM channel_webhook_conflicts)")
	// Another content under the same key is no renewal, whoever writes it.
	if err := store2.Within(ctx, func(ctx context.Context, x inboxTx) error {
		f, err := x.Fact(ctx, "payout:sim:P1")
		requireOK(t, err)
		f.Content["target"] = inbox.Seal{Version: f.Content["target"].Version, Sum: ports.NewSecret(strings.Repeat("ab", 32))}
		return x.SetFact(ctx, f)
	}); !refusedBy(err, "LP003") {
		t.Fatal("a seal was replaced", err)
	}
	// Nobody makes one entity answer for another.
	if _, err := other.Receive(ctx, payment("e1", "P1", "200", inbox.Open)); !errors.Is(err, inbox.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := other.Consume(ctx, inbox.Key{Provider: "sim", EventID: "e1"}, nil); !errors.Is(err, inbox.ErrMissing) {
		t.Fatal(err)
	}

	stored := c.facts(t) + fmt.Sprintf("%v %+v %#v", errors.Join(err, closed), heard, c.keys.vault(t, 1))
	for _, plain := range []string{"000123456789", "Ada Example", "other content", c.keys.Vault[1]} {
		if strings.Contains(stored, plain) || strings.Contains(stored, hex.EncodeToString([]byte(plain))) {
			t.Error("readable:", plain)
		}
	}
	effects, err := c.booked(ctx)
	if requireOK(t, err); len(effects) != 2 {
		t.Fatal(effects)
	}
}

// The tables refuse what a genuine event says. Its bytes are kept, a review is
// opened, and the plain columns show nothing of it. Without room for the bytes
// nothing is stored, and the caller hears that.
func TestWalletInboxRefused(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	var heard []inbox.Incident
	store := c.inbox(t, quick, c.keys.vault(t, 1))
	s := c.service(t, store, c.keys.sealer(t, 1), settle, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) })
	long := payment("e1", "P1", "1000", inbox.Final)
	long.Fact.Subject = "payout:sim:" + strings.Repeat("9", 600)
	late := payment("e2", "P2", "1000", inbox.Final)
	late.OccurredAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	// A provider can write a null character into any text of its JSON.
	subject, number, kind, nothing := payment("e4", "P4\x00", "1000", inbox.Final), payment("e5\x00", "P5", "1000", inbox.Final), payment("e6", "P6", "1000", inbox.Final), payment("e7", "P7", "1000", inbox.Final)
	kind.Kind += "\x00"
	nothing.Fact.Subject = ""
	refused := []inbox.Event{long, late, subject, number, kind, nothing}
	for i, e := range refused {
		for _, replay := range []bool{false, true} {
			r, err := s.Accept(ctx, e)
			if requireOK(t, err); r.State != inbox.Processed || r.Replay != replay || r.Result.Disposition != inbox.Unreadable || string(r.Event.Raw) != string(e.Raw) {
				t.Fatal(r.State, r.Replay, r.Result)
			}
		}
		if len(heard) != i+1 || heard[i].Kind != inbox.Refused || len(heard[i].Subject) > 200 {
			t.Fatal(heard)
		}
	}
	expect(t, c.b, "(SELECT count(*)=6 AND bool_and(kind='UNREADABLE' AND detail->>'error'='REFUSED') FROM channel_webhook_events) AND NOT EXISTS (SELECT FROM channel_facts)")
	large := payment("e3", "P3", "1000", inbox.Final)
	large.Raw = []byte(strings.Repeat("x", 80<<10))
	large.Digest = sha256.Sum256(large.Raw)
	if _, err := s.Accept(ctx, large); !errors.Is(err, inbox.ErrUnfiled) || len(heard) != 7 || heard[6].Kind != inbox.Unfiled {
		t.Fatal(err, heard)
	}
	expect(t, c.b, "(SELECT count(*)=6 FROM channel_webhook_events)")
}

// What a bank, a chain or a reviewer writes as the reason may name people and
// accounts. It is found in the encrypted message only.
func TestWalletInboxReasons(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	store := c.inbox(t, quick, c.keys.vault(t, 1))
	s := c.service(t, store, c.keys.sealer(t, 1), func(_ context.Context, _ inboxTx, change inbox.Change) (string, error) {
		return "J-" + change.Source.Reference, nil
	}, unheard)
	const text = "account 000123456789 of Ada Example is closed"
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	value, err := amount.Parse("1000", 6)
	requireOK(t, err)
	usd := ports.Money{Asset: "USD", Value: value}
	for id, evidence := range map[string]inbox.Evidence{
		"decision": inbox.Decision("sim", kyc.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 1, State: kyc.Rejected, Reason: text, At: at}),
		"account": inbox.Account("sim", fiatrail.VirtualAccount{VendorRef: "V1", CustomerRef: "W1", Currency: "USD", HolderName: ports.NewSecret("Ada Example"),
			AccountNumber: ports.NewSecret("000123456789"), State: fiatrail.AccountRejected, Reason: text, At: at}),
		"payout": inbox.Payout("sim", ports.PayoutObservation{PayoutID: "P1", Network: "USD_ABA", Requested: usd, Target: ports.NewSecret("000123456789"),
			Outcome: ports.FailedUnpaid, Failed: value, Reason: text, At: at}),
	} {
		raw := []byte("{\"id\":\"" + id + "\",\"reason\":\"" + text + "\"}")
		kind := map[string]ports.EventKind{"decision": ports.EventDecision, "account": ports.EventAccount, "payout": ports.EventPayout}[id]
		r, err := s.tell(ctx, inbox.Event{Key: inbox.Key{Provider: "sim", EventID: id}, Digest: sha256.Sum256(raw), Raw: raw, Kind: kind, OccurredAt: at, Evidence: evidence})
		if requireOK(t, err); r.Result.Disposition != inbox.Applied || !strings.Contains(string(r.Event.Raw), text) {
			t.Fatal(id, r.Result)
		}
	}
	expect(t, c.b, "(SELECT count(*)=3 AND bool_and(detail->>'reason'='OTHER') FROM channel_webhook_events)")
	stored := c.facts(t)
	for _, plain := range []string{"000123456789", "Ada Example", "is closed"} {
		if strings.Contains(stored, plain) || strings.Contains(stored, hex.EncodeToString([]byte(plain))) {
			t.Error("readable:", plain)
		}
	}
}

// statements remembers the text of every query.
type statements struct{ seen []string }

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	s.seen = append(s.seen, q.SQL)
	return ctx
}
func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The monitor may ask at any time, so its question must not read the history. The
// statement that the store has sent is planned again for any entity.
func TestWalletInboxBacklogPlan(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	c.run(t, `INSERT INTO channel_webhook_events(provider,delivery_event_id,entity_id,kind,subject,content_hmac,content_hmac_key_version,raw_cipher,raw_key_version,evidence_cipher,evidence_key_version)
 SELECT 'sim','e'||n,'issuer','PAYOUT','payout:sim:P'||n,sha256(n::text::bytea),1,decode(repeat('00',40),'hex'),1,decode(repeat('00',40),'hex'),1 FROM generate_series(1,5000) n`,
		"UPDATE channel_webhook_events SET state='PROCESSED',disposition='TRIGGERED',unverified=false,processed_at=now() WHERE delivery_event_id NOT IN ('e1','e2','e3')")
	_, err := c.a.Exec(ctx, "ANALYZE channel_webhook_events")
	requireOK(t, err)
	cfg := inboxPool(t, c.cfg.RuntimeParams["search_path"]).Config()
	trace := &statements{}
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	requireOK(t, err)
	t.Cleanup(pool.Close)
	store, err := postgres.NewInbox(postgres.New(pool), "issuer", c.keys.vault(t, 1), quick)
	requireOK(t, err)
	backlog, err := store.Backlog(ctx)
	if requireOK(t, err); backlog.Waiting != 3 || backlog.Suspended != 0 {
		t.Fatal(backlog)
	}
	i := slices.IndexFunc(trace.seen, func(sql string) bool { return strings.Contains(sql, "ChannelBacklog") })
	if i < 0 {
		t.Fatal(trace.seen)
	}
	plan, err := c.a.PgConn().Exec(ctx, "EXPLAIN (GENERIC_PLAN) "+trace.seen[i]).ReadAll() // Its parameter has no value.
	requireOK(t, err)
	var text strings.Builder
	for _, line := range plan[0].Rows {
		text.Write(append(line[0], '\n'))
	}
	if !strings.Contains(text.String(), "channel_webhook_backlog") || strings.Contains(text.String(), "Seq Scan") {
		t.Fatal("the backlog reads the whole table\n" + text.String())
	}
	t.Log(text.String())
}
