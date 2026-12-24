// Package localdocstore keeps sealed objects in one local directory for tests.
// It is no substitute for the managed object store, and nothing that ships may
// import it.
package localdocstore

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

const page = 2 // Small, so that every caller has to ask again.

// Store confines every file operation to an os.Root, so neither a name nor a
// symbolic link can lead outside the directory.
type Store struct {
	mu      sync.Mutex
	root    *os.Root
	largest int
}

// New needs an existing directory.
func New(directory string, largest int) (*Store, error) {
	if largest < 1 {
		return nil, ports.ErrInvalid
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	for _, area := range []docstore.Area{docstore.Quarantine, docstore.Clean} {
		if err = root.Mkdir(string(area), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, errors.Join(err, root.Close())
		}
	}
	return &Store{root: root, largest: largest}, nil
}

func (s *Store) Close() error { return s.root.Close() }

func (s *Store) enter(ctx context.Context, area docstore.Area, name string) (string, error) {
	s.mu.Lock()
	return string(area) + "/" + name, errors.Join(ctx.Err(), docstore.Check(area, name))
}

// Put replaces the file in one step.
func (s *Store) Put(ctx context.Context, area docstore.Area, name string, sealed []byte) error {
	path, err := s.enter(ctx, area, name)
	defer s.mu.Unlock()
	if err != nil {
		return err
	}
	if len(sealed) == 0 || len(sealed) > s.largest {
		return ports.ErrInvalid
	}
	const temp = "next"
	if err = s.root.WriteFile(temp, sealed, 0o600); err != nil {
		return err
	}
	return s.root.Rename(temp, path)
}

func (s *Store) Get(ctx context.Context, area docstore.Area, name string) ([]byte, error) {
	path, err := s.enter(ctx, area, name)
	defer s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out, err := s.root.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, docstore.ErrMissing
	}
	return out, err
}

func (s *Store) Delete(ctx context.Context, area docstore.Area, name string) error {
	path, err := s.enter(ctx, area, name)
	defer s.mu.Unlock()
	if err != nil {
		return err
	}
	if err = s.root.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Store) List(ctx context.Context, area docstore.Area, after string) ([]docstore.Entry, error) {
	_, err := s.enter(ctx, area, "a")
	defer s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	files, err := fs.ReadDir(s.root.FS(), string(area))
	if err != nil {
		return nil, err
	}
	var out []docstore.Entry
	for _, f := range files {
		// A file that somebody has removed meanwhile has no time.
		if info, err := f.Info(); err == nil && f.Name() > after {
			out = append(out, docstore.Entry{Name: f.Name(), At: info.ModTime()})
		}
	}
	slices.SortFunc(out, func(a, b docstore.Entry) int { return cmp.Compare(a.Name, b.Name) })
	return out[:min(len(out), page)], nil
}
