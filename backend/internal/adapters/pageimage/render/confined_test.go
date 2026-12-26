//go:build linux && amd64 && !race

package render

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// released is this test program without C, as a release is built. With C, every
// thread has a stack from the system, and all of it counts as data of the process.
var released = sync.OnceValues(func() (string, error) {
	name := filepath.Join(scratch, "released")
	c := exec.Command("go", "test", "-c", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", name, ".") //nolint:gosec // A place of its own.
	c.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := c.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return name, nil
})

// try does what no document may do, after the process has given it up or before. Or
// it draws like the program and says how much memory that took, or draws with this
// many MiB of data instead of the usual limit.
func try(what string) int {
	if what == "peak" {
		status, err := os.Open("/proc/self/status") // Nothing opens a file later.
		if err != nil {
			return 3
		}
		code := Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
		text, err := io.ReadAll(status)
		if err != nil {
			return 3
		}
		_, _ = os.Stderr.Write(text)
		return code
	}
	if room, ok := strings.CutPrefix(what, "room "); ok {
		most, err := strconv.ParseUint(room, 10, 64)
		if err != nil {
			return 3
		}
		k := kernel{"linux", "amd64", raw, func(resource int, l *syscall.Rlimit) error {
			if resource == syscall.RLIMIT_DATA {
				l = &syscall.Rlimit{Cur: most << 20, Max: most << 20}
			}
			return syscall.Setrlimit(resource, l)
		}, os.WriteFile}
		return k.run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	what, sealed := strings.CutPrefix(what, "sealed ")
	// Asked for later, either would end the process before it tries.
	parent, name, none := uintptr(os.Getppid()), []byte("/none\x00"), [1]uintptr{}
	if sealed {
		if err := (kernel{os: "linux", arch: "amd64", call: raw}).seal(); err != nil {
			fmt.Println(err)
			return 3
		}
	}
	var err error
	switch what {
	case "nothing":
	case "network":
		_, err = net.Dial("udp", "127.0.0.1:9")
	case "file":
		_, err = os.ReadFile("/etc/hostname")
	case "program":
		_, _, errno := syscall.RawSyscall(syscall.SYS_EXECVE, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&none)), uintptr(unsafe.Pointer(&none))) //nolint:gosec // Go's own Exec asks for limits first.
		if errno != syscall.ENOENT {                                                                                                                             // A program that is there would run, and end at its own first call.
			err = errno
		}
	case "process":
		_, _, errno := syscall.RawSyscall(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0)
		if errno != 0 {
			err = errno
		}
	case "another process":
		_, _, errno := syscall.RawSyscall(syscall.SYS_TGKILL, parent, parent, 0) // Only whether it may.
		if errno != 0 {
			err = errno
		}
	case "code":
		_, err = syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_EXEC, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	case "code later":
		var b []byte
		if b, err = syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE); err == nil {
			err = syscall.Mprotect(b, syscall.PROT_READ|syscall.PROT_EXEC)
		}
	}
	if err != nil {
		return 4
	}
	return 0
}

func TestConfined(t *testing.T) {
	program, err := released()
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"nothing", "network", "file", "program", "process", "another process", "code", "code later"} {
		for _, sealed := range []bool{false, true} {
			name := what
			if sealed {
				name = "sealed " + what
			}
			c := exec.Command(program) //nolint:gosec // The test program itself.
			c.Env = []string{"GOMAXPROCS=2", "LPMM_PAGE_TRY=" + name}
			out, err := c.CombinedOutput()
			var ended *exec.ExitError
			if stops := sealed && what != "nothing"; !stops && err != nil || stops && (!errors.As(err, &ended) || ended.Sys().(syscall.WaitStatus).Signal() != syscall.SIGSYS) {
				t.Error(name, err, string(out))
			}
		}
	}
}

// draws runs the program on this document. What it says about itself is the report.
func draws(t *testing.T, kind string, body []byte, more ...string) (out []byte, report string, err error) {
	t.Helper()
	program, err := released()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(program, "-code", compiled(), "-type", kind) //nolint:gosec // The test program itself.
	c.Env = append([]string{"GOMAXPROCS=2", "GOMEMLIMIT=64MiB", "GOTRACEBACK=none"}, more...)
	var said bytes.Buffer
	c.Stdin, c.Stderr = bytes.NewReader(body), &said
	if out, err = c.Output(); err != nil {
		err = fmt.Errorf("%w: %s", err, said.String())
	}
	return out, said.String(), err
}

// highest is the most memory that the process had at a time, by its own status. What
// the kernel tells whoever has started it is at least what that one had itself.
var highest = regexp.MustCompile(`(?m)^VmHWM:\s+(\d+) kB$`)

// largest has exactly as much memory as a picture may have.
func largest(t *testing.T) []byte { return asPNG(t, photo(8192, 4352, color.White)) }

// The program as it is released, with its real limits.
func TestDrawsConfined(t *testing.T) {
	small, large, whole := asPNG(t, photo(20, 10, color.White)), asJPEG(t, photo(4000, 3000, color.Gray{Y: 200})), largest(t)
	for name, x := range map[string]struct {
		kind    string
		body    []byte
		width   int
		refused pageimage.Reason
	}{
		"text": {pageimage.PDF, written(2), 1131, ""}, "locked": {pageimage.PDF, locked(), 0, pageimage.Locked},
		// Go looks at its share of the processors every second.
		"longer than a second": {pageimage.PDF, pictured(t, 30000), 1131, ""},
		"small":                {pageimage.PNG, small, 20, ""}, "large": {pageimage.JPEG, large, pageimage.Side, ""},
		"the largest": {pageimage.PNG, whole, pageimage.Side, ""}, "the largest in scans": {pageimage.JPEG, gradual(3080, 3080), pageimage.Side, ""}, "one more": {pageimage.PNG, claims(whole, 8192, 4353), 0, pageimage.TooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			out, _, err := draws(t, x.kind, x.body)
			if err != nil {
				t.Fatal(err)
			}
			var h pageimage.Header
			line, err := bufio.NewReader(bytes.NewReader(out)).ReadBytes('\n')
			if err != nil || json.Unmarshal(line, &h) != nil || h.Width != x.width || h.Refused != x.refused || len(out) != len(line)+3*h.Width*h.Height {
				t.Fatal(string(line), len(out), err)
			}
		})
	}
}

// What the largest documents take of the limits. The notes for operators quote it.
func TestRoom(t *testing.T) {
	const limit = budget >> 20
	for name, x := range map[string]struct {
		kind string
		body []byte
	}{"a page of a PDF": {pageimage.PDF, pictured(t, 30000)}, "a picture": {pageimage.PNG, largest(t)}, "a picture in scans": {pageimage.JPEG, gradual(3080, 3080)}} {
		_, status, err := draws(t, x.kind, x.body, "LPMM_PAGE_TRY=peak")
		peak := highest.FindStringSubmatch(status)
		if err != nil || peak == nil {
			t.Fatal(name, err, status)
		}
		memory, err := strconv.Atoi(peak[1])
		if err != nil {
			t.Fatal(name, err)
		}
		least, enough := 0, 2*limit
		for enough-least > 4 {
			most := (least + enough) / 2
			if _, _, err = draws(t, x.kind, x.body, "LPMM_PAGE_TRY=room "+strconv.Itoa(most)); err == nil {
				enough = most
			} else {
				least = most
			}
		}
		t.Logf("%s needs %d of %d MiB of data, and %d MiB of memory at most", name, enough, limit, memory>>10)
		// The next version of Go may take a little more.
		if limit-enough < 16 {
			t.Error("too little to spare")
		}
	}
}
