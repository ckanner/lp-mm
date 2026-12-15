package pricing

import (
	"math/big"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// BestReference chooses one whole, fresh book for a reference feed. It
// compares gross round-trip amounts at identical size, without exchange
// fees or inventory. It must not be used to select an execution venue.
func BestReference(books []market.Snapshot, key market.Source, target amount.Decimal, now time.Time, ttl time.Duration) (market.Snapshot, bool) {
	var best market.Snapshot
	var spread *big.Rat
	for _, b := range books {
		if target.Sign() <= 0 || b.Source != key || b.Origin == "" || !b.Complete(5) ||
			b.At.After(now) || now.Sub(b.At) >= ttl || (!b.ValidUntil.IsZero() && !now.Before(b.ValidUntil)) {
			continue
		}
		q := rat(target)
		bid, buyable := consume(b.Bids, q, false)
		ask, sellable := consume(b.Asks, q, false)
		if !buyable || !sellable {
			continue
		}
		gap := ask.Sub(ask, bid)
		if spread == nil || gap.Cmp(spread) < 0 || (gap.Cmp(spread) == 0 && b.Origin < best.Origin) {
			best, spread = b, gap
		}
	}
	return best, spread != nil
}
