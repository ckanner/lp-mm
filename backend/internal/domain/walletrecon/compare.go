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

// Round is one snapshot of the books of one environment, which all three checks share.
// DayEnd is set only for the closing of a business day.
type Round struct {
	Environment   string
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
	// The part of the balance that two people have registered as held before the
	// first line. No document stands for it.
	Opening amount.Decimal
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
	// What the account held before its first line. It stays, also once it is booked.
	Opening amount.Decimal
	// Without the step from the cut before, a balance that moved with no line would
	// pass. Only the first cut of an account has none, and says so.
	Step  *Step
	First bool
	// Nil makes the check over the whole history.
	Base *Base
}

// Base is the last cut at which a sealed round found this pool equal, and what the
// account held then. All that came before is settled, so the check goes on from here.
type Base struct {
	Cut    int64
	Posted amount.Decimal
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
// it has in the balance. Every document and every line is handed in, also those that
// agree: two that are left out could make up for each other. Opening and lines have
// to add up to the outside balance, and opening and documents to that of the books.
//
// With a base these are the lines listed since, and the documents of which anything
// was booked or listed since, each with all of its lines from the beginning. What the
// base had as NEXT_DAY is among them, although it was booked before. Some that are left
// out are then noticed only if they have a net amount.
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

func (l Line) signed() amount.Decimal {
	if l.Kind.inward() < 0 {
		return l.Amount.Neg()
	}
	return l.Amount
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
		if !exact(b.Currency, b.Balance) || !exact(b.Currency, b.Opening) {
			return false
		}
	}
	for _, o := range in.Outside {
		for _, v := range []*amount.Decimal{&o.Posted, &o.Opening, o.Held, o.InTransit} {
			if v != nil && !exact(o.Currency, *v) {
				return false
			}
		}
		if b := o.Base; b != nil && (b.Cut < 1 || b.Cut > o.Cut || !exact(o.Currency, b.Posted)) {
			return false // A later base says nothing about this cut.
		}
		if o.Cut < 1 || o.Completed < o.Cut || o.AsOf.IsZero() || o.First != (o.Step == nil) || o.Step != nil && (!exact(o.Currency, o.Step.Posted) || !exact(o.Currency, o.Step.Listed)) {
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
	if check != Bank && check != Custody || r.Environment == "" || r.CutAt.IsZero() || r.CutAt.Before(r.DayEnd) || !in.valid() {
		return Outcome{}, ErrInvalid
	}
	pools, err := in.expected(r.Environment, check)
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
	for _, p := range pools {
		book, out := books[p], outside[p]
		if !configured[p] && !book.Used && book.Balance.Sign() == 0 && out.Cut == 0 && len(groups[p]) == 0 {
			continue // Only opened. Nobody is expected to report it.
		}
		account := Item{Level: PoolLevel, Pool: p, Book: &book.Balance, Held: out.Held, InTransit: out.InTransit, State: Matched, Snapshot: out.Snapshot, Cut: out.Cut, AsOf: out.AsOf}
		if account.Reason = r.unusable(p, out); account.Reason != "" {
			account.State = Missing
			items = append(items, account)
			continue
		}
		slices.SortFunc(groups[p], group.compare)
		var found []Item
		// What neither lines nor documents nor the opening explain, on either side. At the
		// base both sides were equal, and so was every document with its lines until then.
		start, held := out.Opening, book.Opening
		if out.Base != nil {
			start, held = out.Base.Posted, out.Base.Posted
		}
		unlisted, undocumented, moved := m.sub(out.Posted, start), m.sub(book.Balance, held), amount.Decimal{}
		for _, key := range groups[p] {
			rows, listed, later := r.residual(&m, key, lines[key], documents[key], out)
			found = append(found, rows...)
			settled := out.settled(&m, lines[key])
			unlisted, undocumented, moved = m.sub(unlisted, m.sub(listed, settled)), m.sub(undocumented, m.sub(documents[key].Booked, settled)), m.add(moved, later)
		}
		// What belongs to the next day is neither in this balance nor in this book.
		own := m.sub(book.Balance, moved)
		difference := m.sub(out.Posted, own)
		account.Book, account.Outside, account.Difference = &own, &out.Posted, &difference
		switch {
		case unlisted.Sign() != 0 || undocumented.Sign() != 0 || out.Step != nil && m.sub(out.Posted, out.Step.Posted) != out.Step.Listed:
			account.State, account.Reason = Different, BalanceGap
		case out.Opening != book.Opening:
			account.State, account.Reason = Different, Opening
		default:
			for _, i := range found {
				if i.State == Different || i.State == Unbooked && account.State == Matched {
					account.State = i.State
				}
			}
		}
		items = append(append(items, account), found...)
	}
	out := r.conclude(check, items)
	if len(items) == 0 {
		out.Result = NotConfigured
	}
	return m.final(out)
}

// settled is what the base already contains of these lines.
func (o Outside) settled(m *maths, lines []Line) (sum amount.Decimal) {
	for _, l := range lines {
		if o.Base != nil && l.Cut > 0 && l.Cut <= o.Base.Cut {
			sum = m.add(sum, l.signed())
		}
	}
	return sum
}

// unusable says why an outside balance does not count.
func (r Round) unusable(p Pool, out Outside) Reason {
	switch {
	case !p.mapped():
		return Unmapped
	case out.Cut == 0:
		return NotListed
	case r.closing():
		// Books read after the window contain what nobody had booked in time.
		if late, read := out.AsOf.Sub(r.DayEnd), r.CutAt.Sub(r.DayEnd); late < 0 || r.Limits.Window <= 0 || max(late, read) > r.Limits.Window || late-read > skew {
			return LateCut
		}
	case !within(r.CutAt.Sub(out.AsOf), r.Limits.Statement):
		return Stale
	}
	return ""
}

// residual compares one document, or one line without any, with the books. It returns
// what the cut has listed, and at a closing the part that belongs to the next day.
func (r Round) residual(m *maths, key group, lines []Line, doc Document, out Outside) (items []Item, listed, later amount.Decimal) {
	var after amount.Decimal
	var first, only Line
	n := 0
	for _, l := range lines {
		v := l.signed()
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
	// Only an external line proves that an entry belongs to the next day. What was
	// overdue at the cut does not get another day.
	overdue := doc.At.Before(out.AsOf) && !within(out.AsOf.Sub(doc.At), r.Limits.Pending[BookedAhead])
	if ahead := m.sub(booked, listed); after.Sign() != 0 && ahead.Sign() == after.Sign() && !overdue {
		later = after
		if ahead.Abs().Cmp(after.Abs()) < 0 {
			later = ahead
		}
		booked = m.sub(booked, later)
		next, part, none := item, later, amount.Decimal{}
		next.Book, next.Outside, next.Difference, next.State, next.Reason = &part, &part, &none, Matched, NextDay
		items = append(items, next)
	}
	open := m.sub(listed, booked)
	if open.Sign() == 0 {
		return items, listed, later
	}
	if n == 1 {
		item.Transfer = only.ID
	}
	item.Reason = reason(key, first, doc, listed, booked)
	since, now := first.At, r.CutAt
	if item.Reason == BookedAhead {
		since = doc.At
	}
	if out.AsOf.After(now) {
		now = out.AsOf
	}
	item.State = Different
	if slices.Contains(patient, item.Reason) && within(now.Sub(since), r.Limits.Pending[item.Reason]) {
		item.State = Unbooked
	}
	shown := listed
	item.Outside, item.Book, item.Difference = &shown, &booked, &open
	return append(items, item), listed, later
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
