package passhash

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestHasher(t *testing.T) {
	h, ctx := NewHasher(1, 0, time.Second), t.Context()
	right, wrong := ports.NewSecret("correct horse battery"), ports.NewSecret("wrong horse battery")
	c, err := h.Hash(ctx, right)
	if err != nil || len(c.Salt) != 16 || len(c.Hash) != 32 || c.MemoryKiB != 19456 || c.Iterations != 2 || c.Parallelism != 1 {
		t.Fatal(err)
	}
	if again, err := h.Hash(ctx, right); err != nil || bytes.Equal(again.Salt, c.Salt) || bytes.Equal(again.Hash, c.Hash) {
		t.Fatal("the salt repeats", err)
	}
	check := func(name string, p ports.Secret, c walletauth.Credential, want bool) {
		t.Helper()
		if ok, err := h.Verify(ctx, p, c); err != nil || ok != want {
			t.Error(name, ok, err)
		}
	}
	check("right", right, c, true)
	check("wrong", wrong, c, false)
	check("missing", right, walletauth.Credential{}, false)
	for name, change := range map[string]func(*walletauth.Credential){
		"salt": func(c *walletauth.Credential) { c.Salt = nil }, "hash": func(c *walletauth.Credential) { c.Hash = nil },
		"memory": func(c *walletauth.Credential) { c.MemoryKiB = 1 << 20 }, "rounds": func(c *walletauth.Credential) { c.Iterations = 1 }, "lanes": func(c *walletauth.Credential) { c.Parallelism = 4 },
	} {
		bad := c
		change(&bad)
		check(name, right, bad, false)
	}
	// The placeholder of a missing credential is no password either.
	hash, err := h.derive(ctx, right, make([]byte, 16))
	if err != nil || bytes.Equal(hash, make([]byte, 32)) {
		t.Fatal(err)
	}
}

// One hash runs, one waits, and the third one is refused at once.
func TestHasherLimits(t *testing.T) {
	h := NewHasher(1, 1, 50*time.Millisecond)
	h.places <- struct{}{}
	h.slots <- struct{}{}
	started := time.Now()
	if _, err := h.Hash(t.Context(), ports.NewSecret("p")); err != walletauth.ErrUnavailable || time.Since(started) < 50*time.Millisecond {
		t.Fatal("did not wait", err)
	}
	h.places <- struct{}{}
	h.patience = 5 * time.Second
	started = time.Now()
	if _, err := h.Verify(t.Context(), ports.NewSecret("p"), walletauth.Credential{}); err != walletauth.ErrUnavailable || time.Since(started) > 2*time.Second {
		t.Fatal("a place too many", err, time.Since(started))
	}
	<-h.places
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Hash(ctx, ports.NewSecret("p")); err != walletauth.ErrUnavailable {
		t.Fatal("waited for nobody", err)
	}
	<-h.slots
	if _, err := h.Hash(t.Context(), ports.NewSecret("p")); err != nil || len(h.slots) != 0 || len(h.places) != 1 {
		t.Fatal("a place was lost", err)
	}
}
