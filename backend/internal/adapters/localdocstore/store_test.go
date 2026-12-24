package localdocstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
)

func upload(id string, raw []byte) docstore.Upload {
	return docstore.Upload{DocumentID: id, KeyVersion: "k1", Ciphertext: raw, SHA256: hash(raw)}
}

func start(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(dir, 16, func() time.Time { return time.Unix(1, 999) })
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
	s, _ := start(t)
	porttest.Documents{Store: s, Quarantine: s, Upload: upload("D1", []byte("line\ncipher\x00text")[:16]), Oversized: upload("D2", bytes.Repeat([]byte{1}, 17))}.Run(t.Context(), t)
}

func TestNamesStayInside(t *testing.T) {
	s, dir := start(t)
	for _, id := range []string{"", "..", "../D1", "/etc/passwd", "a/b", `a\b`, "D1\x00", ".hidden", "D1.tmp", strings.Repeat("a", 65)} {
		if _, err := s.Put(t.Context(), upload(id, []byte("x"))); !errors.Is(err, docstore.ErrInvalid) {
			t.Error("stored", id, err)
		}
		if _, _, err := s.Inspect(t.Context(), id); !errors.Is(err, docstore.ErrInvalid) {
			t.Error("read", id, err)
		}
		if _, err := s.Resolve(t.Context(), id, docstore.Clean); !errors.Is(err, docstore.ErrInvalid) {
			t.Error("resolved", id, err)
		}
	}
	// Numbers that differ only in case may not share a file.
	for _, id := range []string{"Doc", "doc"} {
		if _, err := s.Put(t.Context(), upload(id, []byte(id))); err != nil {
			t.Fatal(err)
		}
	}
	if _, raw, err := s.Inspect(t.Context(), "Doc"); err != nil || string(raw) != "Doc" {
		t.Fatal(string(raw), err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		info, err := f.Info()
		if err != nil || info.Mode().Perm() != 0o600 || len(f.Name()) != 64 {
			t.Fatal(info, err)
		}
	}
	// A link planted in the directory cannot lead out of it.
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{name("D7"), name("D8") + ".tmp"} {
		if err := os.Symlink(outside, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"D7", "D8"} {
		if _, err := s.Put(t.Context(), upload(id, []byte("x"))); err == nil {
			t.Fatal("followed a link", id)
		}
	}
	if _, raw, err := s.Inspect(t.Context(), "D7"); err == nil || raw != nil {
		t.Fatal("followed a link")
	}
	if raw, err := os.ReadFile(outside); err != nil || string(raw) != "secret" {
		t.Fatal("wrote through a link", err)
	}
}

func TestSizeLimit(t *testing.T) {
	s, dir := start(t)
	if _, err := s.Put(t.Context(), upload("D1", bytes.Repeat([]byte{1}, 16))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(t.Context(), upload("D2", bytes.Repeat([]byte{1}, 17))); !errors.Is(err, docstore.ErrTooLarge) {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Fatal(files)
	}
}

func TestDamagedFile(t *testing.T) {
	s, dir := start(t)
	good, err := s.Put(t.Context(), upload("D1", []byte("cipher")))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name("D1"))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for label, bad := range map[string][]byte{
		"empty": nil, "flipped byte": append(raw[:len(raw)-1:len(raw)-1], 'x'), "truncated": raw[:len(raw)-1], "longer": append(raw[:len(raw):len(raw)], 'r'),
		"released by hand": bytes.Replace(raw, []byte("QUARANTINED"), []byte("OK"), 1), "other number": bytes.Replace(raw, []byte("D1"), []byte("D2"), 1),
	} {
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(t.Context(), "D1"); !errors.Is(err, docstore.ErrCorrupt) {
			t.Error(label, err)
		}
		if _, err := s.Put(t.Context(), upload("D1", []byte("cipher"))); !errors.Is(err, docstore.ErrCorrupt) {
			t.Error("replaced damaged evidence", label, err)
		}
		if _, err := s.Resolve(t.Context(), "D1", docstore.Clean); !errors.Is(err, docstore.ErrCorrupt) {
			t.Error(label, err)
		}
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if o, err := s.Resolve(t.Context(), "D1", docstore.Rejected); err != nil || o.Status != docstore.Rejected || o.StoredAt != good.StoredAt {
		t.Fatal(o, err)
	}
	if o, err := s.Resolve(t.Context(), "D1", docstore.Rejected); err != nil || o.Status != docstore.Rejected {
		t.Fatal("a repeated scan result", o, err)
	}
	if _, body, err := s.Open(t.Context(), "D1"); !errors.Is(err, docstore.ErrQuarantined) || body != nil {
		t.Fatal("opened a rejected document", err)
	}
}

func TestDiskFailures(t *testing.T) {
	s, dir := start(t)
	if err := os.MkdirAll(filepath.Join(dir, name("D1")+".tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(t.Context(), upload("D1", []byte("x"))); err == nil {
		t.Fatal("no temporary file")
	}
	if _, err := s.Stat(t.Context(), "D1"); !errors.Is(err, docstore.ErrMissing) {
		t.Fatal(err)
	}
	s.now = func() time.Time { // The target appears between the check and the rename.
		if err := os.MkdirAll(filepath.Join(dir, name("D2"), "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return time.Unix(1, 0)
	}
	if o, err := s.Put(t.Context(), upload("D2", []byte("x"))); err == nil || o != (docstore.Object{}) {
		t.Fatal("reported a document that is not there", o)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Put(ctx, upload("D3", []byte("x"))); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, "D3"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, "D3", docstore.Clean); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := New(filepath.Join(dir, "none"), 1, time.Now); err == nil {
		t.Fatal("created a directory")
	}
	for _, bad := range []func() (*Store, error){func() (*Store, error) { return New(dir, 0, time.Now) }, func() (*Store, error) { return New(dir, 1, nil) }} {
		if _, err := bad(); !errors.Is(err, docstore.ErrInvalid) {
			t.Fatal(err)
		}
	}
}
