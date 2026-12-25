//go:build linux && amd64 && !race

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// memory gives MiB from the status of this process. The highest that it ever had
// starts again with every call.
func memory(t *testing.T, name string) int {
	t.Helper()
	debug.FreeOSMemory()
	status, err := os.ReadFile("/proc/self/status")
	line := regexp.MustCompile("(?m)^" + name + `:\s+(\d+) kB$`).FindSubmatch(status)
	if err != nil || line == nil {
		t.Fatal(string(status), err)
	}
	if err := os.WriteFile("/proc/self/clear_refs", []byte("5"), 0); err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(string(line[1]))
	return n >> 10
}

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
	// What the other side of the pipe takes for a page: the document as it is stored and
	// as it was sent, the answer, and the marked picture of a page full of noise, which
	// is packed twice. The notes for operators quote it.
	before := memory(t, "VmRSS")
	dice := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // The same noise every time.
	noise := func(pix []byte, bits uint32) {
		for i := range pix {
			if pix[i] = byte(dice.Uint32() & bits); i%4 == 3 {
				pix[i] = 255
			}
		}
	}
	drawn := image.NewRGBA(image.Rect(0, 0, pageimage.Side, pageimage.Side))
	noise(drawn.Pix, 0xf8)
	var sent bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&sent, drawn); err != nil || sent.Len() < 9<<19 || sent.Len() > pageimage.MaxBody {
		t.Fatal(sent.Len(), err)
	}
	t.Logf("the document has %d bytes", sent.Len())
	// What it took to make the document is not a part of that.
	memory(t, "VmHWM")
	stored := bytes.Clone(sent.Bytes())
	p, err := c.Page(t.Context(), pageimage.PNG, sent.Bytes(), 1)
	if err != nil {
		t.Fatal(err)
	}
	noise(p.Image.Pix, 0xff)
	shown := pageimage.Mark(p.Image, "compliance-a", time.Now(), "op-12345678")
	t.Logf("the operations API takes %d MiB more for a page of %d bytes, which becomes %d bytes", memory(t, "VmHWM")-before, len(stored), len(shown))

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
