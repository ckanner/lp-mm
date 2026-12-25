// Package netguard keeps unit tests away from the network. A test package that
// can reach package net imports it for its effect, which go_quality.py checks.
//
// A real host name in a unit test makes the result depend on the network. In a
// synctest bubble it is worse: package net keeps one resolver state for the
// process, and a bubble that fills it first crashes a later test.
//
// Only names are caught. Package net offers no hook for a literal address.
package netguard

import (
	"context"
	"errors"
	"net"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var errOffline = errors.New("unit tests have no name server")

func init() { install() }

// install resolves the hosts file as usual and stops at the first question to a
// name server. One question that nobody sees comes first, so that the state of
// package net is never filled inside a bubble.
func install() {
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: offline}
	_, _ = net.DefaultResolver.LookupHost(context.Background(), "netguard.invalid.")
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: refuse}
}

func offline(context.Context, string, string) (net.Conn, error) { return nil, errOffline }

// refuse panics, because the code under test may treat an error as an ordinary
// outage and pass.
func refuse(context.Context, string, string) (net.Conn, error) {
	stack := make([]byte, 1<<20)
	panic(report(string(stack[:runtime.Stack(stack, true)])))
}

var frame = regexp.MustCompile(`/(\w+\.Test\w+)`)

// report names the running tests and shows what this module is doing. The
// question itself is asked by a goroutine of package net.
func report(stack string) string {
	var tests, ours []string
	for _, goroutine := range strings.Split(stack, "\n\n") {
		if !strings.Contains(goroutine, "/lp-mm/backend/") {
			continue
		}
		ours = append(ours, goroutine)
		for _, found := range frame.FindAllStringSubmatch(goroutine, -1) {
			if !strings.HasSuffix(found[1], ".TestMain") {
				tests = append(tests, found[1])
			}
		}
	}
	slices.Sort(tests)
	names := strings.Join(slices.Compact(tests), "、")
	if names == "" {
		names = "没有正在运行的用例"
	}
	return "单测不得解析真实域名，请注入测试连接。用例：" + names + "。若它不拨号，则由先前的用例遗留，设 GODEBUG=tracebackancestors=9 重跑可查到来源\n\n" + strings.Join(ours, "\n\n")
}
