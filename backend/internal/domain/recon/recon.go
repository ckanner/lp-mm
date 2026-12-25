// Package recon compares an immutable database cut with independent, normalized
// evidence. It has no ledger writer, execution port or configuration access.
package recon

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

var (
	ErrInvalid   = errors.New("invalid reconciliation evidence")
	ErrCut       = errors.New("evidence does not share this cutoff")
	ErrDuplicate = errors.New("duplicate evidence key")
	alias        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}$`)
	symbol       = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,11}(/[A-Z][A-Z0-9]{1,11})?$`)
)

const (
	Movement = "RECON-01"
	Order    = "RECON-02"
	Stock    = "RECON-03"
	Trial    = "RECON-04"
	Trading  = "RECON-05"
	Rolling  = "RECON-06"
	Price    = "RECON-07"
	Broker   = "RECON-08"
	Receive  = "SETTLE-01"
	Deliver  = "SETTLE-02"
	Deposit  = "SETTLE-03"
	Capacity = "SETTLE-04"
)

var checks = []string{Movement, Order, Stock, Trial, Trading, Rolling, Price, Broker, Receive, Deliver, Deposit, Capacity}

// Broker mapping is explicit. A position account is never used as evidence
// of cash margin. Missing mapping is a discrepancy until finance approves it.
type Mapping struct {
	Ledger, Venue, Account, Field string
	Revision                      int64
}
type Capture struct {
	Entity, Reference, Actor, Owner, Zone string
	Brokers                               []Mapping
}

func (x Capture) Valid() bool {
	if !catalog.ValidSubject(x.Entity) || !catalog.ValidSubject(x.Actor) || !catalog.ValidSubject(x.Owner) || !ValidRef(x.Reference) ||
		x.Zone == "" || x.Zone == "Local" || len(x.Zone) > 64 || len(x.Brokers) > 256 {
		return false
	}
	if _, e := time.LoadLocation(x.Zone); e != nil {
		return false
	}
	keys := map[string]bool{}
	for _, m := range x.Brokers {
		if !ValidRef(m.Ledger) || !ValidRef(m.Venue) || !ValidRef(m.Account) || keys[m.Ledger] || m.Revision <= 0 || m.Field != "POSITION" && m.Field != "MARGIN" {
			return false
		}
		keys[m.Ledger] = true
	}
	return true
}
func ValidRef(v string) bool { return alias.MatchString(v) }

type Cut struct {
	ID                     int64
	Entity, Zone, Snapshot string
	At                     time.Time
	// Inclusive upper bounds visible to this statement, never watermarks for
	// later snapshots. IDs can be allocated before another writer commits.
	LastTrade, LastFill, LastEvent, LastJournal, LastAllocation int64
}
type Key struct{ Kind, Asset, Reference, Field string }
type Datum struct {
	Key
	Value string
}
type Source struct{ Venue, Account string }
type Sheet struct {
	Entity, Cursor string
	Source
	CutUS  int64
	Rows   []Datum
	Origin *Origin `json:",omitempty"`
}

// Origin lets a person put the same questions to the source again. It never
// names the account or carries a credential.
type Origin struct {
	SinceUS       int64 // Earlier business belongs to the opening balance.
	ClockUS       int64 // How far the source's clock is ahead of ours.
	Orders, Fills Earlier
	Reads         []Read
}

// Earlier counts what the opening balance covers and is therefore not compared.
type Earlier struct {
	Count  int
	LastID string
	LastUS int64
}
type Read struct {
	Query, SHA256      string
	SentUS, ReceivedUS int64
	Rows               int
}
type Metric struct {
	Check, Trace string
	Source
	Datum
	Compare string
}
type Finding struct {
	ID, Version  int64
	Check, Trace string
	Source
	Key
	Expected, Observed, Difference, Reason string
	Notes                                  []Note
}
type Check struct {
	Code, State string
	Count       int
}
type Cursor struct {
	Source
	Cursor string
}
type Report struct {
	ID                      int64
	Reference, Actor, Owner string
	Cut                     Cut
	Cursors                 []Cursor
	Checks                  []Check
	Findings                []Finding
}
type Request struct {
	Entity, Reference, Actor, Owner string
	CutID                           int64
	Sheets                          []Sheet
}

func (x Request) Valid() bool {
	return catalog.ValidSubject(x.Entity) && catalog.ValidSubject(x.Actor) && catalog.ValidSubject(x.Owner) && ValidRef(x.Reference) && x.CutID > 0 && len(x.Sheets) <= 256
}

type Note struct {
	Entity, OperationID, Actor, Proof, Reason string
	ReportID, FindingID, Expected             int64
	At                                        time.Time
}

func (n Note) Valid() bool {
	return catalog.ValidSubject(n.Entity) && catalog.ValidSubject(n.Actor) && ValidRef(n.OperationID) && ValidRef(n.Proof) &&
		strings.TrimSpace(n.Reason) != "" && utf8.ValidString(n.Reason) && utf8.RuneCountInString(n.Reason) <= 120 && strings.IndexFunc(n.Reason, unicode.IsControl) < 0 &&
		n.ReportID > 0 && n.FindingID > 0 && n.Expected > 0 && n.At.IsZero()
}

func (k Key) Check() string {
	switch k.Kind {
	case "ORDER", "FILL":
		return Order
	case "BALANCE":
		return Stock
	case "BROKER":
		return Broker
	default:
		return ""
	}
}
func (d Datum) Normalize() (Datum, error) {
	if d.Check() == "" || !symbol.MatchString(d.Asset) || !ValidRef(d.Reference) || !ValidRef(d.Value) && !strings.HasPrefix(d.Value, "-") ||
		(d.Check() == Order) != strings.Contains(d.Asset, "/") {
		return Datum{}, ErrInvalid
	}
	amountField := false
	switch d.Kind {
	case "ORDER":
		if d.Field == "STATE" && slices.Contains([]string{"ACCEPTED", "PARTIAL", "CANCELED", "REJECTED", "FILLED", "SENDING"}, d.Value) ||
			d.Field == "SIDE" && (d.Value == "BUY" || d.Value == "SELL") || d.Field == "REMOTE_ID" && ValidRef(d.Value) {
			return d, nil
		}
		amountField = d.Field == "QUANTITY" || d.Field == "FILLED"
	case "FILL":
		if d.Field == "ORDER_ID" && ValidRef(d.Value) || d.Field == "FEE_ASSET" && (d.Value == "NONE" || symbol.MatchString(d.Value) && !strings.Contains(d.Value, "/")) {
			return d, nil
		}
		amountField = d.Field == "QUANTITY" || d.Field == "PRICE" || d.Field == "FEE" || d.Field == "EXECUTED_US"
	case "BALANCE":
		amountField = d.Field == "AVAILABLE" || d.Field == "FROZEN"
	case "BROKER":
		amountField = d.Field == "POSITION" || d.Field == "MARGIN"
	}
	n, e := amount.ParseSigned(d.Value, amount.MaxScale)
	if !amountField || e != nil || d.Field != "POSITION" && n.Sign() < 0 ||
		(d.Field == "QUANTITY" || d.Field == "PRICE" || d.Field == "EXECUTED_US") && n.Sign() <= 0 ||
		d.Field == "EXECUTED_US" && strings.Contains(d.Value, ".") {
		return Datum{}, ErrInvalid
	}
	d.Value = n.String()
	return d, nil
}

type keyed struct {
	Source
	Key
}

func order(a, b keyed) int {
	return cmp.Or(cmp.Compare(a.Venue, b.Venue), cmp.Compare(a.Account, b.Account), cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Asset, b.Asset), cmp.Compare(a.Reference, b.Reference), cmp.Compare(a.Field, b.Field))
}
func (r *Report) add(m Metric, reason string) {
	i := slices.Index(checks, m.Check)
	x := &r.Checks[i]
	x.Count++
	if x.State == "EMPTY" {
		x.State = "MATCH"
	}
	if reason == "" && m.Value == m.Compare {
		return
	}
	if reason == "" {
		reason = "DIFFERENCE"
	}
	x.State = "ALERT"
	f := Finding{ID: int64(len(r.Findings) + 1), Version: 1, Check: m.Check, Trace: m.Trace, Source: m.Source, Key: m.Key, Expected: m.Value, Observed: m.Compare, Reason: reason, Notes: []Note{}}
	a, e1 := amount.ParseSigned(m.Value, amount.MaxScale)
	b, e2 := amount.ParseSigned(m.Compare, amount.MaxScale)
	if e1 == nil && e2 == nil {
		delta, _ := b.Sub(a)
		f.Difference = delta.String()
	}
	r.Findings = append(r.Findings, f)
}

// Compare consumes every external key once. Missing and unexpected rows are
// independent findings, even when opposite differences would cancel in total.
func Compare(c Cut, metrics []Metric, x Request) (Report, error) {
	if !x.Valid() || x.Entity != c.Entity || x.CutID != c.ID || c.At.IsZero() {
		return Report{}, ErrCut
	}
	r := Report{Cut: c, Reference: x.Reference, Owner: x.Owner, Actor: x.Actor, Findings: []Finding{}, Cursors: []Cursor{}}
	for _, code := range checks {
		r.Checks = append(r.Checks, Check{Code: code, State: "EMPTY"})
	}
	seen := map[Source]bool{}
	external := map[keyed]string{}
	for _, s := range x.Sheets {
		if s.Entity != c.Entity || s.CutUS != c.At.UnixMicro() {
			return Report{}, ErrCut
		}
		if !ValidRef(s.Venue) || !ValidRef(s.Account) || !ValidRef(s.Cursor) || len(s.Rows) == 0 || seen[s.Source] {
			return Report{}, ErrInvalid
		}
		seen[s.Source] = true
		r.Cursors = append(r.Cursors, Cursor{s.Source, s.Cursor})
		for _, row := range s.Rows {
			d, e := row.Normalize()
			if e != nil {
				return Report{}, e
			}
			k := keyed{s.Source, d.Key}
			if _, dup := external[k]; dup {
				return Report{}, ErrDuplicate
			}
			external[k] = d.Value
		}
	}
	for _, m := range metrics {
		if !slices.Contains(checks, m.Check) || m.Trace == "" || m.Value == "" {
			return Report{}, ErrInvalid
		}
		reason := ""
		if m.Venue != "" {
			k := keyed{m.Source, m.Key}
			if v, ok := external[k]; ok {
				m.Compare = v
				delete(external, k)
			} else {
				reason = "MISSING_EXTERNAL"
			}
		}
		r.add(m, reason)
	}
	var remaining []keyed
	for k := range external {
		remaining = append(remaining, k)
	}
	slices.SortFunc(remaining, order)
	for _, k := range remaining {
		r.add(Metric{Check: k.Check(), Trace: k.Reference, Source: k.Source, Datum: Datum{Key: k.Key}, Compare: external[k]}, "MISSING_INTERNAL")
	}
	return r, nil
}
