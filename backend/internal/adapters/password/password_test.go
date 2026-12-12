package password

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestTOTP(t *testing.T) {
	// RFC 6238 Appendix B, SHA-256, last six digits.
	seed := []byte("12345678901234567890123456789012")
	for at, want := range map[int64]string{59: "119246", 1111111109: "084774", 1111111111: "062674", 1234567890: "819424", 2000000000: "698825", 20000000000: "737706"} {
		if got := code(seed, at/30); got != want {
			t.Errorf("at %d got %s", at, got)
		}
	}
}
func TestPasswordAndFactor(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	seed := bytes.Repeat([]byte{3}, 32)
	for _, n := range []int{0, 33} {
		if _, err := New(key, n); err == nil {
			t.Fatal(n)
		}
	}
	for _, k := range [][]byte{nil, make([]byte, 32)} {
		if _, err := New(k, 1); err == nil {
			t.Fatal(len(k))
		}
	}
	v, err := New(key, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"短", "short                ", "123456789012\xff", string(bytes.Repeat([]byte{4}, 257))} {
		if _, err = v.Enroll("org", "alice", bad, seed); err == nil {
			t.Fatal("weak")
		}
	}
	const secret = "fake-password-test-only"
	if _, err = v.Enroll("org", "alice", secret, make([]byte, 32)); err == nil {
		t.Fatal("empty seed")
	}
	c, err := v.Enroll("org", "alice", secret, seed)
	if err != nil || !c.Valid() || bytes.Contains(c.Box, seed) || bytes.Contains(c.Hash, []byte(secret)) {
		t.Fatal("protection")
	}
	d, err := v.Enroll("org", "alice", secret, seed)
	if err != nil || bytes.Equal(c.Salt, d.Salt) || bytes.Equal(c.Hash, d.Hash) || bytes.Equal(c.Box, d.Box) {
		t.Fatal("randomness")
	}
	otp := code(seed, 77)
	for _, tc := range []struct {
		org, user, pass, otp string
		c                    identity.Credential
		step, want           int64
	}{
		{"org", "alice", secret, otp, c, 77, 77}, {"org", "alice", secret, otp, c, 78, 77},
		{"org", "alice", secret, otp, c, 79, 0}, {"org", "alice", secret, otp, c, 76, 0},
		{"org", "bob", secret, otp, c, 77, 0}, {"other", "alice", secret, otp, c, 77, 0},
		{"org", "alice", secret, "ignored", c, 77, 0}, {"org", "alice", "invalid", otp, c, 77, 0},
		{"org", "alice", secret, otp, identity.Credential{}, 77, 0},
	} {
		got, err := v.Verify(tc.org, tc.user, tc.pass, tc.otp, tc.c, tc.step)
		if err != nil || got != tc.want {
			t.Fatalf("step %d want %d got %d", tc.step, tc.want, got)
		}
	}
	v.active <- struct{}{}
	if _, err = v.Enroll("org", "alice", secret, seed); !errors.Is(err, identity.ErrLimited) {
		t.Fatal(err)
	}
	if _, err = v.Verify("org", "alice", secret, otp, c, 77); !errors.Is(err, identity.ErrLimited) {
		t.Fatal(err)
	}
}
