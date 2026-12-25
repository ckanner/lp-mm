// Command lpmm starts the platform, operations and wallet APIs.
package main

import (
	"cmp"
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
	var server bootstrap.Runtime
	fs := flag.NewFlagSet("lpmm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Platform, "platform", "127.0.0.1:8080", "平台监听地址和端口")
	fs.StringVar(&cfg.Ops, "ops", "127.0.0.1:8081", "运营监听地址和端口")
	fs.BoolVar(&cfg.LocalDemo, "local-demo", false, "仅供 scripts/local_demo.py 创建的一次性隔离演示")
	fs.StringVar(&server.Root, "runtime", "", "常驻测试服务私有目录（绝对路径）")
	fs.StringVar(&server.Action, "action", "", "migrate / seed / onboard / serve / platform / ops / wallet / wallet-documents / wallet-channels / wallet-rekey / wallet-review-keys / worker / receipt-scope / receipt-authorize / receipt-disable / receipt-import / receipt-lookup / receipt-reconcile")
	fs.StringVar(&server.Merchant, "merchant", "", "隔离环境内测试商户代号，仅限 onboard")
	fs.StringVar(&server.Market, "market", "", "worker 行情源 binance、bitstamp、kraken、multi 或 testnet（测试网建库也必须显式指定）")
	fs.StringVar(&server.TestnetFile, "testnet-file", "", "专用币安现货测试网授权文件，限 testnet seed 或 worker")
	fs.StringVar(&server.DatabaseFile, "database-file", "", "分机测试环境的 PostgreSQL TLS 连接配置文件")
	fs.StringVar(&server.PlatformProxy, "platform-proxy", "", "平台站点反代的独立内网 IP")
	fs.StringVar(&server.OpsProxy, "ops-proxy", "", "运营站点反代的独立内网 IP")
	fs.StringVar(&server.PlatformOrigin, "platform-origin", "", "平台 HTTPS 网页来源")
	fs.StringVar(&server.OpsOrigin, "ops-origin", "", "运营 HTTPS 网页来源")
	fs.StringVar(&server.WalletAddr, "wallet", "", "钱包监听地址和端口，仅用于常驻 wallet，默认 127.0.0.1:8082")
	fs.StringVar(&server.WalletProxy, "wallet-proxy", "", "钱包站点反代的独立内网 IP")
	fs.StringVar(&server.WalletOrigin, "wallet-origin", "", "钱包 HTTPS 网页来源")
	fs.StringVar(&server.WalletFile, "wallet-file", "", "钱包客户密钥、发信服务器、附件存储、扫描器与核验渠道的私有配置文件，仅限 wallet、wallet-documents、wallet-channels、wallet-rekey 与 wallet-review-keys")
	fs.StringVar(&server.ReviewFile, "review-file", "", "运营端查看开户申请所用密钥的私有文件（绝对路径），仅限 ops、serve；wallet-review-keys 在此新建该文件，已有文件不覆盖")
	fs.StringVar(&server.PreviewDir, "preview-dir", "", "发布包内附件转换程序的目录（绝对路径），仅限 ops、serve；不填或核对失败即不能预览附件，本机不能通过开户申请")
	fs.IntVar(&server.PreviewPages, "preview-pages", 0, "可预览附件的页数上限，1 至 100，默认 20（待业务确认）")
	fs.IntVar(&server.ViewsPerHour, "views-per-hour", 0, "每人每小时查看完整资料与附件的次数上限，不得超过每天的上限，默认 60（待合规确认）")
	fs.IntVar(&server.ViewsPerDay, "views-per-day", 0, "每人每天查看完整资料与附件的次数上限，不得超过 10000，默认 200（待合规确认）")
	fs.StringVar(&server.Operator, "operator", "", "换密钥的登记人，仅限 wallet-rekey")
	fs.StringVar(&server.Reference, "reference", "", "换密钥的工单号，仅限 wallet-rekey")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	runtimeMode := server != (bootstrap.Runtime{})
	if fs.NArg() != 0 || runtimeMode && (cfg.LocalDemo || server.Root == "" || server.Action == "") {
		fs.Usage()
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	if runtimeMode {
		server.PlatformAddr, server.OpsAddr = cfg.Platform, cfg.Ops
		server.PlatformOrigin = cmp.Or(server.PlatformOrigin, "https://platform.localhost:5173")
		server.OpsOrigin = cmp.Or(server.OpsOrigin, "https://ops.localhost:5174")
		server.WalletAddr = cmp.Or(server.WalletAddr, "127.0.0.1:8082")
		server.WalletOrigin = cmp.Or(server.WalletOrigin, "https://wallet.localhost:5175")
		err = server.Start(ctx)
	} else {
		err = start(ctx, cfg)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "lpmm:", err)
		return 1
	}
	return 0
}
