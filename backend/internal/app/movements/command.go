package movements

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

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

var ErrInvalid = errors.New("invalid movement")
var digits = regexp.MustCompile("[0-9]{8}")
var hex64 = regexp.MustCompile("^[a-f0-9]{64}$")

const Stamp = "2006-01-02T15:04:05.000Z"

func hash(raw string) string {
	b := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(b[:])
}
func digest(x any) string {
	b, _ := json.Marshal(x)
	return hash(string(b))
}
func version(text string) int64 {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n < 1 || n == math.MaxInt64 || strconv.FormatInt(n, 10) != text {
		return 0
	}
	return n
}
func timestamp(s string) time.Time {
	at, e := time.Parse(Stamp, s)
	if e != nil || at.UnixMicro() <= 0 || at.Format(Stamp) != s {
		return time.Time{}
	}
	return at
}

// ValidProof validates the alias that can appear on a receipt. It is not
// the external transaction reference, which is hashed before persistence.
func ValidProof(s string) bool  { return recon.ValidRef(s) && !digits.MatchString(s) }
func ValidReason(s string) bool { return text(s, 120) }
func text(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && !digits.MatchString(s) && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}
func scale(currency string) int {
	if n, e := amount.FiatScale(currency); e == nil {
		return n
	}
	switch currency {
	case "BTC":
		return 8
	case "USDT":
		return 6
	case "ETH":
		return amount.MaxScale
	}
	return -1
}
func decimal(value string, n int, positive bool) bool {
	d, e := amount.ParseSigned(value, n)
	return e == nil && d.String() == value && (!positive || d.Sign() > 0)
}
func external(id, revision, ledger string) bool {
	return orders.ValidID(id) && version(revision) > 0 && recon.ValidRef(ledger)
}
func normalized(reference string) string { return strings.TrimPrefix(strings.ToLower(reference), "0x") }
func (l Leg) valid(trusted bool) bool {
	if !external(l.ExternalID, l.ExternalVersion, l.LedgerKey) || !catalog.ValidSubject(l.Channel) || !orders.ValidID(l.Proof) || !ValidProof(l.Proof) ||
		!recon.ValidRef(l.Reference) || normalized(l.Reference) == "" || !decimal(l.Amount, scale(l.Currency), false) || l.Amount == "0" || trusted && l.RevealID != "" {
		return false
	}
	_, fiatErr := amount.FiatScale(l.Currency)
	bank := fiatErr == nil
	if bank && l.Network != "" || !bank && (!address.Supported(l.Currency, l.Network) || l.Network != l.Channel || !hex64.MatchString(normalized(l.Reference))) {
		return false
	}
	if l.LegID == "in" {
		return l.Amount[0] != '-' && orders.ValidID(l.Source) && !digits.MatchString(l.Source) && l.RecipientID == "" && l.RecipientVersion == "" && l.RevealID == ""
	}
	return l.LegID == "out" && l.Amount[0] == '-' && l.Source == "" && orders.ValidID(l.RecipientID) && version(l.RecipientVersion) > 0 &&
		(trusted || bank && orders.ValidID(l.RevealID) || !bank && l.RevealID == "")
}
func (b Broker) valid() bool {
	base, quote, ok := strings.Cut(b.Pair, "/")
	_, err1 := amount.FiatScale(base)
	_, err2 := amount.FiatScale(quote)
	return ok && base != quote && b.Currency == quote && err1 == nil && err2 == nil && orders.ValidID(b.ExternalID) && version(b.ExternalVersion) > 0 &&
		decimal(b.Quantity, scale(base), true) && decimal(b.Price, amount.MaxScale, true) && decimal(b.PnL, scale(quote), false) &&
		decimal(b.Fee, scale(quote), false) && b.Fee[0] != '-' && recon.ValidRef(b.Reference)
}
func shape(kind, party string, legs []Leg, fee *Fee, trusted bool) bool {
	for _, v := range legs {
		if !v.valid(trusted) {
			return false
		}
	}
	switch kind {
	case "RECEIPT", "DELIVERY", "DEPOSIT", "CAPITAL_IN", "CAPITAL_OUT":
		customer := kind != "CAPITAL_IN" && kind != "CAPITAL_OUT"
		outbound := kind == "DELIVERY" || kind == "CAPITAL_OUT"
		return len(legs) == 1 && fee == nil && (customer && catalog.ValidSubject(party) || !customer && party == "") && (legs[0].LegID == "out") == outbound
	case "TRANSFER", "TOP_UP", "EXCHANGE":
		if party != "" || len(legs) != 2 || legs[0].LegID != "out" || legs[1].LegID != "in" {
			return false
		}
		a, b := legs[0], legs[1]
		if a.Proof == b.Proof || a.Network == b.Network && normalized(a.Reference) == normalized(b.Reference) ||
			kind == "EXCHANGE" && a.Currency == b.Currency || kind != "EXCHANGE" && (a.Currency != b.Currency || a.Amount != "-"+b.Amount || a.LedgerKey == b.LedgerKey) {
			return false
		}
		return fee == nil || external(fee.ExternalID, fee.ExternalVersion, fee.LedgerKey) && decimal(fee.Amount, scale(fee.Currency), true) &&
			(fee.ExternalID == a.ExternalID || fee.ExternalID == b.ExternalID)
	}
	return false
}

type Prepared struct {
	entity, session, fingerprint string
	cmd                          Command
}

func (p Prepared) CommandID() string   { return p.cmd.OperationID }
func (p Prepared) Action() string      { return "CASH_REGISTER" }
func (p Prepared) ReadGrant() string   { return "CASH_READ" }
func (p Prepared) Reason() string      { return p.cmd.Reason }
func (p Prepared) Entity() string      { return p.entity }
func (p Prepared) Fingerprint() string { return p.fingerprint }
func (p Prepared) Request() Command {
	c := p.cmd
	c.Legs = slices.Clone(c.Legs)
	if c.Fee != nil {
		f := *c.Fee
		c.Fee = &f
	}
	if c.Broker != nil {
		v := *c.Broker
		c.Broker = &v
	}
	return c
}
func Prepare(entity, session string, c Command) (Prepared, error) {
	if !catalog.ValidSubject(entity) || session == "" || len(session) > 256 || !orders.ValidID(c.OperationID) || !ValidReason(c.Reason) || c.Memo != "" && !text(c.Memo, 500) || c.Snapshot != "" && !hex64.MatchString(c.Snapshot) {
		return Prepared{}, ErrInvalid
	}
	if c.Kind == "BROKER_CLOSE" {
		if c.Party != "" || c.Broker == nil || !c.Broker.valid() || c.Fee != nil || c.Snapshot != "" || c.Legs == nil || len(c.Legs) != 0 {
			return Prepared{}, ErrInvalid
		}
	} else if c.Broker != nil || !shape(c.Kind, c.Party, c.Legs, c.Fee, false) {
		return Prepared{}, ErrInvalid
	}
	p := Prepared{entity: entity, session: session, cmd: c}
	p.cmd = p.Request()
	// A separate command namespace prevents a legacy cash digest alias.
	p.fingerprint = digest([]any{"movement-v1", entity, c})
	return p, nil
}
func (p Prepared) ValidateAccess(s ops.Operator) bool {
	if p.entity != s.Entity || !s.CanWrite(p.Action()) || !s.Has(p.ReadGrant()) || !s.Has("REGISTRY_READ") || p.cmd.Party == "" && !s.EntityWide() {
		return false
	}
	for _, l := range p.cmd.Legs {
		if !s.Within(p.cmd.Party, l.LedgerKey) || l.LegID == "out" && (!s.Has("BENEFICIARY_READ") || l.Network == "" && !s.Has("BANK_REVEAL")) {
			return false
		}
	}
	return true
}

// Verification comes from an isolated trusted importer. Its raw references
// are replaced by hashes before persistence. Counter/Expense are never sent
// by browsers. No operator can attest the payment or edit the destination.
type Verification struct {
	Entity, Verifier, Kind, Party                            string
	Legs                                                     []Evidence
	Fee                                                      *Fee
	Expense, MarketRate, ThresholdBPS, From, Until, Replaces string
}
type Evidence struct {
	Leg                            Leg
	OccurredAt, TargetRef, Counter string
}

func (e Evidence) At() time.Time    { return timestamp(e.OccurredAt) }
func (e Evidence) Physical() string { return hash(e.Leg.Network + "|" + e.Leg.Reference) }
func (v Verification) Key(e Evidence) string {
	if v.Replaces == "" {
		return e.Physical()
	}
	return hash(e.Physical() + "|" + v.Replaces)
}
func (v Verification) Previous() int64 {
	return version(strings.TrimPrefix(v.Replaces, "J-CASH-"))
}
func (v Verification) Seal() (Verification, error) {
	var legs []Leg
	for _, e := range v.Legs {
		legs = append(legs, e.Leg)
	}
	if !catalog.ValidSubject(v.Entity) || !catalog.ValidSubject(v.Verifier) || !shape(v.Kind, v.Party, legs, v.Fee, true) ||
		(v.Fee != nil) != (v.Expense != "") || v.Expense != "" && !recon.ValidRef(v.Expense) || v.Replaces != "" && (!strings.HasPrefix(v.Replaces, "J-CASH-") || v.Previous() == 0) {
		return Verification{}, ErrInvalid
	}
	fx := v.Kind == "EXCHANGE"
	if (v.MarketRate != "" || v.ThresholdBPS != "" || v.From != "" || v.Until != "") && !fx ||
		v.MarketRate != "" && (!decimal(v.MarketRate, amount.MaxScale, true) || timestamp(v.From).IsZero() || !timestamp(v.From).Before(timestamp(v.Until))) ||
		v.MarketRate == "" && (v.From != "" || v.Until != "") || v.ThresholdBPS != "" && (!decimal(v.ThresholdBPS, amount.MaxScale, false) || v.ThresholdBPS[0] == '-') {
		return Verification{}, ErrInvalid
	}
	v.Legs = slices.Clone(v.Legs)
	if v.Fee != nil {
		fee := *v.Fee
		v.Fee = &fee
	}
	for i, e := range v.Legs {
		needsCounter := len(v.Legs) == 1 || fx
		if e.At().IsZero() || needsCounter && !recon.ValidRef(e.Counter) || !needsCounter && e.Counter != "" ||
			e.Leg.LegID == "out" && !hex64.MatchString(e.TargetRef) || e.Leg.LegID == "in" && e.TargetRef != "" {
			return Verification{}, ErrInvalid
		}
		v.Legs[i].Leg.Reference = hash(normalized(e.Leg.Reference))
	}
	return v, nil
}

func (p Prepared) Match(v Verification) ([]registry.Movement, error) {
	c := p.cmd
	if p.entity != v.Entity || c.Party != v.Party || c.Kind != v.Kind || len(c.Legs) == 0 || len(c.Legs) != len(v.Legs) ||
		(c.Fee == nil) != (v.Fee == nil) || c.Fee != nil && *c.Fee != *v.Fee {
		return nil, ErrInvalid
	}
	out := make([]registry.Movement, 0, len(c.Legs))
	for i, l := range c.Legs {
		e := v.Legs[i]
		reveal := l.RevealID
		l.RevealID = ""
		l.Reference = hash(normalized(l.Reference))
		if l != e.Leg {
			return nil, ErrInvalid
		}
		movement := registry.Movement{OperationID: c.OperationID, LegID: l.LegID, Direction: "INBOUND", OwnerKind: "OWN", Party: c.Party, Amount: strings.TrimPrefix(l.Amount, "-"),
			Currency: l.Currency, LedgerKey: l.LedgerKey, Channel: l.Channel, Network: l.Network, ExternalID: l.ExternalID, ExternalRevision: version(l.ExternalVersion),
			RecipientID: l.RecipientID, RecipientRevision: version(l.RecipientVersion), RevealID: reveal, Session: p.session, At: e.At(), Proof: e.TargetRef}
		if l.LegID == "out" {
			movement.Direction = "OUTBOUND"
		}
		if c.Party != "" {
			movement.OwnerKind = "CUSTOMER"
		}
		out = append(out, movement)
	}
	if !registry.Batch(out) {
		return nil, ErrInvalid
	}
	return out, nil
}
func (v Verification) Cash() ops.CashEvent {
	e := v.Legs[0]
	l := e.Leg
	direction := "IN"
	if l.LegID == "out" {
		direction = "OUT"
	}
	// Internal aliases only. Legacy settlement and allocation readers never
	// receive a transaction hash, bank statement or raw destination.
	return ops.CashEvent{EventID: l.Proof, Account: l.LedgerKey, Party: v.Party, Statement: "mv-" + v.Key(e), Line: l.LegID, Asset: l.Currency,
		Amount: strings.TrimPrefix(l.Amount, "-"), Direction: direction, Purpose: v.Kind, At: e.OccurredAt, Proof: l.Proof}
}
