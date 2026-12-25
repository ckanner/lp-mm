package inbox_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxmem"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestRetryPolicy(t *testing.T) {
	good := inbox.Retry{Limit: 3, First: time.Second, Max: 5 * time.Second, Lease: time.Minute}
	if !good.Valid() {
		t.Fatal("refused", good)
	}
	for name, change := range map[string]func(*inbox.Retry){
		"no limit": func(r *inbox.Retry) { r.Limit = 0 }, "no delay": func(r *inbox.Retry) { r.First = 0 },
		"max below first": func(r *inbox.Retry) { r.Max = time.Millisecond }, "no lease": func(r *inbox.Retry) { r.Lease = 0 },
	} {
		bad := good
		if change(&bad); bad.Valid() {
			t.Error("accepted", name)
		}
	}
	for attempts, want := range []time.Duration{time.Second, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if got := good.Delay(attempts); got != want {
			t.Error(attempts, got, want)
		}
	}
	if got := good.Delay(1 << 40); got != good.Max || (inbox.Retry{}).Delay(9) != 0 {
		t.Error(got)
	}
}

// closed is a store that cannot open its own events.
type closed struct{ *inboxmem.Store }

func (c closed) Consume(context.Context, inbox.Key, func(context.Context, memTx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	return inbox.Record{State: inbox.Received}, &inbox.Incomparable{Subject: "payout:simva:P1", Missing: []int32{7}}
}

// answers replaces what Receive says about an event.
type answers struct {
	*inboxmem.Store
	receive func(inbox.Event) (inbox.Record, error)
}

func (a answers) Receive(_ context.Context, e inbox.Event) (inbox.Record, error) { return a.receive(e) }

// Every missing key and every event that needs a person is reported, with
// identifiers and never with content. Once the old key is back, one attempt
// finishes the event.
func TestAlarms(t *testing.T) {
	var heard []inbox.Incident
	want := func(incidents ...inbox.Incident) {
		t.Helper()
		if !reflect.DeepEqual(heard, incidents) {
			t.Fatalf("got %+v, want %+v", heard, incidents)
		}
		heard = nil
	}
	now, retry := clock(), inbox.Retry{Limit: 2, First: time.Second, Max: time.Second, Lease: time.Second}
	m := inboxmem.NewRetrying(retry, func() time.Time { return now })
	broken := errors.New("no such account: secret-text")
	var failure error
	build := func(store inbox.Store[memTx], s *inbox.Sealer) asker {
		merger := must(inbox.NewMerger(s, post, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) }))
		return asker{must(inbox.New(store, merger, listens(func(context.Context, memTx, inbox.Event) error { return failure }))), merger, m}
	}
	e := event("e1", "1", inbox.Open, "ACCEPTED", "0")
	e.Content = map[string]ports.Secret{"target": ports.NewSecret("secret-text"), "network": ports.NewSecret("ERC20")}
	if _, err := build(m, sealer(1)).tell(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	want()

	next := event("e2", "2", inbox.Final, "SUCCEEDED", "5")
	next.Content = e.Content
	from := inbox.Source{Channel: inbox.Query, Reference: "e2"}
	missing := inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:simva:P1", Source: from, Missing: []int32{1}}
	without := build(m, sealer(2))
	var named *inbox.Incomparable
	// The message itself needs no comparison. The answer to the question does.
	r, err := without.tell(t.Context(), next)
	if !errors.As(err, &named) || named.Subject != "payout:simva:P1" || strings.Contains(err.Error(), "secret-text") || r.State != inbox.Processed {
		t.Fatal(r.State, err)
	}
	want(missing)
	for range 4 {
		if _, err := without.learn(t.Context(), from, next.Evidence); !errors.Is(err, inbox.ErrIncomparable) || len(m.Effects()) != 1 {
			t.Fatal(err)
		}
		want(missing)
	}
	if got, err := build(m, sealer(2, 1)).learn(t.Context(), from, next.Evidence); got.Disposition != inbox.Applied || err != nil || len(m.Effects()) != 2 {
		t.Fatal("the key is back", got, err, m.Effects())
	}
	want()

	// The other channels keep no event, so the alarm is all that is left of them.
	_, err = build(m, sealer(3)).learn(t.Context(), inbox.Source{Channel: inbox.Query}, next.Evidence)
	if !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:simva:P1", Source: inbox.Source{Channel: inbox.Query}, Missing: []int32{2}})

	failure = broken
	last := event("e3", "3", inbox.Open, "ACCEPTED", "0")
	last.Fact.Subject = "payout:simva:P3"
	s := build(m, sealer(2))
	if r, err := s.Accept(t.Context(), last); !errors.Is(err, broken) || r.State != inbox.Received {
		t.Fatal(r.State, err)
	}
	want()
	if r, err := s.Accept(t.Context(), last); !errors.Is(err, broken) || r.State != inbox.Suspended {
		t.Fatal(r.State, err)
	}
	want(inbox.Incident{Kind: inbox.NeedsPerson, Subject: "payout:simva:P3", Source: inbox.Source{Channel: inbox.Webhook, Reference: "e3"}})
	// The provider may stop sending it, and nobody is told twice.
	if r, err := s.Accept(t.Context(), last); err != nil || r.State != inbox.Suspended {
		t.Fatal(r.State, err)
	}
	want()

	if _, err := build(closed{m}, sealer(2)).Accept(t.Context(), event("e4", "4", inbox.Open, "ACCEPTED", "0")); !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:simva:P1", Source: inbox.Source{Channel: inbox.Webhook, Reference: "e4"}, Missing: []int32{7}})

	// The number is known, but not whether the content is the same.
	unknown := answers{m, func(inbox.Event) (inbox.Record, error) {
		return inbox.Record{}, &inbox.Incomparable{Subject: "payout:simva:P1", Missing: []int32{6, 7}}
	}}
	if _, err := build(unknown, sealer(2)).Accept(t.Context(), next); !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:simva:P1", Source: inbox.Source{Channel: inbox.Webhook, Reference: "e2"}, Missing: []int32{6, 7}})
}

// Providers write the same EVM or TRON transaction in either letter case. It
// stays one subject and no contradiction. On SOL the case tells two apart.
func TestTransactionSpelling(t *testing.T) {
	for network, same := range map[string]bool{"ERC20": true, "TRC20": true, "SOL": false} {
		line := func(id string) inbox.Evidence {
			return moved(func(x *ports.Transfer) { x.ID.Network, x.ID.ExternalTxID = network, id })
		}
		pay := func(id string) inbox.Evidence {
			o := observed(ports.Succeeded, "1000", "1000", "0", id)
			o.Network = network
			return inbox.Payout("sim", o)
		}
		if a, b := line("0xAbC"), line("0xabc"); (a.Fact.Subject == b.Fact.Subject) != same || (a.Detail["external_tx_id"] == "0xabc") != same {
			t.Error("transfer", network, a.Fact.Subject, b.Fact.Subject, a.Detail["external_tx_id"])
		}
		r := record(t)
		r.apply(pay("0xAbC"))
		if got := r.apply(pay("0xabc")).Disposition; (got == inbox.Unchanged) != same {
			t.Error("payout", network, got)
		}
	}
}

// The store refuses what a genuine event says. Its bytes are filed for a review,
// once, and people are told. If even that fails, nobody may take it for done.
func TestRefusedEvents(t *testing.T) {
	var heard []inbox.Incident
	m := inboxmem.New()
	narrow := func(limit int) answers {
		return answers{m, func(e inbox.Event) (inbox.Record, error) {
			if len(e.Fact.Subject) > limit {
				return inbox.Record{}, errors.Join(inbox.ErrInvalid, errors.New("too long"))
			}
			return m.Receive(t.Context(), e)
		}}
	}
	build := func(store inbox.Store[memTx]) *inbox.Service[memTx] {
		return must(inbox.New(store, must(inbox.NewMerger(sealer(1), post, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) })), listens(nothing)))
	}
	e := event("e1", "1", inbox.Final, "SUCCEEDED", "5")
	e.Fact.Subject = "payout:simva:" + strings.Repeat("9", 300)
	id := "e1:" + e.Digest.String()
	key := inbox.Key{Provider: e.Key.Provider, EventID: "unreadable:" + id}
	told := []inbox.Incident{{Kind: inbox.Refused, Subject: "unreadable:" + e.Key.Provider + ":" + id, Source: inbox.Source{Channel: inbox.Webhook, Reference: key.EventID}}}
	for _, replay := range []bool{false, true} {
		r, err := build(narrow(200)).Accept(t.Context(), e)
		if err != nil || r.State != inbox.Processed || r.Replay != replay || r.Event.Key != key || r.Event.Kind != ports.EventUnreadable || string(r.Event.Raw) != string(e.Raw) || r.Event.Digest != e.Digest ||
			r.Result != (inbox.Result{Disposition: inbox.Unreadable, Reference: "J-" + key.EventID}) || r.Event.Detail["event_id"] != "e1" || r.Event.Detail["error"] != "REFUSED" {
			t.Fatal(r.State, r.Replay, r.Result, r.Event.Key, r.Event.Detail, err)
		}
		if !reflect.DeepEqual(heard, told) {
			t.Fatalf("got %+v, want %+v", heard, told)
		}
	}
	if len(m.Effects()) != 1 {
		t.Fatal("reviews", m.Effects())
	}

	// An event about nothing, and null characters in each part of its name.
	for i, change := range []func(*inbox.Event){
		func(e *inbox.Event) { e.Fact.Subject = "" }, func(e *inbox.Event) { e.Fact.Subject += "\x00" },
		func(e *inbox.Event) { e.Kind += "\x00" }, func(e *inbox.Event) { e.Key.EventID += "\x00" },
	} {
		heard = nil
		bad := event(fmt.Sprint("n", i), fmt.Sprint("n", i), inbox.Final, "SUCCEEDED", "5")
		change(&bad)
		number := fmt.Sprint("n", i)
		if i == 3 {
			number = "unnumbered"
		}
		r, err := build(m).Accept(t.Context(), bad)
		if err != nil || r.Result.Disposition != inbox.Unreadable || r.Event.Key.EventID != "unreadable:"+number+":"+bad.Digest.String() || string(r.Event.Raw) != string(bad.Raw) ||
			r.Event.Detail["event_id"] != number || len(heard) != 1 || heard[0].Kind != inbox.Refused || len(m.Effects()) != i+2 {
			t.Fatalf("%d: %v %v %+v", i, r.Event.Key, err, heard)
		}
	}

	heard = nil
	effects := len(m.Effects())
	hostile, unnumbered := e, e
	hostile.Key.EventID = "e1\n" + strings.Repeat("x", 300)
	unnumbered.Key.EventID = ""
	filed := event("e2", "2", inbox.Final, "SUCCEEDED", "5")
	filed.Kind = ports.EventUnreadable // It is not filed a second time.
	for i, lost := range []inbox.Event{hostile, unnumbered, filed} {
		if r, err := build(narrow(0)).Accept(t.Context(), lost); !errors.Is(err, inbox.ErrUnfiled) || !errors.Is(err, inbox.ErrInvalid) || r.State != "" {
			t.Fatal(r.State, err)
		}
		if len(heard) != i+1 || heard[i].Kind != inbox.Unfiled || heard[i].Subject != "digest:"+lost.Digest.String() || strings.Contains(heard[i].Source.Reference, "\n") || len(heard[i].Source.Reference) > 140 {
			t.Fatalf("%+v", heard)
		}
	}
	if !strings.HasPrefix(heard[0].Source.Reference, "\"e1") || heard[1].Source.Reference != "\"\"" || heard[2].Source.Reference != "\"e2\"" || len(m.Effects()) != effects {
		t.Fatalf("%+v", heard)
	}
}
