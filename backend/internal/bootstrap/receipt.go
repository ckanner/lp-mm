package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/app/receipts"
)

var errReceipt = errors.New("收款凭据未确认，请核对授权和原件，按原文摘要查询提交结果")
var receiptDigest = regexp.MustCompile("^[a-f0-9]{64}$")

type receiptFacts interface {
	ClockUS(context.Context) (int64, error)
	ImportReceipt(context.Context, mv.Verification) (postgres.Result, error)
	LookupReceipt(context.Context, string, string, string) (bool, error)
}

type receiptJob struct {
	action, root, digest, status string
	raw                          []byte
}

func (r Runtime) receipt(ctx context.Context, env []string, in io.Reader, out io.Writer, pool poolMaker) error {
	job := receiptJob{action: r.Action, root: r.Root}
	user := "lpmm_test"
	switch r.Action {
	case "receipt-scope", "receipt-authorize", "receipt-disable":
	case "receipt-import", "receipt-lookup":
		user = "lpmm_receipt"
	default:
		return errConfig
	}
	// Reuse only the private local directory and environment checks.
	// Never accept remote DB, market, onboarding or sandbox settings.
	r.Action = "migrate"
	if !r.valid(env) {
		return errConfig
	}
	if user == "lpmm_receipt" {
		raw, err := io.ReadAll(io.LimitReader(in, receipts.MaxBytes+1))
		if err != nil || len(raw) == 0 || len(raw) > receipts.MaxBytes {
			return errConfig
		}
		job.raw, job.digest = raw, keyDigest(raw)
		if job.action == "receipt-lookup" {
			job.digest = strings.TrimSuffix(string(raw), "\n")
			if !receiptDigest.MatchString(job.digest) {
				return errConfig
			}
		}
	}
	cfg, err := r.connection()
	if err != nil {
		return errConfig
	}
	cfg.ConnConfig.User = user
	cfg.MaxConns = 1
	db, err := pool(ctx, cfg)
	if err != nil {
		return errRuntime
	}
	defer db.Close()
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var valid bool
		if tx.QueryRow(ctx, receiptTarget, r.Root, user).Scan(&valid) != nil || !valid {
			return errRuntime
		}
		scripts, e := embeddedMigrations()
		if e != nil || checkRuntimeSchema(ctx, tx, false, scripts) != nil {
			return errRuntime
		}
		if user == "lpmm_test" {
			return job.admin(ctx, tx)
		}
		return job.process(ctx, tx)
	})
	if err != nil || job.status == "REJECTED" {
		return errReceipt
	}
	if _, err = fmt.Fprintln(out, job.status, job.digest); err != nil {
		return errReceipt
	}
	return nil
}

func (j *receiptJob) admin(ctx context.Context, tx pgx.Tx) error {
	if j.action != "receipt-scope" {
		if _, err := tx.Exec(ctx, receiptWriter); err != nil {
			return err
		}
	}
	if j.action == "receipt-disable" {
		if _, err := tx.Exec(ctx, receiptDeactivate); err != nil {
			return err
		}
		j.status, j.digest = "DISABLED", keyDigest([]byte("lpmm/receipt/disabled"))
	} else {
		var cfg persistentConfig
		r := Runtime{Root: j.root, Action: j.action}
		if r.prepareIdentity(ctx, tx, &cfg, nil) != nil || cfg.Market != "" {
			return errRuntime
		}
		instance := keyDigest(append([]byte("lpmm/local/receipt/v1\n"), cfg.AuthKey...))
		if j.action == "receipt-scope" {
			j.status, j.digest = "INSTANCE", instance
			return nil
		}
		raw, err := readPrivate(filepath.Join(j.root, "receipt-policy.json"))
		var now time.Time
		if err != nil || tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now) != nil || receipts.Check(raw, instance, now) != nil {
			return errReceipt
		}
		if _, err = tx.Exec(ctx, receiptActivate, instance, raw); err != nil {
			return err
		}
		j.status, j.digest = "AUTHORIZED", keyDigest(raw)
		if _, err = tx.Exec(ctx, receiptTrace, j.digest, j.status); err != nil {
			return err
		}
		var after time.Time
		if tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&after) != nil || after.Before(now) || receipts.Check(raw, instance, after) != nil {
			return errReceipt
		}
		return nil
	}
	_, err := tx.Exec(ctx, receiptTrace, j.digest, j.status)
	return err
}

// The inner savepoint holds the checked evidence and its immutable receipt.
// A definite refusal rolls both back before recording a redacted rejection.
func (j *receiptJob) process(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, receiptSerial, j.digest); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, receiptGuard); err != nil {
		return err
	}
	store := postgres.New(runtimeSeedTx{tx})
	err := store.WithinFacts(ctx, func(f *postgres.Facts) error {
		if j.action == "receipt-lookup" {
			return j.lookup(ctx, tx, f)
		}
		return j.apply(ctx, tx, f)
	})
	if err == nil || j.action == "receipt-lookup" || errors.Is(err, postgres.ErrCommitUnknown) {
		return err
	}
	// Do not rely on an implicit rollback or commit a rejection alongside
	// partially written evidence, even if inner savepoint cleanup failed.
	if _, err = tx.Exec(ctx, receiptUndo); err != nil {
		return err
	}
	j.status = "REJECTED"
	_, err = tx.Exec(ctx, receiptTrace, j.digest, j.status)
	return err
}

func (j *receiptJob) lookup(ctx context.Context, tx pgx.Tx, f receiptFacts) error {
	var proof string
	err := tx.QueryRow(ctx, receiptFind, j.digest).Scan(&proof)
	if errors.Is(err, pgx.ErrNoRows) {
		j.status = "NOT_FOUND"
		return nil
	}
	if err != nil {
		return err
	}
	ok, e := f.LookupReceipt(ctx, issuer, "receipt-source", proof)
	if e != nil || !ok {
		return errReceipt
	}
	j.status = "RECORDED"
	return nil
}

func (j *receiptJob) apply(ctx context.Context, tx pgx.Tx, f receiptFacts) error {
	var policy []byte
	var instance string
	if err := tx.QueryRow(ctx, receiptPolicy).Scan(&instance, &policy); err != nil {
		return err
	}
	us, err := f.ClockUS(ctx)
	if err != nil {
		return err
	}
	v, err := receipts.Verify(policy, j.raw, instance, time.UnixMicro(us))
	if err != nil || v.Entity != issuer {
		return errReceipt
	}
	proof := v.Legs[0].Leg.Proof
	tag, err := tx.Exec(ctx, receiptRecord, j.digest, proof, keyDigest(policy))
	if err != nil {
		return err
	}
	state := "IMPORTED"
	if tag.RowsAffected() == 0 {
		if j.lookup(ctx, tx, f) != nil || j.status != "RECORDED" {
			return errReceipt
		}
		state = "REPLAY"
	}
	if _, err = tx.Exec(ctx, receiptTrace, j.digest, state); err != nil {
		return err
	}
	if state == "IMPORTED" {
		result, err := f.ImportReceipt(ctx, v)
		if err != nil || result.Replay {
			return errReceipt
		}
	}
	after, err := f.ClockUS(ctx)
	if err != nil || after < us || receipts.Check(policy, instance, time.UnixMicro(after)) != nil {
		return errReceipt
	}
	j.status = state
	return nil
}
