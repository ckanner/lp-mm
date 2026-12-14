package spot

import (
	"context"
	"math"
	"regexp"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

// WindowScope names the approved, synthetic venue connection.
// The rate window is shared across all symbols on the same egress.
// Account is the canonical alias before transport-specific namespacing.
type WindowScope struct {
	Venue, Egress, Batch, Account, Entity string
	Revision, UID                         int64
}

// WindowApproval is imported by the trusted simulation harness only.
// Expiry does not refund unknown work, release a ban, or rotate a batch.
type WindowApproval struct {
	Venue, Egress, Batch                   string
	Revision, FromUS, UntilUS              int64
	Raw, Weight, ReserveRaw, ReserveWeight int64
	Accounts                               []WindowAccount
}

type WindowAccount struct {
	Entity, Account    string
	UID, Orders, GapUS int64
}

// A trial reserves the whole five-call exercise before the first read.
type WindowUse struct {
	Kind, Reference string
}

// Windows commits admission before any external I/O. A positive ticket
// authorizes one operation. Check with zero verifies the active scope only.
// Finish persists a cooldown in milliseconds from database time, or -1
// for an indefinite stop. The bool is false if the result is no longer live.
type Windows interface {
	ClaimVenueWindow(context.Context, WindowScope, WindowUse) (int64, error)
	CheckVenueWindow(context.Context, WindowScope, int64) error
	CheckVenueInbound(context.Context, WindowScope) error
	FinishVenueWindow(context.Context, WindowScope, int64, int64) (bool, error)
	RetireVenueBatch(context.Context, WindowScope) error
}

const (
	maxQuota  = 1_000_000_000
	maxTimeUS = 253402300799999999 // 9999-12-31T23:59:59.999999Z
)

var windowName = regexp.MustCompile("^[a-zA-Z0-9_-]{1,32}$")

func validWindow(venue, egress, batch string, revision int64) bool {
	return venue == "binance-fixture" && windowName.MatchString(egress) && windowName.MatchString(batch) &&
		revision > 0 && revision < math.MaxInt64
}

func windowAccount(batch, alias string) bool {
	return windowName.MatchString(alias) && catalog.ValidSubject((WindowScope{Batch: batch, Account: alias}).ManagedAccount())
}

// Keep historical stand-alone replay keys and coordinated sends disjoint.
func (s WindowScope) ManagedAccount() string { return "windowed:" + s.Batch + ":" + s.Account }

func (s WindowScope) Valid() bool {
	return validWindow(s.Venue, s.Egress, s.Batch, s.Revision) &&
		catalog.ValidSubject(s.Entity) && windowAccount(s.Batch, s.Account) && s.UID > 0
}

func (a WindowApproval) Valid() bool {
	if !validWindow(a.Venue, a.Egress, a.Batch, a.Revision) || a.FromUS <= 0 || a.FromUS >= a.UntilUS || a.UntilUS > maxTimeUS ||
		a.Raw > maxQuota || a.Weight > maxQuota || a.ReserveRaw <= 0 || a.ReserveRaw > a.Raw ||
		a.ReserveWeight <= 0 || a.ReserveWeight > a.Weight || len(a.Accounts) == 0 || len(a.Accounts) > 128 {
		return false
	}
	names, ids := make(map[string]bool), make(map[int64]bool)
	for _, p := range a.Accounts {
		if !windowAccount(a.Batch, p.Account) || names[p.Account] || p.UID <= 0 || ids[p.UID] ||
			!catalog.ValidSubject(p.Entity) || p.Orders < 0 || p.Orders > maxQuota ||
			p.GapUS < 1 || p.GapUS > 86_400_000_000 {
			return false
		}
		names[p.Account], ids[p.UID] = true, true
	}
	return true
}

type WindowCost struct {
	Raw, Weight, Orders int64
	Protected           bool
}

// These are synthetic acceptance costs. Live exchange limits require an
// independently checked configuration. A caller never supplies its own cost.
func (u WindowUse) Cost() (WindowCost, bool) {
	switch u.Kind {
	case "NEW":
		return WindowCost{Raw: 1, Weight: 1, Orders: 1}, clientID.MatchString(u.Reference)
	case "TRIAL":
		return WindowCost{Raw: 5, Weight: 120, Orders: 2}, windowName.MatchString(u.Reference)
	case "CANCEL":
		return WindowCost{Raw: 1, Weight: 1, Protected: true}, u.Reference == ""
	case "LOOKUP":
		return WindowCost{Raw: 1, Weight: 4, Protected: true}, u.Reference == ""
	case "FILLS", "BALANCE":
		return WindowCost{Raw: 1, Weight: 20, Protected: true}, u.Reference == ""
	default:
		return WindowCost{}, false
	}
}
