package reconboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

const (
	Read      = "RECON_READ"
	EnterBank = "RECON_BANK"
	Verify    = "RECON_VERIFY"
	Bank      = "RECON-09"
	UTC       = "2006-01-02T15:04:05.000000Z"
)

var (
	ErrInvalid = errors.New("invalid reconciliation request")
	bankDigits = regexp.MustCompile(`[0-9]{8}`)
	assetRE    = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,11}(/[A-Z][A-Z0-9]{1,11})?$`)
)

func (x BankEntry) CommandID() string    { return x.OperationID }
func (x Verification) CommandID() string { return x.OperationID }

type Prepared struct {
	entity, action, reason, digest string
	command                        Command
	run, expected, journal         int64
}

func (p Prepared) CommandID() string {
	if p.command == nil {
		return ""
	}
	return p.command.CommandID()
}
func (p Prepared) Action() string      { return p.action }
func (p Prepared) ReadGrant() string   { return Read }
func (p Prepared) Reason() string      { return p.reason }
func (p Prepared) Fingerprint() string { return p.digest }
func (p Prepared) Entity() string      { return p.entity }
func (p Prepared) Command() Command    { return p.command }
func (p Prepared) Run() int64          { return p.run }
func (p Prepared) Journal() int64      { return p.journal }
func (p Prepared) Expected() int64     { return p.expected }
func number(i int64) string            { return strconv.FormatInt(i, 10) }
func parse(raw, prefix string, zero bool) int64 {
	n, e := strconv.ParseInt(strings.TrimPrefix(raw, prefix), 10, 64)
	if e != nil || n < 0 || n == math.MaxInt64 || !zero && n == 0 || raw != prefix+number(n) {
		return -1
	}
	return n
}
func RunID(raw string) int64 { return parse(raw, "B-", false) }
func digest(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func proofValid(raw string) bool { return recon.ValidRef(raw) && !bankDigits.MatchString(raw) }
func reasonValid(raw string) bool {
	return !bankDigits.MatchString(raw) && strings.TrimSpace(raw) != "" && utf8.ValidString(raw) && utf8.RuneCountInString(raw) <= 120 && strings.IndexFunc(raw, func(c rune) bool { return unicode.IsControl(c) || unicode.Is(unicode.Cf, c) }) < 0
}
func issueID(batch, id string) bool {
	suffix := strings.TrimPrefix(batch, "B-") + "-"
	return parse(id, "D-"+suffix, false) > 0 || parse(id, "K-"+suffix, false) > 0
}
func Prepare(entity string, c Command) (Prepared, error) {
	p := Prepared{entity: entity}
	var proof string
	switch x := c.(type) {
	case BankEntry:
		scale, e := amount.FiatScale(x.Asset)
		n, err := amount.ParseSigned(x.Amount, scale)
		day, e1 := time.Parse(time.DateOnly, x.Day)
		at, e2 := time.Parse(UTC, x.AsOf)
		if (n.Sign() == 0 && strings.HasPrefix(x.Amount, "-")) || !recon.ValidRef(x.Account) || e != nil || err != nil || e1 != nil || e2 != nil || day.IsZero() || at.IsZero() || at.Format(UTC) != x.AsOf {
			return Prepared{}, ErrInvalid
		}
		x.Amount = n.String()
		p.command, p.action, p.reason, proof = x, EnterBank, x.Reason, x.Proof
		p.run, p.expected = RunID(x.Batch), parse(x.ExpectedVersion, "", true)
	case Verification:
		if !issueID(x.Batch, x.FindingID) {
			return Prepared{}, ErrInvalid
		}
		if x.JournalID != "" {
			p.journal = parse(x.JournalID, "J-CASH-", false)
		}
		p.command, p.action, p.reason, proof = x, Verify, x.Reason, x.Proof
		p.run, p.expected = RunID(x.Batch), parse(x.ExpectedVersion, "", false)
	default:
		return Prepared{}, ErrInvalid
	}
	if p.run <= 0 || p.expected < 0 || p.journal < 0 || !catalog.ValidSubject(entity) || !orders.ValidID(c.CommandID()) || !proofValid(proof) || !reasonValid(p.reason) {
		return Prepared{}, ErrInvalid
	}
	p.digest = digest([]any{entity, p.action, p.command})
	return p, nil
}

// SignedScope is imported through the trusted evidence adapter only.
// The UI cannot create or modify tolerances and empty-account declarations.
type SignedScope struct {
	Entity, Verifier, Proof, Zone, Day string
	NoBanks                            bool
	Limits                             []Tolerance
}
type Tolerance struct{ Code, Venue, Account, Asset, Amount string }

func (x SignedScope) Valid() bool {
	_, e1 := time.LoadLocation(x.Zone)
	_, e2 := time.Parse(time.DateOnly, x.Day)
	if e1 != nil || e2 != nil || x.Zone == "" || x.Zone == "Local" || !catalog.ValidSubject(x.Entity) || !catalog.ValidSubject(x.Verifier) || !proofValid(x.Proof) || !x.NoBanks && len(x.Limits) == 0 {
		return false
	}
	seen := map[[4]string]bool{}
	for _, l := range x.Limits {
		id := [4]string{l.Code, l.Venue, l.Account, l.Asset}
		scale, e := amount.FiatScale(l.Asset)
		if e != nil {
			if l.Code == Bank {
				return false
			}
			scale = amount.MaxScale
		}
		_, err := amount.Parse(l.Amount, scale)
		if err != nil || !assetRE.MatchString(l.Asset) || strings.Contains(l.Asset, "/") || !recon.ValidRef(l.Account) || !recon.ValidRef(l.Venue) || l.Code != recon.Broker && l.Code != recon.Stock && (l.Code != Bank || x.NoBanks) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// Correction identifies the actual source and object, not just an operator's
// free-form assertion. The authoritative replacement must match the ledger.
type Correction struct {
	Entity, Verifier, Proof, Batch, FindingID, ExpectedVersion   string
	Venue, Account, Asset, Reference, Field, Observed, Corrected string
}

func (x Correction) Matches(l Line) bool {
	// A missing local order has no expected value. Require an explicit
	// withdrawal by the independent source, never infer it from omission.
	matches := l.Expected != "" && l.Expected == x.Corrected
	if l.Reason == "MISSING_INTERNAL" {
		matches = (l.Layer == Order || l.Layer == External) && l.Expected == "" && x.Corrected == "ABSENT"
	}
	return catalog.ValidSubject(x.Entity) && catalog.ValidSubject(x.Verifier) && proofValid(x.Proof) && RunID(x.Batch) > 0 &&
		issueID(x.Batch, x.FindingID) && l.ID == x.FindingID && l.Version == x.ExpectedVersion && l.Verification == nil &&
		l.Severity == Red && slices.Contains(layers, l.Layer) && l.Venue == x.Venue && l.Account == x.Account &&
		l.Reference == x.Reference && l.Asset == x.Asset && l.Field == x.Field && l.Observed != "" &&
		l.Observed == x.Observed && matches && l.Proof != x.Proof
}

// The GET-only navigation hint depends on reader grants. Keep the
// original binding identical for all readers and historical corrections.
func (l Line) Binding() string {
	l.OrderKind = ""
	if l.Difference == nil {
		l.Difference = l.identityDiff
	}
	return digest(l)
}
