package spot

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// ValidStatus checks the consistency of the order summary only. Matching
// trade details are independently required before applying any release.
func ValidStatus(e venue.Evidence) bool {
	o := e.Order
	if (e.OrderID == "" || e.Refusal != (venue.Refusal{})) && e.Proof() == "" || e.At.IsZero() || !positive(o.Quantity) || !positive(o.Limit) ||
		(o.Side != venue.Buy && o.Side != venue.Sell) || !scalar(e.Filled) || e.Filled.Cmp(o.Quantity) > 0 {
		return false
	}
	switch e.State {
	case venue.Accepted:
		return e.Filled.Sign() == 0
	case venue.Partial:
		return e.Filled.Sign() > 0 && e.Filled.Cmp(o.Quantity) < 0
	case venue.Filled:
		return e.Filled == o.Quantity
	case venue.Canceled:
		return e.Filled.Cmp(o.Quantity) < 0
	case venue.Rejected:
		return e.Filled.Sign() == 0 && e.Reason != ""
	default:
		return false
	}
}

// Reconcile validates one original order. Trade IDs are unique only within
// venue, account/batch and symbol. Cross-order uniqueness is enforced in PG.
func Reconcile(o venue.Order, e venue.Evidence, fills []venue.Fill) ([]venue.Fill, error) {
	if o != e.Order || e.Refusal != (venue.Refusal{}) || !ValidStatus(e) {
		return nil, venue.ErrConflict
	}
	seen := make(map[string]venue.Fill, len(fills))
	unique := make([]venue.Fill, 0, len(fills))
	var total amount.Decimal
	for _, f := range fills {
		if f.Key != o.Key || f.OrderID != e.OrderID || f.TradeID == "" || f.At.IsZero() ||
			!positive(f.Price) || !positive(f.Quantity) || !scalar(f.Fee) ||
			(f.Fee.Sign() != 0 && !code.MatchString(f.FeeAsset)) ||
			(o.Side == venue.Buy && f.Price.Cmp(o.Limit) > 0) || (o.Side == venue.Sell && f.Price.Cmp(o.Limit) < 0) {
			return nil, venue.ErrConflict
		}
		f.At = f.At.UTC()
		if old, found := seen[f.TradeID]; found {
			if old != f {
				return nil, venue.ErrConflict
			}
			continue
		}
		seen[f.TradeID] = f
		unique = append(unique, f)
		var err error
		total, err = total.Add(f.Quantity)
		if err != nil || total.Cmp(e.Filled) > 0 {
			return nil, venue.ErrConflict
		}
	}
	if total != e.Filled {
		return nil, venue.ErrUnknown
	}
	return unique, nil
}

// Recover has no Sender. Manual disabling and closed trading hours do not
// prevent looking up an outstanding order from its original account batch.
func (r Route) Recover(ctx context.Context, reader venue.OrderLookup, o venue.Order) (venue.Evidence, []venue.Fill, error) {
	unknown := venue.Evidence{Order: o}
	if !r.allows(o.Key, true) || o.Key.ClientID == "" {
		return unknown, nil, venue.ErrUnavailable
	}
	e, err := reader.Lookup(ctx, o.Key)
	if err != nil {
		return unknown, nil, err
	}
	if e.State == venue.Unknown {
		return unknown, nil, venue.ErrUnknown
	}
	fills, err := reader.Fills(ctx, o.Key)
	if err != nil {
		return unknown, nil, err
	}
	unique, err := Reconcile(o, e, fills)
	if err != nil {
		return unknown, nil, err
	}
	return e, unique, nil
}
