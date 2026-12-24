package postgres

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	// ErrVaultKeys means that a key is missing, short, all zero or named twice.
	// The process must not start without them.
	ErrVaultKeys = errors.New("the inbox needs its encryption keys")
	// errTampered does not say which part did not fit, and never quotes any.
	errTampered = errors.New("stored evidence does not open under its own key")
)

// VaultKey protects channel evidence at rest. It is not a key of a webhook, nor
// the one that seals facts.
type VaultKey struct {
	ports.Redacted
	Version int32        // Counts from 1.
	Secret  ports.Secret // At least 32 bytes.
}

// Vault encrypts what providers sent and digests it for comparison. It writes
// under the current key and reads under the older ones as well.
type Vault struct {
	ports.Redacted
	current int32
	keys    map[int32]vaultKey
}

type vaultKey struct {
	aead   cipher.AEAD
	digest []byte
}

func NewVault(current VaultKey, older ...VaultKey) (*Vault, error) {
	v := &Vault{current: current.Version, keys: make(map[int32]vaultKey)}
	for _, k := range append([]VaultKey{current}, older...) {
		if _, used := v.keys[k.Version]; used || k.Version < 1 || !k.Secret.UsableKey() {
			return nil, ErrVaultKeys
		}
		derive := func(use string) []byte { return keyed([]byte(k.Secret.Reveal()), "octoport-inbox/v1", use) }
		block, _ := aes.NewCipher(derive("encryption")) // 32 bytes always fit.
		aead, _ := cipher.NewGCMWithRandomNonce(block)
		v.keys[k.Version] = vaultKey{aead, derive("digest")}
	}
	return v, nil
}

func keyed(key []byte, parts ...string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(ports.Canonical(parts...).Reveal()))
	return mac.Sum(nil)
}

func (v *Vault) usable() bool { return v != nil && v.keys[v.current].aead != nil }

// close binds the text to its event and column, so that it cannot be moved.
func (v *Vault) close(key inbox.Key, column string, text []byte) []byte {
	return v.keys[v.current].aead.Seal(nil, nil, text, []byte(ports.Canonical(column, key.Provider, key.EventID).Reveal()))
}

func (v *Vault) open(key inbox.Key, column string, version int32, text []byte) ([]byte, error) {
	k, err := v.key(version)
	if err != nil {
		return nil, err
	}
	out, err := k.aead.Open(nil, nil, text, []byte(ports.Canonical(column, key.Provider, key.EventID).Reveal()))
	if err != nil {
		return nil, errTampered
	}
	return out, nil
}

func (v *Vault) sum(key inbox.Key, version int32, content ports.Digest) ([]byte, error) {
	k, err := v.key(version)
	if err != nil {
		return nil, err
	}
	return keyed(k.digest, key.Provider, key.EventID, content.String()), nil
}

func (v *Vault) key(version int32) (vaultKey, error) {
	k, ok := v.keys[version]
	if !ok {
		return k, &inbox.Incomparable{Missing: []int32{version}}
	}
	return k, nil
}
