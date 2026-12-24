package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/bootstrap"
)

func TestCommand(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		failure error
		want    int
		msg     string
		cfg     bootstrap.Config
	}{
		{"local-demo", []string{"--local-demo"}, nil, 0, "", bootstrap.Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081", LocalDemo: true}},
		{"defaults", nil, nil, 0, "", bootstrap.Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081"}},
		{"override", []string{"-platform", "[::1]:8090", "-ops", "127.0.0.1:8091"}, nil, 0, "", bootstrap.Config{Platform: "[::1]:8090", Ops: "127.0.0.1:8091"}},
		{"mixed modes", []string{"--local-demo", "--runtime", "/tmp", "--action", "migrate"}, nil, 2, "Usage", bootstrap.Config{}},
		{"missing action", []string{"--runtime", "/tmp"}, nil, 2, "Usage", bootstrap.Config{}},
		{"runtime", []string{"--runtime", "relative", "--action", "platform"}, nil, 1, "常驻配置", bootstrap.Config{}},
		{"wallet runtime", []string{"--runtime", "relative", "--action", "wallet", "--wallet", "127.0.0.1:8182"}, nil, 1, "常驻配置", bootstrap.Config{}},
		{"wallet without a runtime", []string{"--wallet", "127.0.0.1:8182"}, nil, 2, "Usage", bootstrap.Config{}},
		{"invalid", []string{"-bad"}, nil, 2, "flag", bootstrap.Config{}},
		{"positional", []string{"other"}, nil, 2, "Usage", bootstrap.Config{}},
		{"help", []string{"-h"}, nil, 0, "Usage", bootstrap.Config{}},
		{"service error", nil, errors.New("bind failed"), 1, "bind failed", bootstrap.Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var got bootstrap.Config
			code := command(tc.args, &out, func(ctx context.Context, cfg bootstrap.Config) error {
				if ctx.Err() != nil {
					t.Error("canceled on startup")
				}
				got = cfg
				return tc.failure
			})
			if code != tc.want || got != tc.cfg || !strings.Contains(out.String(), tc.msg) {
				t.Fatalf("exit %d, cfg %+v, stderr %q", code, got, out.String())
			}
		})
	}
}

func TestMainPassesExitCode(t *testing.T) {
	oldExit, oldArgs := exit, os.Args
	t.Cleanup(func() { exit, os.Args = oldExit, oldArgs })
	os.Args = []string{"lpmm", "-invalid"}
	code := -1
	exit = func(value int) { code = value }
	main()
	if code != 2 {
		t.Fatalf("exit %d", code)
	}
}
