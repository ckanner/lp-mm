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
	ErrVaultKeys = errors.New("stored customer data needs its encryption keys")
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
	// Beside the vault of the wallet: the documents of its customers, and what is
	// recorded about payers and cases, have keys of their own, derived from the
	// same secrets and with the same versions.
	kyc, review *Vault
}

type vaultKey struct {
	aead   cipher.AEAD
	digest []byte
}

func NewVault(current VaultKey, older ...VaultKey) (*Vault, error) {
	return newVault("octoport-inbox/v1", current, older...)
}

// NewWalletVault protects the addresses and letters of the wallet customers.
// Its keys differ from those of the inbox even if both were given one secret.
// While the keys change, the next key may be here before it is the current one.
func NewWalletVault(current VaultKey, others ...VaultKey) (*Vault, error) {
	v, err := newVault("octoport-wallet/v1", current, others...)
	if err == nil {
		// The same secrets once more, so neither can fail.
		v.kyc, _ = newVault(documents, current, others...)
		v.review, _ = newVault("octoport-payout-review/v1", current, others...)
	}
	return v, err
}

func newVault(label string, current VaultKey, older ...VaultKey) (*Vault, error) {
	return buildVault(func(k VaultKey) vaultKey {
		derive := func(use string) []byte { return keyed([]byte(k.Secret.Reveal()), label, use) }
		return vaultKey{sealing(derive("encryption")), derive("digest")}
	}, current, older...)
}

func buildVault(derive func(VaultKey) vaultKey, current VaultKey, others ...VaultKey) (*Vault, error) {
	v := &Vault{current: current.Version, keys: make(map[int32]vaultKey)}
	for _, k := range append([]VaultKey{current}, others...) {
		if _, used := v.keys[k.Version]; used || k.Version < 1 || !k.Secret.UsableKey() {
			return nil, ErrVaultKeys
		}
		v.keys[k.Version] = derive(k)
	}
	return v, nil
}

func sealing(key []byte) cipher.AEAD {
	block, _ := aes.NewCipher(key) // Always 32 bytes.
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return aead
}

// documents names the keys for what a customer submits.
const documents = "octoport-kyc/v1"

// ReviewKeys open what a customer has submitted and seal what the staff write
// about it. They open nothing else of the wallet, and can compare nothing.
type ReviewKeys struct {
	ports.Redacted
	vault *Vault
}

// ReviewKey takes from a key of the wallet the part that the staff need. The
// way back does not exist.
func ReviewKey(k VaultKey) (VaultKey, error) {
	if k.Version < 1 || !k.Secret.UsableKey() {
		return VaultKey{}, ErrVaultKeys
	}
	return VaultKey{Version: k.Version, Secret: ports.NewSecret(string(keyed([]byte(k.Secret.Reveal()), documents, "encryption")))}, nil
}

// NewReviewKeys takes what ReviewKey has made of each key of the wallet.
func NewReviewKeys(current VaultKey, others ...VaultKey) (*ReviewKeys, error) {
	for _, k := range append([]VaultKey{current}, others...) {
		if len(k.Secret.Reveal()) != 32 {
			return nil, ErrVaultKeys
		}
	}
	v, err := buildVault(func(k VaultKey) vaultKey { return vaultKey{aead: sealing([]byte(k.Secret.Reveal()))} }, current, others...)
	if err != nil {
		return nil, err
	}
	return &ReviewKeys{vault: v}, nil
}

func keyed(key []byte, parts ...string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(ports.Canonical(parts...).Reveal()))
	return mac.Sum(nil)
}

func (v *Vault) versions() (out []int64) {
	for version := range v.keys {
		out = append(out, int64(version))
	}
	return out
}

func (v *Vault) usable() bool { return v != nil && v.keys[v.current].aead != nil }

const eventsTable, conflictsTable = "channel_webhook_events", "channel_webhook_conflicts"

// place is the row that a text belongs to. A conflict has the kind and the subject
// of the event whose number it carries, not what it says about itself.
type place struct {
	table, entity string
	key           inbox.Key
	kind, subject string
}

func (p place) column(name string) []byte {
	return []byte(ports.Canonical(p.table, name, p.entity, p.key.Provider, p.key.EventID, p.kind, p.subject).Reveal())
}

// close binds the text to its row and column, so that it cannot be moved and the
// row cannot be made to speak about something else.
func (v *Vault) close(at place, column string, text []byte) []byte {
	return v.seal(at.column(column), text)
}

func (v *Vault) open(at place, column string, version int32, text []byte) ([]byte, error) {
	return v.unseal(version, at.column(column), text)
}

// seal and unseal bind a text to the names in associated.
func (v *Vault) seal(associated, text []byte) []byte {
	return v.keys[v.current].aead.Seal(nil, nil, text, associated)
}

func (v *Vault) unseal(version int32, associated, text []byte) ([]byte, error) {
	k, err := v.key(version)
	if err != nil {
		return nil, err
	}
	out, err := k.aead.Open(nil, nil, text, associated)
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
