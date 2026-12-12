// Package fx describes the receive-only market data profile used for local
// FIX replay. It contains no credentials, broker connection or execution port.
package fx

import (
	"math"
	"regexp"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

var compID = regexp.MustCompile("^[A-Z][A-Z0-9_-]{0,31}$")

// Binding pins one dedicated, incoming FIX session to one directional pair.
type Binding struct {
	market.Source
	Sender, Target string
}

func (b Binding) Valid() bool {
	if !b.Source.Valid() || !compID.MatchString(b.Sender) || !compID.MatchString(b.Target) || b.Sender == b.Target {
		return false
	}
	switch b.Pair {
	case "EUR/USD", "GBP/USD", "AUD/USD", "USD/JPY", "USD/CAD", "USD/CHF", "USD/HKD", "USD/SGD":
		return true
	default:
		return false
	}
}

const (
	Logon     = "A"
	Heartbeat = "0"
	GapFill   = "4"
	Snapshot  = "W"
	Logout    = "5"
)

// Quantity is in the FX base currency. Price is quote currency per one base.
// Only Snapshot carries levels; administrative frames cannot refresh prices.
type Event struct {
	Binding
	Generation, Sequence, Next int64
	Kind                       string
	SentAt                     time.Time
	Bids, Asks                 []market.Level
}

func (e Event) Book() market.Snapshot {
	return market.Snapshot{Source: e.Source, Session: e.Generation, Version: e.Sequence, At: e.SentAt, Bids: e.Bids, Asks: e.Asks}
}

func (e Event) Valid() bool {
	if !e.Binding.Valid() || e.Generation <= 0 || e.Sequence <= 0 || e.Next <= e.Sequence || e.Next > math.MaxInt32 ||
		e.SentAt.UnixMicro() <= 0 || e.SentAt.Nanosecond()%1000 != 0 {
		return false
	}
	if e.Kind == Snapshot {
		return e.Next == e.Sequence+1 && e.Book().Complete(20)
	}
	if len(e.Bids) != 0 || len(e.Asks) != 0 {
		return false
	}
	switch e.Kind {
	case Logon, Heartbeat, Logout:
		return e.Next == e.Sequence+1
	case GapFill:
		return e.Next > e.Sequence+1
	default:
		return false
	}
}
