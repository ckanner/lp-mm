// Package docstore keeps encrypted identity documents. It sees ciphertext and
// a key version only. Encryption, ownership and audit belong to the caller.
package docstore

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

var (
	ErrInvalid     = errors.New("invalid document request")
	ErrTooLarge    = errors.New("document exceeds the size limit")
	ErrDigest      = errors.New("document digest mismatch")
	ErrConflict    = errors.New("document number already used or already decided")
	ErrMissing     = errors.New("no such document")
	ErrQuarantined = errors.New("document has not passed the scan")
	ErrCorrupt     = errors.New("stored document is damaged")
)

type Status string

const (
	Quarantined Status = "QUARANTINED"
	Clean       Status = "CLEAN"
	Rejected    Status = "REJECTED"
)

// Store serves application code. Every new document starts in quarantine and
// Open refuses it until the scan has passed.
type Store interface {
	Put(context.Context, Upload) (Object, error)
	Stat(ctx context.Context, documentID string) (Object, error)
	Open(ctx context.Context, documentID string) (Object, []byte, error)
}

// Quarantine is held by the scanner alone.
type Quarantine interface {
	Inspect(ctx context.Context, documentID string) (Object, []byte, error)
	Resolve(ctx context.Context, documentID string, to Status) (Object, error)
}

// Upload binds the ciphertext to the lower-case hex SHA-256 the caller
// computed over the same bytes.
type Upload struct {
	DocumentID, SHA256, KeyVersion string
	Ciphertext                     []byte
}

func (u Upload) Valid() bool {
	return orders.ValidID(u.DocumentID) && orders.ValidID(u.KeyVersion) && len(u.Ciphertext) > 0
}

// Object describes the stored ciphertext, not the plain document.
type Object struct {
	DocumentID, SHA256, KeyVersion string
	Size                           int64
	Status                         Status
	StoredAt                       time.Time
}
