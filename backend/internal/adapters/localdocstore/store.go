// Package localdocstore keeps ciphertext in one local directory for
// development. It is no substitute for the managed object store.
package localdocstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// Store confines every file operation to an os.Root, so neither a name nor a
// symbolic link can lead outside the directory.
type Store struct {
	mu    sync.Mutex
	root  *os.Root
	limit int
	now   func() time.Time
}

// New needs an existing directory. Limit bounds the ciphertext, so allow for
// the encryption overhead on top of the largest accepted document.
func New(directory string, limit int, now func() time.Time) (*Store, error) {
	if limit < 1 || now == nil {
		return nil, docstore.ErrInvalid
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	return &Store{root: root, limit: limit, now: now}, nil
}

func (s *Store) Close() error { return s.root.Close() }

func hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Put stores a new document in quarantine. Repeating it returns the original
// with its current status.
func (s *Store) Put(ctx context.Context, in docstore.Upload) (docstore.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return docstore.Object{}, err
	}
	if !in.Valid() {
		return docstore.Object{}, docstore.ErrInvalid
	}
	if len(in.Ciphertext) > s.limit {
		return docstore.Object{}, docstore.ErrTooLarge
	}
	if hash(in.Ciphertext) != in.SHA256 {
		return docstore.Object{}, docstore.ErrDigest
	}
	old, _, err := s.read(in.DocumentID)
	if err == nil {
		if old.SHA256 != in.SHA256 || old.KeyVersion != in.KeyVersion {
			return docstore.Object{}, docstore.ErrConflict
		}
		return old, nil
	}
	if !errors.Is(err, docstore.ErrMissing) {
		return docstore.Object{}, err
	}
	return s.write(docstore.Object{DocumentID: in.DocumentID, SHA256: in.SHA256, KeyVersion: in.KeyVersion, Size: int64(len(in.Ciphertext)),
		Status: docstore.Quarantined, StoredAt: s.now().UTC().Truncate(time.Microsecond)}, in.Ciphertext)
}

func (s *Store) Stat(ctx context.Context, id string) (docstore.Object, error) {
	o, _, err := s.Inspect(ctx, id)
	return o, err
}

// Open returns a document only after the scan has passed.
func (s *Store) Open(ctx context.Context, id string) (docstore.Object, []byte, error) {
	o, raw, err := s.Inspect(ctx, id)
	if err == nil && o.Status != docstore.Clean {
		return o, nil, docstore.ErrQuarantined
	}
	return o, raw, err
}

// Inspect reads a document whatever its status. Only the scanner may hold the
// interface that offers it.
func (s *Store) Inspect(ctx context.Context, id string) (docstore.Object, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return docstore.Object{}, nil, err
	}
	return s.read(id)
}

// Resolve decides a quarantined document once.
func (s *Store) Resolve(ctx context.Context, id string, to docstore.Status) (docstore.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return docstore.Object{}, err
	}
	if to != docstore.Clean && to != docstore.Rejected {
		return docstore.Object{}, docstore.ErrInvalid
	}
	o, raw, err := s.read(id)
	if err != nil || o.Status == to {
		return o, err
	}
	if o.Status != docstore.Quarantined {
		return docstore.Object{}, docstore.ErrConflict
	}
	o.Status = to
	return s.write(o, raw)
}

// The file name is a digest: it contains no separator, and two numbers that
// differ only in letter case stay apart on a case-insensitive disk.
func name(id string) string { return hash([]byte(id)) }

// Each file is one JSON line followed by the ciphertext, so that the status
// and the bytes it describes change together.
func (s *Store) read(id string) (docstore.Object, []byte, error) {
	if !orders.ValidID(id) {
		return docstore.Object{}, nil, docstore.ErrInvalid
	}
	raw, err := s.root.ReadFile(name(id))
	if errors.Is(err, fs.ErrNotExist) {
		return docstore.Object{}, nil, docstore.ErrMissing
	}
	if err != nil {
		return docstore.Object{}, nil, err
	}
	head, body, _ := bytes.Cut(raw, []byte("\n"))
	var o docstore.Object
	if json.Unmarshal(head, &o) != nil || o.DocumentID != id || o.Size != int64(len(body)) || o.SHA256 != hash(body) ||
		o.Status != docstore.Quarantined && o.Status != docstore.Clean && o.Status != docstore.Rejected {
		return docstore.Object{}, nil, docstore.ErrCorrupt
	}
	return o, body, nil
}

// write replaces the file in one step. A crash leaves the old version or a
// stray temporary file, which the next write reuses.
func (s *Store) write(o docstore.Object, body []byte) (docstore.Object, error) {
	head, _ := json.Marshal(o)
	target := name(o.DocumentID)
	temp := target + ".tmp"
	f, err := s.root.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return docstore.Object{}, err
	}
	_, err = f.Write(append(append(head, '\n'), body...))
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = s.root.Rename(temp, target)
	}
	if err != nil {
		return docstore.Object{}, err
	}
	return o, nil
}
