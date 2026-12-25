package walletrecon

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// skew is how far a provider's clock may be ahead, as in migration 00043.
const skew = 5 * time.Minute

// Kind says what moved, as in ports.TransferKind. What was paid and what the channel
// took for it are separate kinds and never make up for each other.
type Kind string

const (
	Deposit      Kind = "DEPOSIT"
	Payout       Kind = "PAYOUT"
	PayoutReturn Kind = "PAYOUT_RETURN"
	ChannelCost  Kind = "CHANNEL_COST"

	// Figures of the coverage check.
	Trial     Kind = "TRIAL"
	Entries   Kind = "ENTRIES"
	Existence Kind = "EXISTENCE"
	Covered   Kind = "COVERAGE"
)

// inward is the direction in which a kind moves the balance. Zero is no movement.
func (k Kind) inward() int {
	switch k {
	case Deposit, PayoutReturn:
		return 1
	case Payout, ChannelCost:
		return -1
	}
	return 0
}

// Place is where a line without a document arrived.
type Place string

const (
	Elsewhere Place = ""
	Platform  Place = "PLATFORM" // An address or account registered as the platform's own.
	Internal  Place = "INTERNAL" // From one vault of the platform to another.
)

// Limits are the published numbers. One that is not set allows nothing.
type Limits struct {
	Version   int64
	Statement time.Duration // The oldest outside figure that still counts.
	Window    time.Duration // How late after the end of the day its cut may be.
	Pending   map[Reason]time.Duration
}

// Round is one snapshot of the books, which all three checks share. DayEnd is set only
// for the closing of a business day.
type Round struct {
	CutAt, DayEnd time.Time
	Limits        Limits
}

func (r Round) closing() bool { return !r.DayEnd.IsZero() }

func within(age, limit time.Duration) bool { return limit > 0 && age >= -skew && age <= limit }

// Book is one ledger account of the wallet. Used tells an account that has entries
// from one that was only opened.
type Book struct {
	Pool
	Balance amount.Decimal
	Used    bool
}

// Outside is the newest balance that a completely read cut confirmed. At a closing it
// is that of the first complete cut after the end of the day.
type Outside struct {
	Pool
	// Posted already contains the other two, which are nil if not reported.
	Posted          amount.Decimal
	Held, InTransit *amount.Decimal
	Cut             int64
	Completed       int64 // The last cut read to its end, which is newer at a closing.
	Snapshot        int64
	AsOf            time.Time
	// What the account held before its first line, until two people have registered it.
	Opening amount.Decimal
	Step    *Step
}

// Step leads from the cut before to this one.
type Step struct{ Posted, Listed amount.Decimal }

// Line is one external movement. Cut is the first cut that listed it as posted, and
// zero while none has. Amount has no sign.
type Line struct {
	Pool
	ID      int64
	Kind    Kind
	Amount  amount.Decimal
	Cut     int64
	At      time.Time
	Subject string // The document it belongs to, if one was found.
	Payout  string // The payout number that came with it.
	Place   Place
}

// Document is what the books have for one source document in one pool, with the sign
// it has in the balance. Documents whose lines and entries agree may be left out:
// one that is left out wrongly shows up as a gap.
type Document struct {
	Pool
	Kind    Kind
	Subject string
	Booked  amount.Decimal
	At      time.Time // When it was booked.
	Pending Reason    // Why a posted deposit is not booked yet: KYT_PENDING or CONFIRMING_LAG.
	Dispute Reason    // DIVERGENT or OVERPAID, once somebody has to decide.
}

type Input struct {
	Channels  []Channel
	Books     []Book
	Outside   []Outside
	Lines     []Line
	Documents []Document
}

type group struct {
	Pool
	kind    Kind
	subject string
	id      int64 // Only of a line without a document.
}

func (a group) compare(b group) int {
	return cmp.Or(a.Pool.compare(b.Pool), strings.Compare(string(a.kind), string(b.kind)), strings.Compare(a.subject, b.subject), cmp.Compare(a.id, b.id))
}

func (l Line) group() group {
	if l.Subject == "" {
		return group{l.Pool, l.Kind, "", l.ID}
	}
	return group{l.Pool, l.Kind, l.Subject, 0}
}

func unique[T any, K comparable](rows []T, key func(T) K) (map[K]T, error) {
	all := make(map[K]T, len(rows))
	for _, r := range rows {
		all[key(r)] = r
	}
	if len(all) != len(rows) {
		return nil, ErrInvalid
	}
	return all, nil
}

func (in Input) valid() bool {
	for _, b := range in.Books {
		if !exact(b.Currency, b.Balance) {
			return false
		}
	}
	for _, o := range in.Outside {
		for _, v := range []*amount.Decimal{&o.Posted, &o.Opening, o.Held, o.InTransit} {
			if v != nil && !exact(o.Currency, *v) {
				return false
			}
		}
		if o.Cut < 1 || o.Completed < o.Cut || o.AsOf.IsZero() || o.Step != nil && (!exact(o.Currency, o.Step.Posted) || !exact(o.Currency, o.Step.Listed)) {
			return false
		}
	}
	for _, l := range in.Lines {
		if l.ID < 1 || l.Kind.inward() == 0 || !exact(l.Currency, l.Amount) || l.Amount.Sign() <= 0 || l.Cut < 0 || l.At.IsZero() ||
			!slices.Contains([]Place{Elsewhere, Platform, Internal}, l.Place) {
			return false
		}
	}
	for _, d := range in.Documents {
		if d.Subject == "" || d.Kind.inward() == 0 || !exact(d.Currency, d.Booked) || d.Booked.Sign() != 0 && d.At.IsZero() ||
			!slices.Contains([]Reason{"", KYTPending, ConfirmingLag}, d.Pending) || !slices.Contains([]Reason{"", Divergent, Overpaid}, d.Dispute) {
			return false
		}
	}
	return true
}

// Compare makes the bank or the custody check. It says NOT_CONFIGURED only if neither
// the settings nor the books nor the outside know of any such pool.
func Compare(r Round, check Check, in Input) (Outcome, error) {
	if check != Bank && check != Custody || r.CutAt.IsZero() || r.CutAt.Before(r.DayEnd) || !in.valid() {
		return Outcome{}, ErrInvalid
	}
	pools, err := in.expected(check)
	if err != nil {
		return Outcome{}, err
	}
	books, e1 := unique(in.Books, func(b Book) Pool { return b.Pool })
	outside, e2 := unique(in.Outside, func(o Outside) Pool { return o.Pool })
	documents, e3 := unique(in.Documents, func(d Document) group { return group{d.Pool, d.Kind, d.Subject, 0} })
	_, e4 := unique(in.Lines, func(l Line) int64 { return l.ID })
	if err := cmp.Or(e1, e2, e3, e4); err != nil {
		return Outcome{}, err
	}
	lines := map[group][]Line{}
	for key := range documents {
		lines[key] = nil
	}
	for _, l := range in.Lines {
		lines[l.group()] = append(lines[l.group()], l)
	}
	groups := map[Pool][]group{}
	for key := range lines {
		groups[key.Pool] = append(groups[key.Pool], key)
	}
	configured := map[Pool]bool{}
	for _, c := range in.Channels {
		for _, p := range c.pools() {
			configured[p] = true
		}
	}

	var m maths
	var items []Item
	known := false
	for _, p := range pools {
		book, out := books[p], outside[p]
		known = known || configured[p] || book.Used || book.Balance.Sign() != 0 || out.Cut > 0 || len(groups[p]) > 0
		account := Item{Level: PoolLevel, Pool: p, Book: &book.Balance, Held: out.Held, InTransit: out.InTransit, State: Matched, Snapshot: out.Snapshot, Cut: out.Cut, AsOf: out.AsOf}
		if account.Reason = r.unusable(p, out); account.Reason != "" {
			account.State = Missing
			items = append(items, account)
			continue
		}
		slices.SortFunc(groups[p], group.compare)
		var found []Item
		explained, moved := amount.Decimal{}, amount.Decimal{}
		for _, key := range groups[p] {
			rows, residual, later := r.residual(&m, key, lines[key], documents[key], out)
			found = append(found, rows...)
			explained, moved = m.add(explained, residual), m.add(moved, later)
		}
		// What belongs to the next day is neither in this balance nor in this book.
		own := m.sub(book.Balance, moved)
		difference := m.sub(out.Posted, own)
		account.Book, account.Outside, account.Difference = &own, &out.Posted, &difference
		gap := m.sub(difference, explained)
		switch {
		case gap.Sign() != 0 && gap == out.Opening:
			account.State, account.Reason = Different, Opening
		case gap.Sign() != 0 || out.Step != nil && m.sub(out.Posted, out.Step.Posted) != out.Step.Listed:
			account.State, account.Reason = Different, BalanceGap
		default:
			for _, i := range found {
				if i.State == Different || i.State == Unbooked && account.State == Matched {
					account.State = i.State
				}
			}
		}
		items = append(append(items, account), found...)
	}
	if !known {
		return Outcome{Check: check, CutAt: r.CutAt, Result: NotConfigured}, m.err
	}
	return conclude(check, r.CutAt, items), m.err
}

// unusable says why an outside balance does not count.
func (r Round) unusable(p Pool, out Outside) Reason {
	switch {
	case !p.mapped():
		return Unmapped
	case out.Cut == 0:
		return NotListed
	case r.closing():
		if late := out.AsOf.Sub(r.DayEnd); late < 0 || r.Limits.Window <= 0 || late > r.Limits.Window {
			return LateCut
		}
	case !within(r.CutAt.Sub(out.AsOf), r.Limits.Statement):
		return Stale
	}
	return ""
}

// residual compares one document, or one line without any, with the books. It returns
// what is left open, and at a closing the part that belongs to the next day.
func (r Round) residual(m *maths, key group, lines []Line, doc Document, out Outside) (items []Item, open, later amount.Decimal) {
	var listed, after amount.Decimal
	var first, only Line
	n := 0
	for _, l := range lines {
		v := l.Amount
		if l.Kind.inward() < 0 {
			v = v.Neg()
		}
		switch {
		case l.Cut > 0 && l.Cut <= out.Cut:
			listed = m.add(listed, v)
			if n++; n == 1 || l.At.Before(first.At) {
				first = l
			}
			only = l
		case r.closing() && (l.Cut > 0 && l.Cut <= out.Completed || l.At.After(out.AsOf)):
			after = m.add(after, v)
		}
	}
	item := Item{Level: LineLevel, Pool: key.Pool, Kind: key.kind, Subject: key.subject, Snapshot: out.Snapshot, Cut: out.Cut, AsOf: out.AsOf}
	booked := doc.Booked
	// Only an external line proves that an entry belongs to the next day.
	if ahead := m.sub(booked, listed); after.Sign() != 0 && ahead.Sign() == after.Sign() {
		later = after
		if ahead.Abs().Cmp(after.Abs()) < 0 {
			later = ahead
		}
		booked = m.sub(booked, later)
		next, part, none := item, later, amount.Decimal{}
		next.Book, next.Outside, next.Difference, next.State, next.Reason = &part, &part, &none, Matched, NextDay
		items = append(items, next)
	}
	open = m.sub(listed, booked)
	if open.Sign() == 0 {
		return items, open, later
	}
	if n == 1 {
		item.Transfer = only.ID
	}
	item.Reason = reason(key, first, doc, listed, booked)
	since := first.At
	if item.Reason == BookedAhead {
		since = doc.At
	}
	item.State = Different
	if slices.Contains(patient, item.Reason) && within(r.CutAt.Sub(since), r.Limits.Pending[item.Reason]) {
		item.State = Unbooked
	}
	rest := open
	item.Outside, item.Book, item.Difference = &listed, &booked, &rest
	return append(items, item), open, later
}

// reason is only asked for a residual that is not zero.
func reason(key group, line Line, doc Document, listed, booked amount.Decimal) Reason {
	switch {
	case key.subject == "":
		return unowned(line)
	case doc.Dispute != "":
		return doc.Dispute
	case booked.Sign() != 0 && booked.Sign() != key.kind.inward():
		return Divergent
	case listed.Sign() == 0:
		return BookedAhead
	case key.kind == Payout || key.kind == ChannelCost:
		// These may be listed and booked in parts.
		if booked.Abs().Cmp(listed.Abs()) > 0 {
			return BookedAhead
		}
		if key.kind == Payout {
			return PayoutListed
		}
		return CostListed
	case booked.Sign() != 0:
		return Divergent
	case key.kind == PayoutReturn:
		return ReturnListed
	}
	return cmp.Or(doc.Pending, Divergent)
}

func unowned(l Line) Reason {
	switch {
	case l.Place == Internal:
		return VaultMove
	case l.Payout != "" || l.Kind == Payout:
		return UnknownPayout
	case l.Kind == ChannelCost:
		return GasUnattributed
	case l.Place == Platform && l.Kind == Deposit:
		return PlatformUnclaimed
	}
	return Unattributed
}
