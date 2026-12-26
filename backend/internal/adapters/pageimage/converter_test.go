package pageimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == program {
		os.Exit(actor(os.Stdin))
	}
	os.Exit(m.Run())
}

// actor plays the other process. The document says what it does.
func actor(in io.Reader) int {
	body, _ := io.ReadAll(in)
	what, rest, _ := strings.Cut(string(body), " ")
	switch what {
	case "call":
		want := append([]string{"-code", filepath.Join(filepath.Dir(os.Args[0]), "code")}, strings.Fields(rest)...)
		if !slices.Equal(os.Args[1:], want) || !slices.Equal(os.Environ(), []string{"GOMAXPROCS=2", "GOMEMLIMIT=64MiB", "GOTRACEBACK=none"}) {
			fmt.Fprintln(os.Stderr, os.Args, os.Environ())
			return 5
		}
		fmt.Printf("{\"Width\":1,\"Height\":2,\"Pages\":7}\nabcdef")
	case "say":
		fmt.Print(rest)
	case "flood":
		for {
			if _, err := os.Stdout.Write(make([]byte, 1<<20)); err != nil {
				return 0
			}
		}
	case "sleep":
		time.Sleep(20 * time.Second)
	case "die":
		_ = syscall.Kill(os.Getpid(), syscall.SIGSYS)
		time.Sleep(time.Minute)
	case "%PDF-1.4\n1": // The page of the check.
		code := filepath.Join(filepath.Dir(os.Args[0]), "code")
		if _, err := os.Stat(filepath.Join(code, "compiles")); err == nil {
			_ = os.WriteFile(filepath.Join(code, "more"), nil, 0o600)
		}
		look, _ := os.ReadFile(filepath.Join(code, "page"))
		_, _ = os.Stdout.Write(look)
	default:
		fmt.Fprintln(os.Stderr, "lpmm-page: no idea")
		return 1
	}
	return 0
}

// stage is a directory as a release has it, with the actor in it. More are empty
// files of the release.
func stage(t *testing.T, look string, more ...string) *Converter {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err = errors.Join(err, os.Symlink(self, filepath.Join(dir, program)), os.Mkdir(filepath.Join(dir, "code"), 0o700), os.WriteFile(filepath.Join(dir, "code", "page"), []byte(look), 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, name := range more {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var list strings.Builder
	for _, name := range append(more, "code/page", program) {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&list, "%x  %s\n", sha256.Sum256(body), name)
	}
	if err := os.WriteFile(filepath.Join(dir, listed), []byte(list.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(dir, 7)
}

func TestPage(t *testing.T) {
	c := stage(t, "")
	p, err := c.Page(t.Context(), PNG, []byte("call -type image/png -page 3 -pages 7"), 3)
	if err != nil || p.Pages != 7 || !p.Plain || p.Image.Rect.Dx() != 1 || p.Image.Rect.Dy() != 2 || !bytes.Equal(p.Image.Pix, []byte("abc\xffdef\xff")) {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPageRefused(t *testing.T) {
	c := stage(t, "")
	good := "\nabcdef"
	for body, want := range map[string]Reason{
		"die": Stopped, "other": Stopped, "flood": Stopped, "say": Stopped, "say {}\n": Stopped, "say {\"Refused\":\"ENCRYPTED\"}\n": Locked, "say {\"Refused\":\"DAMAGED\"}\n": Damaged,
		"say {\"Refused\":\"TOO_MANY_PAGES\"}\n": TooMany, "say {\"Refused\":\"TOO_LARGE\"}\n": TooLarge, "say {\"Refused\":\"NO_SUCH_PAGE\"}\n": NoPage, "say {\"Refused\":\"a name\"}\n": Stopped,
		"say {\"Refused\":\"a name\",\"Width\":1,\"Height\":2,\"Pages\":7}" + good:    Stopped,
		"say {\"Width\":1,\"Height\":2,\"Pages\":2}" + good:                           Stopped, // The page is not one of them.
		"say {\"Width\":1,\"Height\":2,\"Pages\":8}" + good:                           Stopped,
		"say {\"Width\":1,\"Height\":1,\"Pages\":7}" + good:                           Stopped,
		"say {\"Width\":-1,\"Height\":-2,\"Pages\":7}" + good:                         Stopped,
		"say {\"Width\":1601,\"Height\":1,\"Pages\":7}\n" + strings.Repeat("a", 4803): Stopped,
		"say {\"Width\":1600,\"Height\":1,\"Pages\":7}\n" + strings.Repeat("a", 4800): "",
	} {
		_, err := c.Page(t.Context(), PDF, []byte(body), 3)
		var got Reason
		if errors.As(err, &got); got != want || want == "" && err != nil {
			t.Errorf("%.60s: %v", body, err)
		}
		if err != nil && strings.Contains(err.Error(), "a name") {
			t.Error("quotes the answer", err)
		}
	}
	var why failure
	if _, err := c.Page(t.Context(), PDF, []byte("other"), 3); !errors.As(err, &why) || !strings.HasPrefix(why.Error(), "no picture of this page: STOPPED: exit status 1 lpmm-page: no idea") {
		t.Error(err)
	}
}

func TestPageTakesTooLong(t *testing.T) {
	c := stage(t, "")
	c.within = 300 * time.Millisecond
	start := time.Now()
	if _, err := c.Page(t.Context(), PDF, []byte("sleep"), 1); err != TimedOut || time.Since(start) > 5*time.Second {
		t.Error(err)
	}
	// Whoever asked has left.
	c.within = time.Minute
	ctx, leave := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, leave)
	if _, err := c.Page(ctx, PDF, []byte("sleep"), 1); err != context.Canceled || time.Since(start) > 10*time.Second {
		t.Error(err)
	}
	if New("", 1).within != 10*time.Second {
		t.Error("another allowance")
	}
}

func TestOnePageAtATime(t *testing.T) {
	c := stage(t, "")
	ctx, leave := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() {
		_, err := c.Page(ctx, PDF, []byte("sleep"), 1)
		first <- err
	}()
	for len(c.busy) == 0 {
		time.Sleep(time.Millisecond)
	}
	if _, err := c.Page(t.Context(), PDF, []byte("say"), 1); err != ErrBusy {
		t.Error(err)
	}
	leave()
	if err := <-first; err != context.Canceled {
		t.Error(err)
	}
	if _, err := c.Page(t.Context(), PDF, []byte("say {\"Refused\":\"DAMAGED\"}\n"), 1); err != Damaged {
		t.Error("still busy", err)
	}
}

func TestPlain(t *testing.T) {
	look := func(n, other, by int) bool {
		pixels := bytes.Repeat([]byte{100}, 3*n)
		sum := [3]int{100 * n, 100 * n, 100 * n}
		for i := range other {
			pixels[3*i+2] = byte(100 + by)
			sum[2] += by
		}
		return plain(pixels, sum)
	}
	for _, x := range []struct {
		other, by int
		want      bool
	}{{0, 0, true}, {5, 100, true}, {6, 100, false}, {6, -100, false}, {500, 24, true}, {500, 26, false}} {
		if got := look(1000, x.other, x.by); got != x.want {
			t.Error(x, got)
		}
	}
}

func TestCheck(t *testing.T) {
	black, white := "\x00\x00\x00", "\xff\xff\xff"
	const size = "{\"Width\":4,\"Height\":1,\"Pages\":1}\n"
	good := size + black + black + white + white
	if err := stage(t, good).Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{size + strings.Repeat(white, 4), size + strings.Repeat(black, 4)} {
		if err := stage(t, bad).Check(t.Context()); err == nil || !strings.Contains(err.Error(), "looks wrong") {
			t.Error(err)
		}
	}
	if err := stage(t, "{\"Refused\":\"DAMAGED\"}\n").Check(t.Context()); err != Damaged {
		t.Error(err)
	}
	// The page looks right, but the program had to make its own code for it.
	if err := stage(t, good, "code/compiles").Check(t.Context()); err == nil || !strings.Contains(err.Error(), "not those of the release") {
		t.Error("compiled on site", err)
	}
	for name, change := range map[string]func(dir string) error{
		"no list": func(dir string) error { return os.Remove(filepath.Join(dir, listed)) },
		"changed": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "code", "page"), []byte(good+" "), 0o600)
		},
		"added":                func(dir string) error { return os.WriteFile(filepath.Join(dir, "code", "other"), nil, 0o600) },
		"missing":              func(dir string) error { return os.Remove(filepath.Join(dir, "code", "page")) },
		"unreadable directory": func(dir string) error { return os.Chmod(filepath.Join(dir, "code"), 0) },
		"dangling link":        func(dir string) error { return os.Symlink("nothing", filepath.Join(dir, "code", "other")) },
	} {
		c := stage(t, good)
		if err := change(c.dir); err != nil {
			t.Fatal(err)
		}
		if err := c.Check(t.Context()); err == nil {
			t.Error("starts with", name)
		}
		_ = os.Chmod(filepath.Join(c.dir, "code"), 0o700) //nolint:gosec // So that it can be removed.
	}
}
