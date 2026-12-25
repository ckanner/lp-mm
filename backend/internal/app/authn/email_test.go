package authn

import (
	"bytes"
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestEmailDigest(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	first, err := EmailDigest(secret, "Person@Example.test")
	if err != nil || len(first) != 32 {
		t.Fatal(first, err)
	}
	if same, err := EmailDigest(secret, "pERSON@example.TEST"); err != nil || !bytes.Equal(first, same) {
		t.Fatal("letter case names another mailbox", err)
	}
	if other, err := EmailDigest(secret, "person2@example.test"); err != nil || bytes.Equal(first, other) {
		t.Fatal("two mailboxes share a digest", err)
	}
	if other, err := EmailDigest(bytes.Repeat([]byte{8}, 32), "Person@Example.test"); err != nil || bytes.Equal(first, other) {
		t.Fatal("the digest ignores its key", err)
	}
	for _, bad := range []string{"", "person", "@example.test", "person@", " person@example.test", "person@example.test\n", "pérson@example.test"} {
		if _, err := EmailDigest(secret, bad); !errors.Is(err, identity.ErrInvalid) {
			t.Fatal("accepted", bad)
		}
	}
	if _, err := EmailDigest(secret[:31], "person@example.test"); !errors.Is(err, identity.ErrInvalid) {
		t.Fatal("accepted a short key")
	}
}

func TestMaskEmail(t *testing.T) {
	for address, want := range map[string]string{
		"Person@Example.test": "p***@example.test", "ab@example.test": "a***@example.test", "pe@example.test": "p***@example.test",
		"a@example.test": "***@example.test", "+tag@example.test": "+***@example.test", "a.b+c@sub.example.test": "a***@sub.example.test",
	} {
		if got := MaskEmail(address); got != want {
			t.Error(address, got)
		}
	}
}
