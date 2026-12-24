// Package wire binds strict platform JSON to versioned messages. It never
// infers an accepted order or a balance from a syntactically valid message.
package wire

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

const maxBytes = 64 << 10
const timestamp = "2006-01-02T15:04:05.000Z"

var (
	ErrMessage = errors.New("交易消息格式不合法")
	identifier = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
	pair       = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$")
	revision   = regexp.MustCompile("^[1-9][0-9]{0,17}$")
)

type Precision struct{ Quantity, Price, Amount int }

func (p Precision) valid() bool {
	return p.Quantity >= 0 && p.Quantity <= amount.MaxScale &&
		p.Price >= 0 && p.Price <= amount.MaxScale &&
		p.Amount >= 0 && p.Amount <= amount.MaxScale
}

func (p Precision) money(instrument string) int {
	_, currency, _ := strings.Cut(instrument, "/")
	if scale, err := amount.FiatScale(currency); err == nil {
		return min(scale, p.Amount)
	}
	return p.Amount
}

// Marshal empty repeated fields as [] rather than allowing "missing" to
// masquerade as a completely consumed quote.
func Encode(message proto.Message) ([]byte, error) {
	b, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(message)
	if err != nil || len(b) > maxBytes {
		return nil, ErrMessage
	}
	return b, nil
}

// Parse the original bytes first. ProtoJSON detects duplicates (including
// escaped keys), unknown names, invalid UTF-8 and conflicting oneof members.
// Then disallow aliases, nulls and omitted non-optional fields of our dialect.
func decode(body []byte, message proto.Message) bool {
	if len(body) > maxBytes {
		return false
	}
	var keys map[string]any
	if json.Unmarshal(body, &keys) != nil {
		return false
	}
	if err := (protojson.UnmarshalOptions{RecursionLimit: 8}).Unmarshal(body, message); err != nil {
		return false
	}
	return canonical(keys, message.ProtoReflect().Descriptor())
}

func canonical(keys map[string]any, descriptor protoreflect.MessageDescriptor) bool {
	fields := descriptor.Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		raw, ok := keys[field.JSONName()]
		if !ok && field.HasPresence() {
			continue
		}
		if !ok || raw == nil {
			return false
		}
		if obj, nested := raw.(map[string]any); nested && !canonical(obj, field.Message()) {
			return false
		}
		delete(keys, field.JSONName())
	}
	return len(keys) == 0
}

func instrument(code, side string) bool {
	return pair.MatchString(code) && (side == "BUY" || side == "SELL")
}

func positive(v string, scale int) bool {
	_, err := amount.ParsePositive(v, scale)
	return err == nil
}

func instant(s string) bool {
	t, err := time.Parse(timestamp, s)
	return err == nil && t.Format(timestamp) == s
}

func DecodeQuoteRequest(body []byte, p Precision) (*trading.QuoteRequest, error) {
	q := new(trading.QuoteRequest)
	if !p.valid() || !decode(body, q) || !instrument(q.Pair, q.Side) {
		return nil, ErrMessage
	}
	switch v := q.RequestedSize.(type) {
	case *trading.QuoteRequest_Quantity:
		if !positive(v.Quantity, p.Quantity) {
			return nil, ErrMessage
		}
	case *trading.QuoteRequest_Amount:
		if !positive(v.Amount, p.money(q.Pair)) {
			return nil, ErrMessage
		}
	}
	return q, nil
}

func DecodeOrder(body []byte, p Precision) (*trading.OrderRequest, error) {
	m := new(trading.OrderRequest)
	if !p.valid() || !decode(body, m) || !identifier.MatchString(m.ClientOrderId) ||
		!identifier.MatchString(m.QuoteId) || !positive(m.Quantity, p.Quantity) || !positive(m.SeenPrice, p.Price) {
		return nil, ErrMessage
	}
	return m, nil
}

// The ladder is relative to the current remaining quantity. The quote service
// locks the original cumulative thresholds before deciding the price.
func depth(levels []*trading.Level, side string, remaining amount.Decimal, p Precision) bool {
	if len(levels) > 5 {
		return false
	}
	var last, price amount.Decimal
	for i, level := range levels {
		limit, err := amount.ParsePositive(level.Quantity, p.Quantity)
		if err != nil || limit.Cmp(last) <= 0 || limit.Cmp(remaining) > 0 {
			return false
		}
		next, err := amount.ParsePositive(level.Price, p.Price)
		if err != nil || i != 0 && (side == "BUY" && next.Cmp(price) < 0 || side == "SELL" && next.Cmp(price) > 0) {
			return false
		}
		last, price = limit, next
	}
	return last == remaining
}

func DecodeQuote(body []byte, p Precision) (*trading.Quote, error) {
	q := new(trading.Quote)
	if !decode(body, q) || !validQuote(q, p) {
		return nil, ErrMessage
	}
	return q, nil
}

func validQuote(q *trading.Quote, p Precision) bool {
	if !p.valid() || !identifier.MatchString(q.QuoteId) || !instrument(q.Pair, q.Side) ||
		!revision.MatchString(q.Revision) || !instant(q.ServerTime) || !instant(q.ExpiresAt) {
		return false
	}
	used, e1 := amount.Parse(q.UsedQuantity, p.Quantity)
	remaining, e2 := amount.Parse(q.RemainingQuantity, p.Quantity)
	maximum, e3 := amount.ParsePositive(q.MaxQuantity, p.Quantity)
	total, e4 := used.Add(remaining)
	if errors.Join(e1, e2, e3, e4) != nil || used.Cmp(maximum) > 0 || remaining.Sign() != 0 && total != maximum ||
		!depth(q.Levels, q.Side, remaining, p) {
		return false
	}
	return true
}

func DecodeReceipt(body []byte, p Precision) (*trading.OrderReceipt, error) {
	r := new(trading.OrderReceipt)
	if !p.valid() || !decode(body, r) || !identifier.MatchString(r.ClientOrderId) ||
		!identifier.MatchString(r.OrderId) || !identifier.MatchString(r.FillId) || !identifier.MatchString(r.QuoteId) ||
		!revision.MatchString(r.Revision) || !instrument(r.Pair, r.Side) || !instant(r.FilledAt) ||
		!positive(r.Price, p.Price) || !positive(r.Amount, p.money(r.Pair)) {
		return nil, ErrMessage
	}
	used, e1 := amount.Parse(r.UsedQuantity, p.Quantity)
	remaining, e2 := amount.Parse(r.RemainingQuantity, p.Quantity)
	quantity, e3 := amount.ParsePositive(r.Quantity, p.Quantity)
	if errors.Join(e1, e2, e3) != nil || quantity.Cmp(used) > 0 || !depth(r.RemainingLevels, r.Side, remaining, p) {
		return nil, ErrMessage
	}
	return r, nil
}

// Private risk decisions never cross this boundary.
func Status(code string) int {
	switch code {
	case "INVALID_REQUEST", "INVALID_AMOUNT":
		return 400
	case "UNAUTHENTICATED":
		return 401
	case "FORBIDDEN":
		return 403
	case "NOT_FOUND":
		return 404
	case "PRICE_CHANGED", "INSUFFICIENT_REMAINING":
		return 409
	case "QUOTE_EXPIRED":
		return 410
	case "MARKET_CLOSED", "LIMIT_EXCEEDED", "NO_QUOTE", "INVENTORY_UNKNOWN":
		return 422
	case "RATE_LIMITED":
		return 429
	case "RESULT_UNKNOWN":
		return 503
	}
	return 0
}

func DecodeProblem(status int, body []byte, precision Precision) (*trading.Problem, error) {
	p := new(trading.Problem)
	if !decode(body, p) || !identifier.MatchString(p.RequestId) || status == 0 || status != Status(p.Code) {
		return nil, ErrMessage
	}
	if (status == 409) != (p.CurrentQuote != nil) || p.CurrentQuote != nil && !validQuote(p.CurrentQuote, precision) {
		return nil, ErrMessage
	}
	return p, nil
}
