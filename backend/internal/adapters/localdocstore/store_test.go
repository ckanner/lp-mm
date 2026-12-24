package localdocstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
)

func start(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(dir, 16)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, dir
}

func TestContract(t *testing.T) {
	s, dir := start(t)
	porttest.Documents{Keeper: s, Largest: 16}.Run(t.Context(), t)
	// The same directory again.
	again, err := New(dir, 16)
	if err != nil || again.Close() != nil {
		t.Fatal(err)
	}
}

func TestStaysInside(t *testing.T) {
	s, dir := start(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "clean", "link")); err != nil {
		t.Fatal(err)
	}
	if raw, err := s.Get(t.Context(), docstore.Clean, "link"); err == nil || raw != nil {
		t.Fatal("followed a link")
	}
	if err := s.Put(t.Context(), docstore.Clean, "link", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(outside); err != nil || string(raw) != "secret" {
		t.Fatal("wrote through a link", err)
	}
	info, err := os.Lstat(filepath.Join(dir, "clean", "link"))
	if err != nil || info.Mode() != 0o600 {
		t.Fatal(info, err)
	}
}

func TestFailures(t *testing.T) {
	s, dir := start(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, read := s.Get(ctx, docstore.Clean, "a")
	_, listed := s.List(ctx, docstore.Clean, "")
	for _, err := range []error{read, listed, s.Put(ctx, docstore.Clean, "a", []byte("x")), s.Delete(ctx, docstore.Clean, "a")} {
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "next"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), docstore.Clean, "a", []byte("x")); err == nil {
		t.Error("wrote over a directory")
	}
	if err := os.Remove(filepath.Join(dir, "clean")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(t.Context(), docstore.Clean, ""); err == nil {
		t.Error("listed nothing")
	}
	if _, err := New(filepath.Join(dir, "none"), 1); err == nil {
		t.Error("created the directory")
	}
	if _, err := New(dir, 0); err != ports.ErrInvalid {
		t.Error(err)
	}
	closed := t.TempDir()
	if err := os.Chmod(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := New(closed, 1); err == nil {
		t.Error("nowhere to write")
	}
}
