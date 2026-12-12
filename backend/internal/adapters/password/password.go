// Package password keeps costly verification outside the transaction that
// decides whether a login is still valid. Never log or persist an Attempt.
package password

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"golang.org/x/crypto/argon2"
)

type Vault struct {
	box    cipher.AEAD
	active chan struct{}
}

// Exactly one 256-bit wrapping key per credential store. Enrollment and
// rotation are explicit. No default secret or plaintext fallback.
func New(key []byte, concurrency int) (*Vault, error) {
	if len(key) != 32 || subtle.ConstantTimeCompare(key, make([]byte, 32)) == 1 || concurrency < 1 || concurrency > 32 {
		return nil, identity.ErrInvalid
	}
	block, _ := aes.NewCipher(key)
	box, _ := cipher.NewGCMWithRandomNonce(block)
	return &Vault{box: box, active: make(chan struct{}, concurrency)}, nil
}

func associated(org, user string) []byte { return []byte("lpmm/totp/1|" + org + "|" + user) }

func (v *Vault) derive(password string, salt []byte) ([]byte, error) {
	select {
	case v.active <- struct{}{}:
		defer func() { <-v.active }()
		return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32), nil
	default:
		return nil, identity.ErrLimited
	}
}

// Enroll receives the seed through a separate protected enrollment channel.
func (v *Vault) Enroll(org, user, password string, seed []byte) (identity.Credential, error) {
	if !identity.ValidID(org) || !identity.ValidID(user) || len(password) > 256 || !utf8.ValidString(password) || utf8.RuneCountInString(strings.TrimSpace(password)) < 12 ||
		len(seed) != 32 || subtle.ConstantTimeCompare(seed, make([]byte, 32)) == 1 {
		return identity.Credential{}, identity.ErrInvalid
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash, err := v.derive(password, salt)
	if err != nil {
		return identity.Credential{}, err
	}
	return identity.Credential{Salt: salt, Hash: hash, Box: v.box.Seal(nil, nil, seed, associated(org, user))}, nil
}

// Verify returns the matching RFC 6238 time step (or zero for a rejection).
// Recheck the window and consume the step under the account lock. Always
// compute a password hash, even for a missing account or damaged credential.
func (v *Vault) Verify(org, user, password, otp string, c identity.Credential, step int64) (int64, error) {
	if !c.Valid() {
		c = identity.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), Box: make([]byte, 60)}
	}
	hash, err := v.derive(password, c.Salt)
	if err != nil {
		return 0, err
	}
	defer clear(hash)
	seed, err := v.box.Open(nil, nil, c.Box, associated(org, user))
	if err != nil {
		seed = make([]byte, 32)
	}
	defer clear(seed)
	previous := subtle.ConstantTimeCompare([]byte(otp), []byte(code(seed, step-1)))
	current := subtle.ConstantTimeCompare([]byte(otp), []byte(code(seed, step)))
	if subtle.ConstantTimeCompare(hash, c.Hash) != 1 || err != nil || previous|current == 0 {
		return 0, nil
	}
	return step - 1 + int64(current), nil
}

func code(seed []byte, step int64) string {
	mac := hmac.New(sha256.New, seed)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	digest := mac.Sum(nil)
	pos := digest[len(digest)-1] & 0x0f
	value := binary.BigEndian.Uint32(digest[pos:]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1000000)
}
