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
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	// All attempts of one batch end well before the next minute. The exporter
	// calls a cut older than 90 seconds missing.
	reconLimit = 25 * time.Second
	reconPause = 5 * time.Second
	reconTries = 3
	// An order that is still open after this long no longer hides everything
	// else. The probes have asked for it many times by then.
	reconStuck = 3 * time.Minute
	// So many differences of one batch are written out, the rest is counted.
	reconLines = 20
)

var (
	errOrderOpen   = errors.New("本方委托尚未终结")
	errBooksMoved  = errors.New("读取交易所期间账本有变")
	errUnconfirmed = errors.New("差异首次出现，尚未复核")
	errAskingLong  = errors.New("取证超过 25 秒时限")
)

// reconReasons says in the log why the exchange gave no evidence.
var reconReasons = []struct {
	err  error
	text string
}{
	{venue.ErrUnavailable, "交易所没有应答、拒绝请求或正在限流停顿"},
	{venue.ErrUnknown, "交易所应答残缺，或委托与成交两个列表不同步"},
	{venue.ErrConflict, "应答与授权账户、币对或数值规则不符"},
}

func reconReason(err error) string {
	for _, r := range reconReasons {
		if errors.Is(err, r.err) {
			return r.text
		}
	}
	return err.Error()
}

// venueBooks is everything local that the evidence of the venue is held
// against. Rows are only ever added and an order only ends once. So the same
// value before the exchange is read and after the cut is taken means that the
// cut and the evidence describe the same business.
type venueBooks struct {
	done, open, stuck bool
	state             string
}

const (
	readVenueBooks = `SELECT EXISTS(SELECT FROM recon_runs WHERE entity_id=$1 AND reference=$2),
 count(*)>0,coalesce(bool_or(sending_at<=statement_timestamp()-$4::interval),false),
 concat_ws('/',(SELECT count(*) FROM venue_orders WHERE entity_id=$1 AND venue=$3 AND state<>'PENDING_SEND'),
  (SELECT count(*) FROM hedge_reports WHERE entity_id=$1),
  (SELECT count(*) FROM venue_fills WHERE entity_id=$1 AND venue=$3),
  (SELECT string_agg(currency||'='||balance,',' ORDER BY account_key,currency) FROM ledger_accounts WHERE entity_id=$1 AND category='VENUE'))
 FROM venue_orders WHERE entity_id=$1 AND venue=$3 AND venue_account='demo' AND state IN ('SENDING','PARTIAL')`

	// A difference that was seen and is in no stored evidence leaves only this
	// count and the log. One row, one step per batch, read by the exporter.
	countUnconfirmed = `INSERT INTO lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-recon-unconfirmed',$1,'1',false)
 ON CONFLICT (name) DO UPDATE SET observed=excluded.observed,state=(lpmm_runtime_signals.state::bigint+1)::text`
)

func (r persistentService) venueBooks(ctx context.Context, reference string) (b venueBooks, err error) {
	err = pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readVenueBooks, issuer, reference, feed().Venue, reconStuck).Scan(&b.done, &b.open, &b.stuck, &b.state)
	})
	return b, err
}

// venueRecon compares the books with what the testnet itself says. No line of
// the evidence comes from this database.
type venueRecon struct{ persistentService }

// read stores one comparison per minute. Without evidence that belongs to the
// cut, every external item stays MISSING_EXTERNAL. A match is never assumed.
func (r venueRecon) read(ctx context.Context, now time.Time) (ops.Signal, error) {
	log := slog.With("batch", scheduledCut(now).Reference)
	seen, missing, err := r.compare(ctx, now, log)
	if len(seen) > 0 && ctx.Err() == nil {
		log = log.With("note", "本批曾看到差异", "differences", len(seen))
		r.unconfirmed(ctx, now, log)
	}
	if missing != nil && err == nil {
		if errors.Is(missing, cex.ErrTestnetHistory) {
			log.Error("测试网本批次的委托或成交超过分页上限，对账不能再取得证据，外部项会一直缺失，重试与重启都不能解除。停发后换新批次授权并建新库")
		} else {
			log.Warn("对账没有取得与截点一致的测试网证据，本批外部项记为缺失，下一分钟重取", "reason", reconReason(missing))
		}
		_, err = r.readReconciliation(ctx, now)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Error("对账读写主库失败，本批没有结果，下一分钟重做", "cause", err)
		}
		return reconSignal(now, err), err
	}
	return reconSignal(time.Now(), nil), nil
}

// compare returns why there is no evidence, or an error of the primary, or
// neither once the batch is stored. Differences that were seen and then got
// into no stored evidence are returned in every case.
func (r venueRecon) compare(ctx context.Context, now time.Time, log *slog.Logger) (seen []recon.Finding, missing, err error) {
	asking, cancel := context.WithTimeout(ctx, reconLimit)
	defer cancel()
	meta := scheduledCut(now)
	for try := 1; ; try++ {
		books, err := r.venueBooks(ctx, meta.Reference)
		if err != nil || books.done { // by a process before a restart within the same minute
			return seen, nil, err
		}
		reason := errOrderOpen
		if !books.open || books.stuck {
			var sheet recon.Sheet
			if sheet, reason = r.sandbox.Statement(asking, r.seeded); reason == nil {
				var found []recon.Finding
				found, reason = r.settle(ctx, meta, books, sheet, len(seen) > 0)
				switch {
				case reason == nil:
					return outcome(log, seen, found), nil, nil
				case errors.Is(reason, errUnconfirmed), errors.Is(reason, errOrderOpen):
					sighted(log, reason, sheet.Cursor, found)
					if len(found) > 0 {
						seen = found
					}
				case !errors.Is(reason, errBooksMoved):
					return seen, nil, reason
				}
			}
		}
		// Once an order is stuck, one look per batch is enough.
		if try == reconTries || books.stuck && errors.Is(reason, errOrderOpen) || errors.Is(reason, cex.ErrTestnetHistory) || r.sandbox.PausedUntil().After(time.Now()) {
			return seen, reason, ctx.Err()
		}
		select {
		case <-asking.Done():
			return seen, errAskingLong, ctx.Err()
		case <-time.After(reconPause):
		}
	}
}

// settle takes the cut, proves that the books are still those the exchange was
// asked for, and stores the comparison. The first sight of a difference stores
// nothing: the lists of the exchange can be behind its balances for a moment.
// Nor does a comparison while an order of ours is open, whatever it shows.
func (r venueRecon) settle(ctx context.Context, meta recon.Capture, books venueBooks, sheet recon.Sheet, seen bool) (found []recon.Finding, err error) {
	err = r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		report, err := compareCut(ctx, f, meta, func(cut recon.Cut) (recon.Sheet, error) {
			now, err := r.venueBooks(ctx, meta.Reference)
			if err == nil && now != books {
				err = errBooksMoved
			}
			sheet.Entity, sheet.CutUS = meta.Entity, cut.At.UnixMicro()
			return sheet, err
		})
		if err != nil {
			return err
		}
		found = slices.DeleteFunc(report.Findings, func(d recon.Finding) bool { return d.Source != sheet.Source })
		switch {
		case books.open:
			return errOrderOpen
		case !seen && len(found) > 0:
			return errUnconfirmed
		}
		return nil
	})
	return found, err
}

// sighted writes down what no table keeps. Our numbers and the exchange's are
// both here, the account, its keys and the signed questions are not.
func sighted(log *slog.Logger, reason error, cursor string, found []recon.Finding) {
	for i, d := range found {
		if i == reconLines {
			log.Warn("对账差异过多，其余不逐条写出", "differences", len(found), "evidence", cursor)
			return
		}
		log.Warn("对账看到差异，本次不入库", "reason", reason, "check", d.Check, "kind", d.Kind, "asset", d.Asset, "reference", d.Reference, "field", d.Field,
			"book", d.Expected, "exchange", d.Observed, "result", d.Reason, "evidence", cursor)
	}
}

// outcome says what became of the first sight once a comparison is stored. It
// returns what the stored one does not contain.
func outcome(log *slog.Logger, seen, found []recon.Finding) []recon.Finding {
	gone := slices.DeleteFunc(seen, func(d recon.Finding) bool {
		return slices.ContainsFunc(found, func(f recon.Finding) bool { return f.Key == d.Key })
	})
	if len(gone) > 0 {
		log.Warn("对账差异已消失", "vanished", len(gone), "stored", len(found))
	} else if len(found) > 0 {
		log.Warn("对账差异复核后仍在，已随证据入库", "stored", len(found))
	}
	return gone
}

func (r venueRecon) unconfirmed(ctx context.Context, now time.Time, log *slog.Logger) {
	err := pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, countUnconfirmed, now)
		return err
	})
	if err != nil {
		log.Error("未入库差异的次数没有记上，告警会少计这一批", "cause", err)
	}
}
