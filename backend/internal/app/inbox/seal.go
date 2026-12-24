package inbox

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// ErrUnconfigured means that the sealer, the handler or the store is missing.
// Nothing has been written.
var ErrUnconfigured = errors.New("the inbox needs a sealer from NewSealer, a handler and a store")

// ErrIncomparable means that a stored seal was made under a key version this
// process does not have. It says nothing about the content: configure the old
// key and try again. Nothing has been written.
var ErrIncomparable = errors.New("known content is sealed under an unavailable key version")

// SealKey is used for facts only, never for webhooks or anything else.
type SealKey struct {
	ports.Redacted
	Version int32        // Counts from 1.
	Secret  ports.Secret // At least 32 bytes.
}

// Seal is a keyed digest of one value, so that a leaked table does not allow an
// account number to be tried out. A store saves Sum with Reveal.
type Seal struct {
	Version int32
	Sum     ports.Secret
}

// Sealer seals under the current key. The older ones only compare. Once an old
// seal has matched, it is replaced by one under the current key.
type Sealer struct {
	current int32
	keys    map[int32]ports.Secret
}

func NewSealer(current SealKey, older ...SealKey) (*Sealer, error) {
	s := &Sealer{current: current.Version, keys: make(map[int32]ports.Secret)}
	for _, k := range append([]SealKey{current}, older...) {
		if _, used := s.keys[k.Version]; used || k.Version < 1 || !k.Secret.UsableKey() {
			return nil, ErrInvalid
		}
		s.keys[k.Version] = k.Secret
	}
	return s, nil
}

// usable is false for nil and for the zero Sealer, which have no key.
func (s *Sealer) usable() bool { return s != nil && s.keys[s.current] != (ports.Secret{}) }

// seal binds the value to its subject and name. The same account number under
// two subjects has two unrelated seals.
func seal(version int32, key ports.Secret, subject, name string, value ports.Secret) Seal {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	_, _ = mac.Write([]byte(ports.Canonical("octoport-fact/v1", subject, name, value.Reveal()).Reveal()))
	return Seal{version, ports.NewSecret(hex.EncodeToString(mac.Sum(nil)))}
}
