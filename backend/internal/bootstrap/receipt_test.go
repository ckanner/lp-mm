package bootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
)

type receiptTrial struct {
	*runtimeTrial
	instance                    string
	shift                       time.Duration
	policy                      []byte
	at                          time.Time
	queryFail, failWrite, audit string
	replay, missing             bool
}

func (d *receiptTrial) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (d *receiptTrial) Begin(context.Context) (pgx.Tx, error)                  { return d, nil }
func (d *receiptTrial) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	return runtimeScan(func(dest ...any) error {
		if q == d.queryFail {
			return errStep
		}
		if strings.HasPrefix(q, "-- name: LookupReceipt ") {
			*dest[0].(*bool) = true
			return nil
		}
		switch q {
		case receiptTarget:
			*dest[0].(*bool) = !d.invalid
		case "SELECT clock_timestamp()":
			*dest[0].(*time.Time) = d.at
			d.at = d.at.Add(d.shift)
		case receiptPolicy:
			*dest[0].(*string) = d.instance
			*dest[1].(*[]byte) = d.policy
		case receiptRecheck:
			*dest[0].(*string) = "PARTIAL"
			*dest[1].(*string) = "0.04"
			*dest[2].(*string) = "S-1"
			*dest[3].(*string) = "P-" + strings.Repeat("b", 32)
		case receiptFind:
			if d.missing {
				return pgx.ErrNoRows
			}
			*dest[0].(*string) = "incoming-1"
		default:
			return d.runtimeTrial.QueryRow(ctx, q, args...).Scan(dest...)
		}
		return nil
	})
}

func (d *receiptTrial) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	if q == d.failWrite {
		return pgconn.CommandTag{}, errStep
	}
	switch q {
	case receiptRecord:
		if d.replay {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case receiptActivate:
		d.instance, d.policy = args[0].(string), args[1].([]byte)
	case receiptTrace:
		d.audit = args[1].(string)
	}
	return d.runtimeTrial.Exec(ctx, q, args...)
}

type importedSample struct {
	at              time.Time
	next            time.Duration
	calls, imports  int
	replay, missing bool
}

func (f *importedSample) ClockUS(context.Context) (int64, error) {
	f.calls++
	if f.at.IsZero() {
		return 0, errStep
	}
	return f.at.Add(time.Duration(f.calls-1) * f.next).UnixMicro(), nil
}
func (f *importedSample) ImportReceipt(_ context.Context, v mv.Verification) (postgres.Result, error) {
	f.imports++
	if v.Legs[0].Leg.Reference != strings.Repeat("d", 64) {
		return postgres.Result{}, errStep
	}
	return postgres.Result{Replay: f.replay}, nil
}
func (f *importedSample) LookupReceipt(_ context.Context, entity, actor, proof string) (bool, error) {
	return !f.missing && entity == issuer && actor == "receipt-source" && proof == "incoming-1", nil
}
func sampleReceipt(t *testing.T, scope string, at time.Time) ([]byte, []byte) {
	t.Helper()
	pub, sk, err := ed25519.GenerateKey(rand.Reader)
	checkLocal(t, err)
	authority := []byte(fmt.Sprintf(`{"Instance":"%s","Entity":"issuer","Verifier":"receipt-source","Party":"client","ExternalID":"alpha-demo","ExternalVersion":"1","LedgerKey":"inventory","Counter":"pending-client","Source":"user-credit","PublicKey":"%x","ValidFrom":"%s","ValidUntil":"%s"}`, scope, pub, at.Add(-time.Minute).Format(mv.Stamp), at.Add(time.Minute).Format(mv.Stamp)))
	message := fmt.Sprintf(`{"Policy":"%s","Kind":"RECEIPT","Currency":"USDT","Network":"ETHEREUM","Proof":"incoming-1","Reference":"%s","Amount":"1.25","OccurredAt":"%s","IssuedAt":"%s"}`, keyDigest(authority), strings.Repeat("d", 64), at.Format(mv.Stamp), at.Format(mv.Stamp))
	signature := ed25519.Sign(sk, []byte("lpmm/receipt/v1\n"+message))
	return authority, []byte(fmt.Sprintf(`{"Receipt":%s,"Signature":"%x"}`, message, signature))
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errStep }

func TestReceiptCommand(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	d := &receiptTrial{runtimeTrial: &runtimeTrial{}, at: time.Unix(1800000000, 0).UTC()}
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	r.Action = "seed"
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	if (Runtime{Action: "receipt-bad"}).Start(ctx) != errConfig {
		t.Fatal("unknown action")
	}
	var out bytes.Buffer
	pool := func(_ context.Context, cfg *pgxpool.Config) (localDB, error) {
		importer := r.Action == "receipt-reconcile" || r.Action == "receipt-lookup" || r.Action == "receipt-import"
		if (cfg.ConnConfig.User == "lpmm_receipt") != importer || cfg.ConnConfig.Host != r.Root || cfg.MaxConns != 1 {
			t.Fatal("wrong role or cluster")
		}
		return d, nil
	}
	exec := func(action, input string, want error) {
		t.Helper()
		out.Reset()
		r.Action = action
		if err := r.receipt(ctx, nil, strings.NewReader(input), &out, pool); err != want || err != nil && out.Len() != 0 {
			t.Fatal(action, err, out.String())
		}
	}
	exec("receipt-scope", "", nil)
	instance := strings.Fields(out.String())[1]
	if !receiptDigest.MatchString(instance) {
		t.Fatal("scope")
	}
	policy, _ := sampleReceipt(t, instance, d.at)
	exec("receipt-authorize", "", errReceipt)
	checkLocal(t, os.WriteFile(filepath.Join(r.Root, "receipt-policy.json"), policy, 0600))
	for _, cmd := range []string{receiptWriter, receiptTrace} {
		d.failWrite = cmd
		exec("receipt-authorize", "", errReceipt)
	}
	d.failWrite = ""
	original := d.at
	for _, delay := range []time.Duration{-time.Second, time.Minute} {
		d.shift = delay
		exec("receipt-authorize", "", errReceipt)
		d.shift, d.at = 0, original
	}
	d.failWrite = receiptActivate
	exec("receipt-authorize", "", errReceipt)
	d.failWrite = ""
	exec("receipt-authorize", "", nil)
	if d.audit != "AUTHORIZED" || d.instance != instance || !bytes.Equal(d.policy, policy) {
		t.Fatal("wrong policy")
	}
	exec("receipt-import", "", errConfig)
	exec("receipt-import", strings.Repeat("x", 4097), errConfig)
	d.queryFail = receiptPolicy
	for _, cmd := range []string{receiptSerial, receiptGuard, receiptUndo} {
		d.failWrite = cmd
		commits := d.commits
		exec("receipt-import", "bad", errReceipt)
		if d.commits != commits {
			t.Fatal("committed after failure", cmd)
		}
	}
	d.failWrite = ""
	exec("receipt-import", "bad", errReceipt)
	if d.audit != "REJECTED" {
		t.Fatal("missing rejection")
	}
	d.queryFail = ""
	d.missing = true
	exec("receipt-lookup", "bad", errConfig)
	exec("receipt-lookup", strings.Repeat("0", 64)+"\n", nil)
	if !strings.HasPrefix(out.String(), "NOT_FOUND ") {
		t.Fatal(out.String())
	}
	exec("receipt-reconcile", "bad", errConfig)
	digest := strings.Repeat("a", 64)
	exec("receipt-reconcile", digest, nil)
	if out.String() != "NOT_FOUND "+digest+"\n" {
		t.Fatal(out.String())
	}
	d.missing = false
	exec("receipt-reconcile", digest, nil)
	if out.String() != "PARTIAL "+digest+" 0.04 S-1 P-"+strings.Repeat("b", 32)+"\n" {
		t.Fatal(out.String())
	}
	d.queryFail = receiptRecheck
	d.audit = ""
	exec("receipt-reconcile", digest, errReceipt)
	if d.audit != "" {
		t.Fatal("reconciliation failure misreported as import refusal")
	}
	d.queryFail = ""
	d.failWrite = receiptDeactivate
	exec("receipt-disable", "", errReceipt)
	d.failWrite = ""
	exec("receipt-disable", "", nil)
	if d.audit != "DISABLED" {
		t.Fatal("no revoke")
	}
	d.invalid = true
	exec("receipt-scope", "", errReceipt)
	d.invalid = false
	d.badSchema = true
	exec("receipt-scope", "", errReceipt)
	d.badSchema = false
	if r.receipt(ctx, nil, nil, brokenPipe{}, pool) != errReceipt {
		t.Fatal("ambiguous output")
	}
	d.keyHash = "invalid"
	exec("receipt-scope", "", errReceipt)
	if r.receipt(ctx, nil, nil, io.Discard, func(context.Context, *pgxpool.Config) (localDB, error) { return nil, errStep }) != errRuntime {
		t.Fatal("pool failure")
	}
	r.DatabaseFile = "/remote"
	exec("receipt-scope", "", errConfig)
	r.DatabaseFile = ""
	t.Setenv("PGSERVICE", "absent")
	t.Setenv("PGSERVICEFILE", filepath.Join(r.Root, "absent"))
	exec("receipt-scope", "", errConfig)
}

func TestReceiptAtomic(t *testing.T) {
	at := time.Unix(1800000000, 0).UTC()
	d := &receiptTrial{runtimeTrial: &runtimeTrial{}, at: at, instance: strings.Repeat("7", 64)}
	policy, raw := sampleReceipt(t, d.instance, at)
	d.policy = policy
	job := receiptJob{raw: raw, digest: keyDigest(raw)}
	check := func(f importedSample, want error, state string, imports int) {
		t.Helper()
		job.status = ""
		if e := job.apply(t.Context(), d, &f); e != want || job.status != state || f.imports != imports {
			t.Fatal(e, job.status, f.imports)
		}
	}
	ok := importedSample{at: at}
	check(ok, nil, "IMPORTED", 1)
	if d.audit != "IMPORTED" {
		t.Fatal("missing import audit")
	}
	check(importedSample{}, errStep, "", 0)
	check(importedSample{at: at.Add(-time.Second)}, errReceipt, "", 0)
	check(importedSample{at: at, next: -time.Second}, errReceipt, "", 1)
	check(importedSample{at: at, next: time.Minute}, errReceipt, "", 1)
	check(importedSample{at: at, replay: true}, errReceipt, "", 1)
	d.failWrite = receiptTrace
	check(ok, errStep, "", 0)
	d.failWrite = receiptRecord
	check(ok, errStep, "", 0)
	d.failWrite = ""
	d.replay = true
	check(ok, nil, "REPLAY", 0)
	if d.audit != "REPLAY" {
		t.Fatal("replay audit")
	}
	check(importedSample{at: at, next: time.Minute}, errReceipt, "RECORDED", 0)
	d.queryFail = receiptFind
	check(ok, errReceipt, "", 0)
	d.queryFail = ""
	check(importedSample{at: at, missing: true}, errReceipt, "", 0)
	d.missing = true
	check(ok, errReceipt, "NOT_FOUND", 0)
	job.action = "receipt-reconcile"
	d.missing = false
	d.queryFail = receiptRecheck
	if err := job.lookup(t.Context(), d, &ok); err != errStep {
		t.Fatal(err)
	}
	d.queryFail = ""
	if err := job.lookup(t.Context(), d, &ok); err != nil || job.status != "PARTIAL" || job.remaining != "0.04" || job.candidate != "S-1" {
		t.Fatal(err, job.status)
	}
	job.action = "receipt-import"
	var bad map[string]any
	checkLocal(t, json.Unmarshal(raw, &bad))
	bad["Signature"] = strings.Repeat("0", 128)
	job.raw, _ = json.Marshal(bad)
	check(ok, errReceipt, "", 0)
}
