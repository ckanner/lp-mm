package desk

import (
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Only recognized business rejections can be exposed as definitive answers.
// All other failures (including an uncertain commit) require an original-ID read.
func Rejection(err error) string {
	var conflict *orders.Conflict
	switch {
	case errors.As(err, &conflict) && (conflict.Code == "PRICE_CHANGED" || conflict.Code == "INSUFFICIENT_REMAINING"):
		return conflict.Code
	case errors.Is(err, orders.ErrInvalid):
		return "INVALID_REQUEST"
	case errors.Is(err, orders.ErrForbidden):
		return "FORBIDDEN"
	case errors.Is(err, orders.ErrMissing):
		return "NOT_FOUND"
	case errors.Is(err, orders.ErrExpired):
		return "QUOTE_EXPIRED"
	case errors.Is(err, orders.ErrClosed):
		return "MARKET_CLOSED"
	case errors.Is(err, orders.ErrLimit):
		return "LIMIT_EXCEEDED"
	case errors.Is(err, orders.ErrInventory): // Before the general case it wraps.
		return "INVENTORY_UNKNOWN"
	case errors.Is(err, orders.ErrUnavailable):
		return "NO_QUOTE"
	}
	return ""
}
