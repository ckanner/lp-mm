package books

import (
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var (
	ErrRecord = errors.New("inconsistent book projection")
	currency  = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
	kind      = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,63}$")
	ledger    = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$")
)

func ValidCurrency(v string) bool { return currency.MatchString(v) }
func ValidKind(v string) bool     { return kind.MatchString(v) }
func ValidLedger(v string) bool   { return ledger.MatchString(v) }

type Posting struct {
	ID, AtUS, Reverses, ReversedBy int64
	LineCount                      int
	Kind                           string
	Cash, Allocated, Reserved      bool
	Entries                        []Entry
	Links                          []Link
	LinkCount                      int64
}

func postedID(id int64, cash bool) string {
	if id == 0 {
		return ""
	}
	prefix := "J-"
	if cash {
		prefix = "J-CASH-"
	}
	return prefix + strconv.FormatInt(id, 10)
}

func (p Posting) source() string {
	switch p.Kind {
	case "CLIENT_TRADE":
		return "CUSTOMER"
	case "VENUE_FILL":
		return "HEDGE"
	case "ALLOCATION":
		return "SETTLEMENT"
	case "REVERSAL":
		return "CORRECTION"
	}
	if p.Cash {
		return "MOVEMENT"
	}
	return "LEDGER"
}

func (p Posting) reason(authorized bool) string {
	switch {
	case p.Reverses != 0:
		return "REVERSAL"
	case p.ReversedBy != 0:
		return "ALREADY_REVERSED"
	case !p.Cash || p.source() != "MOVEMENT":
		return "UNSUPPORTED"
	case p.Allocated:
		return "ALLOCATED"
	case p.Reserved:
		return "RESERVED"
	case !authorized:
		return "FORBIDDEN"
	}
	return ""
}

func stamp(us int64) string { return time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000Z") }

// Project verifies the line count and independently nets each currency.
// There are no cross-currency conversions in a trial balance.
func (p Posting) Project(authorized bool) (Journal, error) {
	if p.ID <= 0 || p.AtUS <= 0 || !ValidKind(p.Kind) || p.LineCount < 2 || p.LineCount != len(p.Entries) ||
		p.Reverses < 0 || p.ReversedBy < 0 || p.Reverses == p.ID || p.ReversedBy == p.ID ||
		(p.Reverses != 0) != (p.Kind == "REVERSAL") || p.Reverses != 0 && p.ReversedBy != 0 || p.Links == nil {
		return Journal{}, ErrRecord
	}
	totals := map[string]amount.Decimal{}
	for _, e := range p.Entries {
		x, err := amount.ParseSigned(e.Amount, amount.MaxScale)
		sideOK := e.Side == "D" && x.Sign() > 0 || e.Side == "C" && x.Sign() < 0
		if err != nil || !sideOK || !ValidCategory(e.Category) || !ValidCurrency(e.Currency) || !ValidLedger(e.LedgerKey) {
			return Journal{}, ErrRecord
		}
		// At most int32 lines of 38 digits fit within Decimal's working precision.
		totals[e.Currency], _ = totals[e.Currency].Add(x)
	}
	for _, n := range totals {
		if n.Sign() != 0 {
			return Journal{}, ErrRecord
		}
	}
	reason := p.reason(authorized)
	x := Journal{ID: postedID(p.ID, p.Cash), Kind: p.Kind, Status: "POSTED", At: stamp(p.AtUS), Source: p.source(), Version: "1",
		Reversible: reason == "", BlockedReason: reason, Reverses: postedID(p.Reverses, p.Cash), ReversedBy: postedID(p.ReversedBy, p.Cash),
		Links: p.Links, Entries: p.Entries}
	if p.ReversedBy != 0 {
		x.Status, x.Version = "REVERSED", "2"
	}
	return x, nil
}
