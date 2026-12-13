// Command lpmm starts the local platform and operations APIs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/ckanner/lp-mm/backend/internal/bootstrap"
)

var exit = os.Exit

func main() {
	exit(command(os.Args[1:], os.Stderr, bootstrap.Run))
}

func command(args []string, stderr io.Writer, start func(context.Context, bootstrap.Config) error) int {
	var cfg bootstrap.Config
	fs := flag.NewFlagSet("lpmm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Platform, "platform", "127.0.0.1:8080", "平台回环地址和端口")
	fs.StringVar(&cfg.Ops, "ops", "127.0.0.1:8081", "运营回环地址和端口")
	fs.BoolVar(&cfg.LocalDemo, "local-demo", false, "仅供 scripts/local_demo.py 创建的一次性隔离演示")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := start(ctx, cfg); err != nil {
		_, _ = fmt.Fprintln(stderr, "lpmm:", err)
		return 1
	}
	return 0
}
