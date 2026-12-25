package netguard

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const asks = "NETGUARD_TEST_ASKS"

// The hosts file is no network, and an address needs no name.
func TestLocalNamesResolve(t *testing.T) {
	for _, name := range []string{"localhost", "127.0.0.1"} {
		if found, err := net.DefaultResolver.LookupHost(t.Context(), name); err != nil || len(found) == 0 {
			t.Fatal(name, found, err)
		}
	}
}

// again runs one test in a process of its own, because a crash is the answer.
func again(t *testing.T) (string, error) {
	t.Helper()
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	child.Env = append(os.Environ(), asks+"=1")
	out, err := child.CombinedOutput()
	return string(out), err
}

// The caller takes every error for an outage, and the program ends all the same.
func TestRealNameEndsTheProgram(t *testing.T) {
	if os.Getenv(asks) == "1" {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, _ = (&net.Dialer{}).DialContext(ctx, "tcp", "netguard.invalid:443")
		})
		return
	}
	if out, err := again(t); err == nil || !strings.Contains(out, "单测不得解析真实域名，请注入测试连接。用例：netguard.TestRealNameEndsTheProgram。") {
		t.Fatal(err, out)
	}
}

// A bubble that asks first must not keep the state of package net for itself.
func TestBubblesShareTheResolver(t *testing.T) {
	if os.Getenv(asks) == "1" {
		local := func(t *testing.T) { _, _ = net.DefaultResolver.LookupHost(t.Context(), "localhost") }
		synctest.Test(t, local)
		local(t)
		return
	}
	if out, err := again(t); err != nil {
		t.Fatal(err, out)
	}
}

func TestRefusal(t *testing.T) {
	defer func() {
		if said, _ := recover().(string); !strings.Contains(said, "用例：netguard.TestRefusal。") || !strings.Contains(said, "netguard.refuse(") {
			t.Fatal(said)
		}
	}()
	_, _ = refuse(t.Context(), "udp", "192.0.2.1:53")
}

func TestReport(t *testing.T) {
	const module = "github.com/ckanner/lp-mm/backend/internal/"
	ours := "goroutine 7 [select]:\n" + module + "adapters/cex.PublicDepth(...)\ncreated by " + module + "bootstrap.watchPeg in goroutine 5"
	first := "goroutine 5 [sleep]:\n" + module + "bootstrap.TestWorker.func1.2(0x1)\ncreated by " + module + "bootstrap.TestWorker in goroutine 1"
	second := "goroutine 6 [sleep]:\n" + module + "bootstrap.TestFeed(0x1)"
	program := "goroutine 1 [chan receive]:\n" + module + "bootstrap.TestMain(0x1)"
	theirs := "goroutine 9 [running]:\nnet.(*Resolver).exchange(0x1)"
	said := report(strings.Join([]string{theirs, ours, first, program, second}, "\n\n"))
	if !strings.Contains(said, "用例：bootstrap.TestFeed、bootstrap.TestWorker。") || !strings.Contains(said, ours) || strings.Contains(said, theirs) {
		t.Fatal(said)
	}
	if said := report(theirs + "\n\n" + program); !strings.Contains(said, "用例：没有正在运行的用例。") {
		t.Fatal(said)
	}
}
