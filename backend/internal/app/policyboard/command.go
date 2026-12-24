// Package policyboard binds typed operations changes to signed configuration.
// It does not hold credentials, command senders, clocks or database handles.
package policyboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

var ErrInvalid = errors.New("invalid policy board command")

type Command interface{ CommandID() string }
type Change struct {
	OperationID       string `json:"operationId"`
	ResourceID        string `json:"resourceId"`
	ExpectedVersion   string `json:"expectedVersion"`
	OldValue          string `json:"oldValue"`
	Value             string `json:"value"`
	Reason            string `json:"reason"`
	DetailFingerprint string `json:"detailFingerprint,omitempty"`
}
type Halt struct {
	OperationID string `json:"operationId"`
	Reason      string `json:"reason"`
}
type Resume struct {
	OperationID     string `json:"operationId"`
	ExpectedVersion string `json:"expectedVersion"`
	Proof           string `json:"proof"`
	Reason          string `json:"reason"`
}
type Restore struct {
	OperationID     string `json:"operationId"`
	Instrument      string `json:"instrument"`
	ExpectedVersion string `json:"expectedVersion"`
	PositionVersion string `json:"positionVersion"`
	Reason          string `json:"reason"`
}

func (c Change) CommandID() string  { return c.OperationID }
func (c Halt) CommandID() string    { return c.OperationID }
func (c Resume) CommandID() string  { return c.OperationID }
func (c Restore) CommandID() string { return c.OperationID }

type Prepared struct {
	entity, action, reason, fingerprint, id string
	expected, position                      int64
	command                                 Command
}

func (p Prepared) CommandID() string   { return p.id }
func (p Prepared) Action() string      { return p.action }
func (p Prepared) Reason() string      { return p.reason }
func (p Prepared) Entity() string      { return p.entity }
func (p Prepared) ReadGrant() string   { return "CONFIG_READ" }
func (p Prepared) Fingerprint() string { return p.fingerprint }
func (p Prepared) Expected() int64     { return p.expected }
func (p Prepared) Position() int64     { return p.position }
func (p Prepared) Command() Command    { return p.command }

type Result struct {
	SetupGrants                                                                            []string     `json:"-"`
	ChangedUS                                                                              int64        `json:"-"`
	History                                                                                *AppliedRule `json:"-"`
	Section, ResourceID, OldValue, NewValue, Version, Currency, Party, AccountKey, Subject string
	Notice                                                                                 string
	Global                                                                                 bool
}

func version(raw string) int64 {
	n, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || n < 0 || n == math.MaxInt64 || strconv.FormatInt(n, 10) != raw {
		return -1
	}
	return n
}

func text(raw string) bool {
	return raw != "" && strings.TrimSpace(raw) == raw && utf8.ValidString(raw) && utf8.RuneCountInString(raw) <= 120 &&
		strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func Prepare(entity string, c Command) (Prepared, error) {
	p := Prepared{entity: entity, command: c}
	switch x := c.(type) {
	case Change:
		p.action, p.reason, p.expected = "RULE_MANAGE", x.Reason, version(x.ExpectedVersion)
		if !orders.ValidID(x.ResourceID) || !text(x.Value) || x.OldValue != "" && !text(x.OldValue) || x.OldValue == x.Value ||
			!x.validDetailProof() {
			return Prepared{}, ErrInvalid
		}
	case Halt:
		p.action, p.reason = "HALT", x.Reason
	case Resume:
		p.action, p.reason, p.expected = "RESUME_SENDING", x.Reason, version(x.ExpectedVersion)
		if !recon.ValidRef(x.Proof) {
			return Prepared{}, ErrInvalid
		}
	case Restore:
		p.action, p.reason, p.expected, p.position = "RESUME_RISK", x.Reason, version(x.ExpectedVersion), version(x.PositionVersion)
		if !(market.Source{Venue: "control", Pair: x.Instrument}).Valid() || p.position < 0 {
			return Prepared{}, ErrInvalid
		}
	default:
		return Prepared{}, ErrInvalid
	}
	if !catalog.ValidSubject(entity) || !orders.ValidID(c.CommandID()) || !text(p.reason) || p.action != "HALT" && p.expected < 1 {
		return Prepared{}, ErrInvalid
	}
	raw, _ := json.Marshal([]any{entity, p.action, c})
	sum := sha256.Sum256(raw)
	p.id, p.fingerprint = c.CommandID(), hex.EncodeToString(sum[:])
	return p, nil
}
