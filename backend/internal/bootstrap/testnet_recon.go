package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

const (
	// All attempts of one batch end well before the next minute. The exporter
	// calls a cut older than 90 seconds missing.
	reconLimit = 25 * time.Second
	reconPause = 5 * time.Second
	reconTries = 3
)

var (
	errOrderOpen   = errors.New("an order of ours has no final answer yet")
	errBooksMoved  = errors.New("the books moved while the exchange was read")
	errUnconfirmed = errors.New("a difference was seen for the first time")
)

// venueBooks is everything local that the evidence of the venue is held
// against. Rows are only ever added and an order only ends once. So the same
// value before the exchange is read and after the cut is taken means that the
// cut and the evidence describe the same business.
type venueBooks struct {
	done, open bool
	state      string
}

const readVenueBooks = `SELECT EXISTS(SELECT FROM recon_runs WHERE entity_id=$1 AND reference=$2),
 EXISTS(SELECT FROM venue_orders WHERE entity_id=$1 AND venue=$3 AND venue_account='demo' AND state IN ('SENDING','PARTIAL')),
 concat_ws('/',(SELECT count(*) FROM venue_orders WHERE entity_id=$1 AND venue=$3 AND state<>'PENDING_SEND'),
  (SELECT count(*) FROM hedge_reports WHERE entity_id=$1),
  (SELECT count(*) FROM venue_fills WHERE entity_id=$1 AND venue=$3),
  (SELECT string_agg(currency||'='||balance,',' ORDER BY account_key,currency) FROM ledger_accounts WHERE entity_id=$1 AND category='VENUE'))`

func (r persistentService) venueBooks(ctx context.Context, reference string) (b venueBooks, err error) {
	err = pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readVenueBooks, issuer, reference, feed().Venue).Scan(&b.done, &b.open, &b.state)
	})
	return b, err
}

// venueRecon compares the books with what the testnet itself says. No line of
// the evidence comes from this database.
type venueRecon struct {
	persistentService
	running bool
}

// read stores one comparison per minute. Without evidence that belongs to the
// cut, every external item stays MISSING_EXTERNAL. A match is never assumed.
func (r *venueRecon) read(ctx context.Context, now time.Time) (ops.Signal, error) {
	starting := !r.running
	r.running = true
	stored, err := r.compare(ctx, now, starting)
	if err != nil {
		return reconSignal(now, err), err
	}
	if !stored {
		return r.readReconciliation(ctx, now)
	}
	return reconSignal(time.Now(), nil), nil
}

func (r *venueRecon) compare(ctx context.Context, now time.Time, starting bool) (bool, error) {
	asking, cancel := context.WithTimeout(ctx, reconLimit)
	defer cancel()
	meta := scheduledCut(now)
	seen := false
	var reason error
	for try := 1; ; try++ {
		books, err := r.venueBooks(ctx, meta.Reference)
		if err != nil || books.done {
			return books.done, err // a restart within the same minute
		}
		reason = errOrderOpen
		if !books.open {
			var sheet recon.Sheet
			if sheet, reason = r.sandbox.Statement(asking, r.seeded); reason == nil {
				reason = r.settle(ctx, meta, books, sheet, seen)
				if !errors.Is(reason, errBooksMoved) && !errors.Is(reason, errUnconfirmed) {
					return true, reason
				}
				seen = seen || errors.Is(reason, errUnconfirmed)
			}
		}
		// The other jobs begin after the first round. Waiting for them would
		// be in vain, only a difference can be looked at again.
		if try == reconTries || starting && !seen || errors.Is(reason, cex.ErrTestnetHistory) || r.sandbox.PausedUntil().After(time.Now()) {
			break
		}
		select {
		case <-asking.Done():
		case <-time.After(reconPause):
			continue
		}
		break
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if errors.Is(reason, cex.ErrTestnetHistory) {
		slog.Error("测试网本批次的委托或成交超过分页上限，对账不能再取得证据，外部项会一直缺失，重试与重启都不能解除。停发后换新批次授权并建新库", "batch", meta.Reference)
	} else {
		slog.Warn("对账没有取得与截点一致的测试网证据，本批外部项记为缺失，下一分钟重取", "batch", meta.Reference, "reason", reason)
	}
	return false, nil
}

// settle takes the cut, proves that the books are still those the exchange was
// asked for, and stores the comparison. The first sight of a difference stores
// nothing: the lists of the exchange can be behind its balances for a moment.
func (r *venueRecon) settle(ctx context.Context, meta recon.Capture, books venueBooks, sheet recon.Sheet, seen bool) error {
	return r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		report, err := compareCut(ctx, f, meta, func(cut recon.Cut) (recon.Sheet, error) {
			now, err := r.venueBooks(ctx, meta.Reference)
			if err == nil && now != books {
				err = errBooksMoved
			}
			sheet.Entity, sheet.CutUS = meta.Entity, cut.At.UnixMicro()
			return sheet, err
		})
		if err == nil && !seen && slices.ContainsFunc(report.Findings, func(d recon.Finding) bool { return d.Source == sheet.Source }) {
			return errUnconfirmed
		}
		return err
	})
}
