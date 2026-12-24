package inbox_test

import (
	"context"
	"errors"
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
	return inbox.Record{State: inbox.Received}, &inbox.Incomparable{Subject: "payout:P1", Missing: []int32{7}}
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
	build := func(store inbox.Store[memTx], s *inbox.Sealer) *inbox.Service[memTx] {
		return must(inbox.New(store, must(inbox.NewMerger(s, func(ctx context.Context, tx memTx, c inbox.Change) (string, error) {
			reference, _ := post(ctx, tx, c)
			return reference, failure
		}, func(_ context.Context, i inbox.Incident) { heard = append(heard, i) }))))
	}
	e := event("e1", "1", inbox.Open, "ACCEPTED", "0")
	e.Content = map[string]ports.Secret{"target": ports.NewSecret("secret-text"), "network": ports.NewSecret("ERC20")}
	if _, err := build(m, sealer(1)).Accept(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	want()

	next := event("e2", "2", inbox.Final, "SUCCEEDED", "5")
	next.Content = e.Content
	from := inbox.Source{Channel: inbox.Webhook, Reference: "e2"}
	missing := inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:P1", Source: from, Missing: []int32{1}}
	without := build(m, sealer(2))
	var named *inbox.Incomparable
	r, err := without.Accept(t.Context(), next)
	if !errors.As(err, &named) || named.Subject != "payout:P1" || strings.Contains(err.Error(), "secret-text") || r.State != inbox.Received {
		t.Fatal(r.State, err)
	}
	want(missing)
	for range 4 { // More often than the limit.
		now = now.Add(time.Second)
		if n, err := without.Resume(t.Context(), 10); n != 0 || !errors.Is(err, inbox.ErrIncomparable) {
			t.Fatal(n, err)
		}
		want(missing)
	}
	now = now.Add(time.Second)
	if n, err := build(m, sealer(2, 1)).Resume(t.Context(), 10); n != 1 || err != nil || len(m.Effects()) != 2 {
		t.Fatal("the key is back", n, err, m.Effects())
	}
	want()

	// The other channels keep no event, so the alarm is all that is left of them.
	err = m.Within(t.Context(), func(ctx context.Context, tx memTx) error {
		_, err := build(m, sealer(3)).Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, next.Evidence)
		return err
	})
	if !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:P1", Source: inbox.Source{Channel: inbox.Query}, Missing: []int32{2}})

	failure = broken
	last := event("e3", "3", inbox.Open, "ACCEPTED", "0")
	last.Fact.Subject = "payout:P3"
	s := build(m, sealer(2))
	if r, err := s.Accept(t.Context(), last); !errors.Is(err, broken) || r.State != inbox.Received {
		t.Fatal(r.State, err)
	}
	want()
	if r, err := s.Accept(t.Context(), last); !errors.Is(err, broken) || r.State != inbox.Suspended {
		t.Fatal(r.State, err)
	}
	want(inbox.Incident{Kind: inbox.NeedsPerson, Subject: "payout:P3", Source: inbox.Source{Channel: inbox.Webhook, Reference: "e3"}})
	// The provider may stop sending it, and nobody is told twice.
	if r, err := s.Accept(t.Context(), last); err != nil || r.State != inbox.Suspended {
		t.Fatal(r.State, err)
	}
	want()

	if _, err := build(closed{m}, sealer(2)).Accept(t.Context(), event("e4", "4", inbox.Open, "ACCEPTED", "0")); !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:P1", Source: inbox.Source{Channel: inbox.Webhook, Reference: "e4"}, Missing: []int32{7}})

	// The number is known, but not whether the content is the same.
	unknown := answers{m, func(inbox.Event) (inbox.Record, error) {
		return inbox.Record{}, &inbox.Incomparable{Subject: "payout:P1", Missing: []int32{6, 7}}
	}}
	if _, err := build(unknown, sealer(2)).Accept(t.Context(), next); !errors.Is(err, inbox.ErrIncomparable) {
		t.Fatal(err)
	}
	want(inbox.Incident{Kind: inbox.KeyMissing, Subject: "payout:P1", Source: from, Missing: []int32{6, 7}})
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
