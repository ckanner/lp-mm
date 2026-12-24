package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
)

const walletRekey = "wallet-rekey"

var (
	errRekey        = errors.New("换密钥没有完成，可原样重跑；请核对钱包密钥文件、操作人、工单号与本机主库")
	errRekeyClosed  = errors.New("该密钥版本的登记已关闭，但仍有在用的行停在其他版本；请启用更高的版本后重跑")
	errRekeyLeft    = errors.New("仍有在用的行没有换到当前版本，登记保持打开；请确认全部钱包进程的 currentKey 已切换后重跑，仍有剩余时逐行查明，不得改写")
	errRekeyOther   = errors.New("上列表中还有旧密钥版本的行，本命令不能替换；旧密钥必须保留，直到这些表接入换密钥")
	errRekeyForeign = errors.New("登记已关闭，但换密钥记录的行数与本次替换不一致；请查明是否有其他操作者")
)

// The database may serve its other clients meanwhile. This command itself comes
// through the private socket, as the owner and as the service.
const rekeyTarget = `SELECT current_database()='postgres' AND current_setting('server_version_num')='190000'
 AND inet_server_addr() IS NULL AND current_setting('lpmm.runtime',true)=$1 AND current_user=$2
 AND public.lpmm_check_schema() AND NOT pg_is_in_recovery()`

// rekey moves what the wallet has stored to the current key of the wallet file.
func (r Runtime) rekey(ctx context.Context, env []string, out io.Writer, pool poolMaker) error {
	if !r.valid(env) {
		return errConfig
	}
	setup, err := readWallet(r.WalletFile, r.WalletOrigin)
	if err != nil {
		return errConfig
	}
	cfg, _ := r.connection() // The checked directory always makes one.
	cfg.MaxConns = 1
	open := func(user string) (localDB, error) {
		own := cfg.Copy()
		own.ConnConfig.User = user
		db, err := pool(ctx, own)
		if err != nil {
			return nil, errRuntime
		}
		if err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			var valid bool
			if tx.QueryRow(ctx, rekeyTarget, r.Root, user).Scan(&valid) != nil || !valid {
				return errRuntime
			}
			scripts, err := embeddedMigrations()
			return errors.Join(err, checkRuntimeSchema(ctx, tx, false, scripts))
		}); err != nil {
			db.Close()
			return nil, errRuntime
		}
		return db, nil
	}
	owner, err := open("lpmm_test")
	if err != nil {
		return err
	}
	defer owner.Close()
	service, err := open("lpmm_app")
	if err != nil {
		return err
	}
	defer service.Close()
	var tables []postgres.Rekeyed
	accounts, err := postgres.NewWalletAuth(postgres.New(service), issuer, setup.vault, walletauth.Standard())
	if err == nil {
		tables, err = accounts.Rekey(ctx, postgres.New(owner), r.Operator, r.Reference)
	}
	for _, t := range tables {
		if _, e := fmt.Fprintf(out, "%s replaced=%d left=%d kept=%d\n", t.Table, t.Replaced, t.Left, t.Kept); e != nil {
			return errRekey
		}
	}
	for cause, message := range map[error]error{postgres.ErrInvalid: errConfig, postgres.ErrRekeyClosed: errRekeyClosed, postgres.ErrRekeyLeft: errRekeyLeft, postgres.ErrRekeyOther: errRekeyOther, postgres.ErrRekeyForeign: errRekeyForeign} {
		if errors.Is(err, cause) {
			return message
		}
	}
	if err != nil {
		return errRekey
	}
	return nil
}
