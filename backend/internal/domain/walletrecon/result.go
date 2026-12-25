package walletrecon

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

type Result string

const (
	Failed        Result = "FAILED"
	NotConfigured Result = "NOT_CONFIGURED"
	Incomplete    Result = "MISSING_EXTERNAL"
	Unequal       Result = "DIFFERENT"
	Waiting       Result = "UNBOOKED"
	Equal         Result = "MATCHED"
	NoItems       Result = "NO_ITEMS"
)

type State string

const (
	Matched   State = "MATCHED"
	Unbooked  State = "UNBOOKED"
	Different State = "DIFFERENT"
	Missing   State = "MISSING"
)

type Reason string

const (
	// The books may follow, within the limit set for each of them.
	KYTPending        Reason = "KYT_PENDING"
	ConfirmingLag     Reason = "CONFIRMING_LAG"
	PayoutListed      Reason = "PAYOUT_LISTED"
	CostListed        Reason = "COST_LISTED"
	ReturnListed      Reason = "RETURN_LISTED"
	BookedAhead       Reason = "BOOKED_AHEAD"
	PlatformUnclaimed Reason = "PLATFORM_UNCLAIMED"

	// Time does not cure these.
	Divergent       Reason = "DIVERGENT"
	UnknownPayout   Reason = "UNKNOWN_PAYOUT"
	Unattributed    Reason = "UNATTRIBUTED"
	Overpaid        Reason = "OVERPAID"
	GasUnattributed Reason = "GAS_UNATTRIBUTED"
	VaultMove       Reason = "VAULT_MOVE"
	Opening         Reason = "OPENING"
	BalanceGap      Reason = "BALANCE_GAP"
	CoverageShort   Reason = "COVERAGE_SHORT"
	TrialBroken     Reason = "TRIAL_BROKEN"
	EntriesBroken   Reason = "ENTRIES_BROKEN"

	// There is no outside figure that counts.
	Stale     Reason = "STALE"
	LateCut   Reason = "LATE_CUT"
	NotListed Reason = "NOT_LISTED"
	Unmapped  Reason = "UNMAPPED"

	// Booked before the end of the round, listed after the cut of the day.
	NextDay Reason = "NEXT_DAY"
	// The finding itself is in the bank or custody check of the same round.
	PoolResult Reason = "POOL_RESULT"
)

var patient = []Reason{KYTPending, ConfirmingLag, PayoutListed, CostListed, ReturnListed, BookedAhead, PlatformUnclaimed}

type Level string

const (
	PoolLevel      Level = "ACCOUNT"   // One pool.
	LineLevel      Level = "LINE"      // One document or one external line in a pool.
	IndicatorLevel Level = "INDICATOR" // One figure of the coverage check.
)

// Item is one compared figure. Difference is Outside less Book, and there is none
// while either side is unknown. A pool also carries the worst state of its lines. It
// then has no reason of its own, and is not counted again.
type Item struct {
	Level Level
	Pool
	Kind                      Kind
	Subject                   string
	Transfer                  int64
	Book, Outside, Difference *amount.Decimal
	Held, InTransit           *amount.Decimal // Shown only. Nil was not reported.
	State                     State
	Reason                    Reason
	// The evidence. A newer cut with the same content changes only these.
	Snapshot, Cut int64
	AsOf          time.Time
}

// Debt is money that customers owe. It is no asset, and is shown so that a shortage
// can be understood.
type Debt struct {
	Kind, Currency string
	Amount         amount.Decimal
	Customers      int
	Booked         bool // Whether the ledger already has it.
}

type Counts struct{ Compared, Differences, Missing, Unbooked int }

type Outcome struct {
	Check       Check
	Environment string
	CutAt       time.Time
	Result      Result
	Counts
	Items []Item
	Debts []Debt
}

func count(items []Item) (n Counts) {
	for _, i := range items {
		switch {
		case i.State == Missing:
			n.Missing++
			continue
		case i.Reason == "":
		case i.State == Different:
			n.Differences++
		case i.State == Unbooked:
			n.Unbooked++
		}
		if i.Level != LineLevel {
			n.Compared++
		}
	}
	return n
}

// The first that applies. What is missing never hides behind what is equal.
func (n Counts) result() Result {
	switch {
	case n.Missing > 0:
		return Incomplete
	case n.Differences > 0:
		return Unequal
	case n.Unbooked > 0:
		return Waiting
	case n.Compared > 0:
		return Equal
	}
	return NoItems
}

func (r Round) conclude(check Check, items []Item) Outcome {
	n := count(items)
	return Outcome{Check: check, Environment: r.Environment, CutAt: r.CutAt, Result: n.result(), Counts: n, Items: items}
}

// Digest tells whether a round found anything new. It covers what was found and the
// limits it was judged by, and leaves out when it was found and by which evidence.
func (o Outcome) Digest(policy int64) string {
	text := func(d *amount.Decimal) string {
		if d == nil {
			return "-"
		}
		return d.String()
	}
	var lines []string
	for _, i := range o.Items {
		p := i.Pool
		lines = append(lines, fmt.Sprintf("%q", []string{"item", string(i.Level), p.Environment, p.Provider, p.Account, p.Network, p.Currency, p.Vault, string(i.Kind), i.Subject, fmt.Sprint(i.Transfer),
			text(i.Book), text(i.Outside), text(i.Difference), text(i.Held), text(i.InTransit), string(i.State), string(i.Reason)}))
	}
	for _, d := range o.Debts {
		lines = append(lines, fmt.Sprintf("%q", []string{"debt", d.Kind, d.Currency, d.Amount.String(), fmt.Sprint(d.Customers), fmt.Sprint(d.Booked)}))
	}
	slices.Sort(lines) // The order in which the rows were read says nothing.
	head := fmt.Sprintf("%q", []string{"wallet-recon-1", string(o.Check), string(o.Result), fmt.Sprint(policy)})
	sum := sha256.Sum256([]byte(head + "\n" + strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// maths keeps the first thing that went wrong. Nothing is ever rounded.
type maths struct{ err error }

func (m *maths) keep(d amount.Decimal, err error) amount.Decimal {
	m.err = cmp.Or(m.err, err)
	return d
}

// final gives no conclusion at all if a sum was wrong.
func (m *maths) final(o Outcome) (Outcome, error) {
	if m.err != nil {
		return Outcome{}, m.err
	}
	return o, nil
}
func (m *maths) add(a, b amount.Decimal) amount.Decimal { return m.keep(a.Add(b)) }
func (m *maths) sub(a, b amount.Decimal) amount.Decimal { return m.keep(a.Sub(b)) }
