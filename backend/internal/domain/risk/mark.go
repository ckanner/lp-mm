package risk

import (
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Mark is one unit of a base asset in US dollars as both sides of an observed
// market see it. A long position is worth the bid, a short one costs the ask.
// A mark always names its source. The zero value has no price and no use.
type Mark struct {
	Long, Short amount.Decimal
	Source      string
	Version     int64
	At          time.Time
}

func (m Mark) Valid() bool {
	return m.Long.Sign() > 0 && m.Short.Cmp(m.Long) >= 0 && bounded(m.Long, m.Short) && m.Source != "" && m.Version > 0 && m.At.UnixMicro() > 0
}

// For picks the side on which a position of this sign has to be closed.
func (m Mark) For(net amount.Decimal) amount.Decimal {
	if net.Sign() < 0 {
		return m.Short
	}
	return m.Long
}
