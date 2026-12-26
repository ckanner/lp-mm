package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/convert"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

const (
	// lateCommit is shorter than the half second for which wallet_convert_register
	// lets a row of the market run out behind a write. A commit may take longer, and
	// then the fence moves on its own.
	lateCommit = 400 * time.Millisecond
	// lateNotice is how long the market may wait for that.
	lateNotice = time.Second
)

// ConvertPrice is what a quote is made from, and what it has to name.
type ConvertPrice struct {
	Terms                                        convert.Terms
	Seen                                         market.Peg
	Policy, Halt, Fence, MarketSession, Sequence int64
}

// Source and Version name the price in a quote. The number of a range starts
// again with the process that observes it, so the session belongs to it.
func (p ConvertPrice) Source() string {
	return "peg:" + strings.ReplaceAll(p.Seen.Sources, ",", "/")
}

func (p ConvertPrice) Version() string {
	return strconv.FormatInt(p.MarketSession, 10) + "." + strconv.FormatInt(p.Seen.Version, 10)
}

// ConvertPrice reads the price together with its fence, or says that there is none.
func (f *Facts) ConvertPrice(ctx context.Context, entity string, side convert.Side) (ConvertPrice, error) {
	r, err := f.q.ConvertPrice(ctx, db.ConvertPriceParams{EntityID: entity, Pair: market.StableDollar, Side: string(side)})
	if errors.Is(err, pgx.ErrNoRows) {
		return ConvertPrice{}, orders.ErrUnavailable
	}
	if err != nil {
		return ConvertPrice{}, err
	}
	out := ConvertPrice{Terms: convert.Terms{PriceScale: int(r.PriceScale)}, Policy: r.Version, Halt: r.HaltVersion, Fence: r.FenceVersion, MarketSession: r.Generation, Sequence: r.SequenceNo}
	var stored storedLevels
	bad := json.Unmarshal(r.Peg, &stored.Peg)
	var e [5]error
	out.Seen, e[0] = stored.peg()
	out.Terms.Spread, e[1] = amount.Parse(r.SpreadRate, amount.MaxScale)
	out.Terms.Fee, e[2] = amount.Parse(r.FeeRate, amount.MaxScale)
	out.Terms.Min, e[3] = amount.Parse(r.MinFrom, amount.MaxScale)
	out.Terms.Max, e[4] = amount.Parse(r.MaxFrom, amount.MaxScale)
	if bad = errors.Join(append(e[:], bad)...); bad != nil {
		return ConvertPrice{}, errors.Join(ErrInvalid, bad)
	}
	return out, nil
}

// lateMarket moves the fences on after a slow commit, or after one for which that has
// failed so often before. Its failure is counted and goes no further than the log,
// because nothing that concerns conversions may stop the market. The next book makes
// up for it. A market on which no terms depend has lost nothing.
func (s *Store) lateMarket(ctx context.Context, key market.Source, took time.Duration, before int) {
	about := []any{"venue", key.Venue, "pair", key.Pair, "took", took.Round(time.Millisecond)}
	ctx, cancel := context.WithTimeout(ctx, lateNotice)
	defer cancel()
	var moved int32
	if err := s.WithinFacts(ctx, func(f *Facts) (err error) {
		moved, err = f.q.MarkMarketLate(ctx, db.MarkMarketLateParams{Venue: key.Venue, Symbol: key.Pair})
		return err
	}); err != nil {
		s.late.Store(key, before+1)
		slog.ErrorContext(ctx, "行情提交过慢，兑换围栏没有登记，下次写行情时补记", append(about, "failures", before+1, "error", err)...)
		return
	}
	s.late.Delete(key)
	if moved > 0 {
		slog.WarnContext(ctx, "行情提交过慢，此前的兑换报价作废", append(about, "fences", moved)...)
	}
}

// busy names a lock that was not given in time. The transaction is over then.
func busy(err error) error {
	if refused, ok := errors.AsType[*pgconn.PgError](err); ok && refused.Code == "55P03" {
		return classify(err)
	}
	return err
}

// convertIntent is the whole request of the customer. The amounts are those of the
// quote.
func convertIntent(key []byte, entity, account, number, quote string) []byte {
	return keyed(key, "convert intent", entity, account, number, quote)
}

func (s *WalletAuth) rekeyConversion(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextConvertOrderKey(ctx, db.NextConvertOrderKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	of := func(key []byte) []byte {
		return convertIntent(key, s.entity, row.WalletAccountID, row.ClientOrderID, row.QuoteID)
	}
	if !s.matches(row.IntentHmacKeyVersion, row.IntentHmac, of) {
		return row.OrderID, nil, nil
	}
	return row.OrderID, []int64{1}, f.q.RekeyConvertOrder(ctx, db.RekeyConvertOrderParams{EntityID: s.entity, OrderID: row.OrderID, KeyVersion: s.vault.current, IntentHmac: of(s.vault.keys[s.vault.current].digest)})
}
