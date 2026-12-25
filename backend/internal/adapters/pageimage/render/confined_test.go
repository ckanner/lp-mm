//go:build linux && amd64 && !race

package render

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
)

// try does what no document may do, after the process has given it up or before.
func try(what string) int {
	what, sealed := strings.CutPrefix(what, "sealed ")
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
		err = syscall.Exec("/bin/true", []string{"true"}, nil)
	case "process":
		_, _, errno := syscall.RawSyscall(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0)
		if errno != 0 {
			err = errno
		}
	case "another process":
		_, _, errno := syscall.RawSyscall(syscall.SYS_TGKILL, uintptr(os.Getppid()), uintptr(os.Getppid()), 0) // Only whether it may.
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
	for _, what := range []string{"nothing", "network", "file", "program", "process", "another process", "code", "code later"} {
		for _, sealed := range []bool{false, true} {
			name := what
			if sealed {
				name = "sealed " + what
			}
			c := exec.Command(os.Args[0]) //nolint:gosec // The test program itself.
			c.Env = []string{"GOMAXPROCS=2", "LPMM_PAGE_TRY=" + name}
			out, err := c.CombinedOutput()
			var ended *exec.ExitError
			if stops := sealed && what != "nothing"; !stops && err != nil || stops && (!errors.As(err, &ended) || ended.Sys().(syscall.WaitStatus).Signal() != syscall.SIGSYS) {
				t.Error(name, err, string(out))
			}
		}
	}
}

// The program as it is released, with its real limits.
func TestDrawsConfined(t *testing.T) {
	small, large := asPNG(t, photo(20, 10, color.White)), asJPEG(t, photo(4000, 3000, color.Gray{Y: 200}))
	whole := asPNG(t, photo(8192, 5120, color.White)) // Exactly as much memory as a picture may have.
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
		"the largest": {pageimage.PNG, whole, pageimage.Side, ""}, "the largest in scans": {pageimage.JPEG, gradual(3344, 3344), pageimage.Side, ""}, "one more": {pageimage.PNG, claims(whole, 8192, 5121), 0, pageimage.TooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			c := exec.Command(os.Args[0], "-code", compiled(), "-type", x.kind) //nolint:gosec // The test program itself.
			c.Env = []string{"GOMAXPROCS=2", "GOMEMLIMIT=64MiB"}
			c.Stdin = bytes.NewReader(x.body)
			out, err := c.Output()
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
