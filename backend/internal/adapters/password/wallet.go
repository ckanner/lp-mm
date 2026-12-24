package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"golang.org/x/crypto/argon2"
)

// OWASP's Argon2id minimum. More memory does not fit beside the attachments in
// the memory of the wallet API. A change of these numbers has to keep accepting
// credentials made with the old ones.
const walletMemory, walletRounds, walletLanes = 19 * 1024, 2, 1

// Hasher serves the customers of the wallet. It shares neither keys nor slots
// with the Vault of the institutions.
type Hasher struct {
	places, slots chan struct{}
	patience      time.Duration
}

// NewHasher runs so many hashes at once and lets so many more wait. Whoever
// finds no place, or waits longer than patience, is told that nothing happened.
func NewHasher(running, waiting int, patience time.Duration) *Hasher {
	return &Hasher{places: make(chan struct{}, running+waiting), slots: make(chan struct{}, running), patience: patience}
}

func (h *Hasher) derive(ctx context.Context, password ports.Secret, salt []byte) ([]byte, error) {
	select {
	case h.places <- struct{}{}:
		defer func() { <-h.places }()
	default:
		return nil, walletauth.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, h.patience)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
		return argon2.IDKey([]byte(password.Reveal()), salt, walletRounds, walletMemory, walletLanes, 32), nil
	case <-ctx.Done():
		return nil, walletauth.ErrUnavailable
	}
}

func (h *Hasher) Hash(ctx context.Context, password ports.Secret) (walletauth.Credential, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	hash, err := h.derive(ctx, password, salt)
	if err != nil {
		return walletauth.Credential{}, err
	}
	return walletauth.Credential{Salt: salt, Hash: hash, MemoryKiB: walletMemory, Iterations: walletRounds, Parallelism: walletLanes}, nil
}

// Verify does the same work for a credential that is missing or unusable.
func (h *Hasher) Verify(ctx context.Context, password ports.Secret, c walletauth.Credential) (bool, error) {
	usable := len(c.Salt) == 16 && len(c.Hash) == 32 && c.MemoryKiB == walletMemory && c.Iterations == walletRounds && c.Parallelism == walletLanes
	if !usable {
		c = walletauth.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32)}
	}
	hash, err := h.derive(ctx, password, c.Salt)
	if err != nil {
		return false, err
	}
	defer clear(hash)
	return subtle.ConstantTimeCompare(hash, c.Hash) == 1 && usable, nil
}
