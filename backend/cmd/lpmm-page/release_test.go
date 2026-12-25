//go:build linux && amd64 && !race

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// The operations API and this program, built and put together as a release has them.
func TestRelease(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "lpmm-page")
	build := exec.Command("go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", program, ".") //nolint:gosec // A place of its own.
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	compile := exec.Command(program, "-compile", "-code", filepath.Join(dir, "code")) //nolint:gosec // The program itself.
	compile.Env = []string{}
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	list := func() string {
		var out strings.Builder
		if err := fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || name == "SHA256SUMS" {
				return err
			}
			body, err := os.ReadFile(filepath.Join(dir, name))
			_, _ = fmt.Fprintf(&out, "%x  %s\n", sha256.Sum256(body), name)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(list()), 0o600); err != nil {
		t.Fatal(err)
	}
	c := pageimage.New(dir, 20)
	if err := c.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Page(t.Context(), pageimage.PDF, bytes.Repeat([]byte("%PDF-"), 99), 1); !errors.Is(err, pageimage.Damaged) {
		t.Error(err)
	}
	// Code for another processor, or that was changed together with its list.
	files, err := filepath.Glob(filepath.Join(dir, "code", "*", "*"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := errors.Join(os.Rename(files[0], filepath.Join(filepath.Dir(files[0]), "other")), os.Chmod(filepath.Dir(files[0]), 0o500)); err != nil { //nolint:gosec // It is read only in a release.
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(list()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(t.Context()); err == nil {
		t.Error("compiled on site")
	}
	_ = os.Chmod(filepath.Dir(files[0]), 0o700) //nolint:gosec // So that it can be removed.
}
