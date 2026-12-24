package inbox_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestSealerKeys(t *testing.T) {
	good := sealKey("a")
	short, zero, unnamed := sealKey("b"), sealKey("b"), sealKey("b")
	short.Secret, zero.Secret, unnamed.Version = ports.NewSecret(strings.Repeat("b", 31)), ports.NewSecret(strings.Repeat("\x00", 32)), ""
	for name, bad := range map[string]inbox.SealKey{"empty": {}, "short": short, "zero": zero, "unnamed": unnamed} {
		if s, err := inbox.NewSealer(bad); s != nil || !errors.Is(err, inbox.ErrInvalid) {
			t.Error("accepted as current", name)
		}
		if s, err := inbox.NewSealer(good, bad); s != nil || !errors.Is(err, inbox.ErrInvalid) {
			t.Error("accepted as older", name)
		}
	}
	if _, err := inbox.NewSealer(good, sealKey("b"), good); !errors.Is(err, inbox.ErrInvalid) {
		t.Error("one version for two keys")
	}
	raw := must(json.Marshal(good))
	if out := fmt.Sprintf("%v %+v %#v %s", good, good, good, raw); strings.Contains(out, "aaaa") {
		t.Fatal(out)
	}
}

func deposit(amount string) inbox.Evidence {
	return moved(func(x *ports.Transfer) { x.Amount = dec(amount) })
}

// A seal depends on the key, the subject and the name of the value, and nothing
// prints it.
func TestSealsAreBoundAndHidden(t *testing.T) {
	seal := func(s *inbox.Sealer, subject, name, value string) inbox.Seal {
		e := inbox.Evidence{Fact: inbox.Fact{Subject: subject, Stage: inbox.Open}, Content: map[string]ports.Secret{name: ports.NewSecret(value)}}
		return must(s.Merge(inbox.Fact{}, e)).After.Content[name]
	}
	base := seal(sealer("a"), "account:sim:V1", "holder", "ADA")
	if base != seal(sealer("a"), "account:sim:V1", "holder", "ADA") || base.Version != "a" || len(base.Sum.Reveal()) != 64 {
		t.Fatal("the seal is not reproducible")
	}
	for name, other := range map[string]inbox.Seal{
		"key": seal(sealer("b"), "account:sim:V1", "holder", "ADA"), "subject": seal(sealer("a"), "account:sim:V2", "holder", "ADA"),
		"name": seal(sealer("a"), "account:sim:V1", "bank", "ADA"), "value": seal(sealer("a"), "account:sim:V1", "holder", "BOB"),
	} {
		if other.Sum == base.Sum {
			t.Error("not bound to the", name)
		}
	}
	r := record(t)
	r.apply(deposit("100"))
	f := r.known(deposit("100").Fact.Subject)
	out := fmt.Sprintf("%v %+v %#v %s", f, f, f, must(json.Marshal(f)))
	for name, s := range f.Content {
		if strings.Contains(out, s.Sum.Reveal()) {
			t.Error("printed the seal of", name)
		}
	}
}

// After a key change, old seals are compared under their own key. Without that
// key the answer is "cannot tell", which is neither a match nor a contradiction.
func TestKeyRotation(t *testing.T) {
	r := record(t)
	r.sealer = sealer("a")
	r.apply(deposit("100"))
	subject := deposit("100").Fact.Subject
	before := r.known(subject)

	r.sealer = sealer("b")
	if out, err := r.try(inbox.Query, deposit("100")); !errors.Is(err, inbox.ErrIncomparable) || out != (inbox.Result{}) || len(r.changes) != 1 || !r.known(subject).Equal(before) {
		t.Fatal("compared without the key", out, err)
	}
	if _, err := r.try(inbox.Query, deposit("1000")); !errors.Is(err, inbox.ErrIncomparable) || len(r.changes) != 1 {
		t.Fatal("contradicted without the key", err)
	}

	r.sealer = sealer("b", "a")
	if out := r.apply(deposit("1000")); out.Disposition != inbox.Divergent || !r.known(subject).Equal(before) {
		t.Fatal("the old key does not compare", out)
	}
	if out := r.apply(deposit("100")); out.Disposition != inbox.Unchanged || len(r.changes) != 2 {
		t.Fatal(out)
	}
	for name, s := range r.known(subject).Content {
		if s.Version != "b" {
			t.Error("not sealed again", name)
		}
	}
	r.sealer = sealer("b") // The old key can go now.
	if out := r.apply(deposit("100")); out.Disposition != inbox.Unchanged {
		t.Fatal(out)
	}
	if out := r.apply(deposit("1000")); out.Disposition != inbox.Divergent {
		t.Fatal(out)
	}
}

// One value differs under a known key and another one cannot be compared. The
// proven contradiction counts.
func TestContradictionBeforeMissingKey(t *testing.T) {
	one := inbox.Evidence{Fact: inbox.Fact{Subject: "s", Stage: inbox.Open, Outcome: "X"}, Content: map[string]ports.Secret{"a": ports.NewSecret("1")}}
	two := one
	two.Content = map[string]ports.Secret{"b": ports.NewSecret("1")}
	known := must(sealer("k").Merge(inbox.Fact{}, one)).After
	known = must(sealer("n").Merge(known, two)).After
	both := one
	both.Content = map[string]ports.Secret{"a": ports.NewSecret("1"), "b": ports.NewSecret("2")}
	if got, err := sealer("n").Merge(known, both); err != nil || got.Disposition != inbox.Divergent || len(got.Differs) != 1 || got.Differs[0] != "b" {
		t.Fatal(got.Disposition, got.Differs, err)
	}
}
