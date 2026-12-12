package broker

import (
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	Admin  = "A"
	Resend = "2"
	Submit = "D"
	Status = "H"
	Exec   = "8"
)

// Outbound is returned only after committing the outgoing sequence and,
// for D, its unique order and reservation. It carries no session secrets.
type Outbound struct {
	Session
	Sequence    int64
	Kind        string
	SentAt      time.Time
	First, Last int64
	Order       venue.Order
}

func (s Session) owns(o venue.Order) bool {
	base, quote, _ := strings.Cut(s.Pair, "/")
	value, e := o.Quantity.Mul(o.Limit)
	_, price := amount.ParsePositive(o.Limit.String(), amount.MaxScale)
	return o.Key.Venue == s.Venue && o.Key.Account == s.Alias && o.Key.Pair == s.Pair && token.MatchString(o.Key.ClientID) &&
		(o.Side == venue.Buy || o.Side == venue.Sell) && o.Quantity.Sign() > 0 && cash(base, o.Quantity) && price == nil && e == nil && cash(quote, value)
}

func (x Outbound) Valid() bool {
	if !x.Session.Valid() || x.Sequence <= 0 || x.Sequence >= math.MaxInt32 || !instant(x.SentAt) {
		return false
	}
	switch x.Kind {
	case Admin:
		return x.First == 0 && x.Last == 0 && x.Order == (venue.Order{})
	case Resend:
		return x.First > 0 && x.Last >= x.First && x.Last < math.MaxInt32 && x.Order == (venue.Order{})
	case Submit, Status:
		return x.First == 0 && x.Last == 0 && x.owns(x.Order)
	default:
		return false
	}
}

type Report struct {
	venue.Evidence
	ExecID, Type                      string
	Last, Price, Fee, Leaves, Average amount.Decimal
}

func (r Report) Key() string { return r.At.UTC().Format("20060102") + "-" + r.ExecID }

// The session envelope is intentionally excluded. PossDup and re-sent
// ExecutionReports must reproduce the exact same business fact.
func (r Report) Digest() []byte {
	fields := []string{r.Order.Key.ClientID, r.Order.Key.Account, r.Order.Key.Venue, r.Order.Key.Pair, string(r.Order.Side),
		r.Order.Quantity.String(), r.Order.Limit.String(), r.OrderID, r.Key(), r.Type, string(r.State), r.Reason, r.Filled.String(),
		r.Last.String(), r.Price.String(), r.Fee.String(), r.Leaves.String(), r.Average.String()}
	h := sha256.Sum256([]byte(fmt.Sprintf("%q/%d", fields, r.At.UnixMicro())))
	return h[:]
}

func (r Report) Valid(s Session) bool {
	if !s.Valid() || !s.owns(r.Order) || !instant(r.At) || !token.MatchString(r.OrderID) || r.OrderID == "NONE" || r.OrderID == "0" ||
		!token.MatchString(r.ExecID) || (r.ExecID == "0") != (r.Type == "I") || r.Refusal != (venue.Refusal{}) {
		return false
	}
	base, quote, _ := strings.Cut(s.Pair, "/")
	left, _ := r.Order.Quantity.Sub(r.Filled)
	if !cash(base, r.Filled) || r.Filled.Sign() < 0 || left.Sign() < 0 || !cash(base, r.Leaves) || r.Leaves.Sign() < 0 ||
		(r.Filled.Sign() == 0) != (r.Average.Sign() == 0) || r.Average.Sign() < 0 ||
		r.State.Terminal() && r.Leaves.Sign() != 0 || !r.State.Terminal() && r.Leaves != left {
		return false
	}
	if r.Type != "F" && (r.Last.Sign() != 0 || r.Price.Sign() != 0 || r.Fee.Sign() != 0) {
		return false
	}
	if r.State != venue.Rejected && r.Reason != "" {
		return false
	}
	switch r.State {
	case venue.Accepted:
		return r.Filled.Sign() == 0 && (r.Type == "0" || r.Type == "I")
	case venue.Canceled:
		return left.Sign() > 0 && (r.Type == "4" || r.Type == "C" || r.Type == "I")
	case venue.Rejected:
		return r.Filled.Sign() == 0 && r.Reason == "LIMIT" && (r.Type == "8" || r.Type == "I")
	case venue.Partial, venue.Filled:
		if r.Filled.Sign() == 0 || (r.State == venue.Filled) != (left.Sign() == 0) {
			return false
		}
		if r.Type == "I" {
			return true
		}
		value, e := r.Last.Mul(r.Price)
		_, p := amount.ParsePositive(r.Price.String(), amount.MaxScale)
		return r.Type == "F" && r.Last.Sign() > 0 && r.Last.Cmp(r.Filled) <= 0 && cash(base, r.Last) && r.Fee.Sign() >= 0 && cash(quote, r.Fee) &&
			p == nil && e == nil && cash(quote, value) && (r.Order.Side == venue.Buy && r.Price.Cmp(r.Order.Limit) <= 0 || r.Order.Side == venue.Sell && r.Price.Cmp(r.Order.Limit) >= 0)
	default:
		return false
	}
}

type Inbound struct {
	Session
	Kind             string
	Sequence         int64
	SentAt, Original time.Time
	Report           Report
}

func (e Inbound) Valid() bool {
	if !e.Session.Valid() || e.Sequence <= 0 || e.Sequence >= math.MaxInt32 || !instant(e.SentAt) {
		return false
	}
	if e.Kind == Admin {
		return e.Original.IsZero() && e.Report == (Report{})
	}
	origin := e.SentAt
	if !e.Original.IsZero() {
		origin = e.Original
	}
	return e.Kind == Exec && instant(origin) && !origin.After(e.SentAt) && !e.Report.At.After(origin) && e.Report.Valid(e.Session)
}

// Resolve requires the complete existing fill history. A cumulative status
// never creates a missing fill or releases an unexplained remainder.
type Prior struct {
	Order                       venue.Order
	Remote                      string
	State                       venue.State
	Filled, Value, Fees, FeeCap amount.Decimal
	Claimed                     time.Time
}

// The replay profile carries AvgPx (6) to 18 places, ties to even.
// Compare only once at that scale. Never reconstruct cash from AvgPx:
// authoritative value and fees are the sum of the exact individual fills.
func matchesAverage(value, quantity, reported amount.Decimal) bool {
	if quantity.Sign() == 0 {
		return value.Sign() == 0 && reported.Sign() == 0
	}
	expected, err := value.Div(quantity, 18, amount.HalfEven)
	return err == nil && expected == reported
}

func (r Report) Resolve(p Prior) (venue.Fill, bool) {
	if r.Order != p.Order || r.At.Before(p.Claimed) || p.Remote != "" && r.OrderID != p.Remote ||
		p.State.Terminal() && r.State != p.State || r.State == venue.Rejected && p.State != venue.Unknown && (r.Type != "I" || p.State != venue.Rejected) {
		return venue.Fill{}, false
	}
	sum, _ := p.Filled.Add(r.Last)
	value, _ := r.Last.Mul(r.Price)
	value, _ = value.Add(p.Value)
	fees, _ := p.Fees.Add(r.Fee)
	if sum != r.Filled || !matchesAverage(value, sum, r.Average) || fees.Cmp(p.FeeCap) > 0 ||
		r.Type == "I" && r.State != p.State && r.State != venue.Accepted {
		return venue.Fill{}, false
	}
	if r.Type != "F" {
		return venue.Fill{}, true
	}
	_, quote, _ := strings.Cut(r.Order.Key.Pair, "/")
	if r.Fee.Sign() == 0 {
		quote = ""
	}
	return venue.Fill{Key: r.Order.Key, OrderID: r.OrderID, TradeID: r.Key(), Quantity: r.Last, Price: r.Price, Fee: r.Fee, FeeAsset: quote, At: r.At}, true
}
