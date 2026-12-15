// Package receipts verifies one independently signed inbound USDT observation.
// It never registers cash, opens accounts or changes settlement state.
package receipts

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

// MaxBytes bounds each input separately. Readers should stop after MaxBytes+1.
const MaxBytes = 4096

var ErrInvalid = errors.New("invalid receipt or authority")

// Field names, order and spelling are part of the signed v1 protocol.
// The independent policy binds exactly one installation, signer and account.
type authority struct {
	Instance, Entity, Verifier, Party, ExternalID, ExternalVersion string
	LedgerKey, Counter, Source, PublicKey, ValidFrom, ValidUntil   string
}

type receipt struct {
	Policy, Kind, Currency, Network, Proof, Reference string
	Amount, OccurredAt, IssuedAt                      string
}

type signedReceipt struct {
	Receipt   receipt
	Signature string
}

// Round-trip against fixed, fully populated structs. This also rejects duplicate
// keys, case-insensitive aliases, unknown fields, nulls and alternative escapes.
func canonical(raw []byte, dst any) bool {
	if len(raw) > MaxBytes || json.Unmarshal(raw, dst) != nil {
		return false
	}
	b, _ := json.Marshal(dst) // The only wire types contain strings and structs.
	return bytes.Equal(raw, b)
}

func lowerHex(text string, size int) []byte {
	if len(text) != 2*size {
		return nil
	}
	b, err := hex.DecodeString(text)
	if err != nil || hex.EncodeToString(b) != text {
		return nil
	}
	return b
}

// Provisioning screens noncanonical encodings and the known low-order
// public values. This is not key generation or proof of possession. Only
// ed25519.Verify authenticates an observation against the provisioned key.
func signerEncoding(key []byte) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	y := [ed25519.PublicKeySize]byte(key)
	y[31] &= 0x7f // Ignore the sign bit when comparing public encodings.
	slices.Reverse(y[:])
	n := hex.EncodeToString(y[:])
	// Require 1 < y < p-1 and exclude the two order-eight coordinates.
	return n > "0000000000000000000000000000000000000000000000000000000000000001" &&
		n < "7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffec" &&
		n != "05fc536d880238b13933c6d305acdfd5f098eff289f4c345b027b2c28f95e826" &&
		n != "7a03ac9277fdc74ec6cc392cfa53202a0f67100d760b3cba4fd84d3d706a17c7"
}

func stamp(s string) time.Time {
	t, err := time.Parse(mv.Stamp, s)
	if err != nil || t.UnixMilli() <= 0 || t.Format(mv.Stamp) != s {
		return time.Time{}
	}
	return t
}

func parsePolicy(raw []byte, instance string, now time.Time) (authority, ed25519.PublicKey, error) {
	var a authority
	if !canonical(raw, &a) || lowerHex(instance, sha256.Size) == nil || a.Instance != instance ||
		a.Entity != "issuer" || a.Verifier != "receipt-source" || a.Source != "user-credit" ||
		!catalog.ValidSubject(a.Party) || !orders.ValidID(a.ExternalID) ||
		!recon.ValidRef(a.LedgerKey) || !recon.ValidRef(a.Counter) || a.LedgerKey == a.Counter {
		return authority{}, nil, ErrInvalid
	}
	revision, err := strconv.ParseInt(a.ExternalVersion, 10, 64)
	key := lowerHex(a.PublicKey, ed25519.PublicKeySize)
	from, until := stamp(a.ValidFrom), stamp(a.ValidUntil)
	if err != nil || revision <= 0 || revision == math.MaxInt64 || strconv.FormatInt(revision, 10) != a.ExternalVersion ||
		from.IsZero() || now.Before(from) || !now.Before(until) || !signerEncoding(key) {
		return authority{}, nil, ErrInvalid
	}
	return a, key, nil
}

// Check validates the exact policy bytes before provisioning their digest.
// This does not attest to a receipt or establish any database authorization.
func Check(policy []byte, instance string, now time.Time) error {
	_, _, err := parsePolicy(policy, instance, now)
	return err
}

// Verify requires an independently provisioned policy, the installation's
// expected fingerprint and the primary's current time. The caller must still
// check current account bindings and deduplicate in the import transaction.
func Verify(policy, envelope []byte, instance string, now time.Time) (mv.Verification, error) {
	a, key, err := parsePolicy(policy, instance, now)
	var signed signedReceipt
	if err != nil || !canonical(envelope, &signed) {
		return mv.Verification{}, ErrInvalid
	}
	r := signed.Receipt
	at, issued := stamp(r.OccurredAt), stamp(r.IssuedAt)
	scope := sha256.Sum256(policy)
	if r.Policy != hex.EncodeToString(scope[:]) || r.Kind != "RECEIPT" || r.Currency != "USDT" ||
		r.Network != "ETHEREUM" || lowerHex(r.Reference, sha256.Size) == nil ||
		at.Before(stamp(a.ValidFrom)) || issued.Before(at) || now.Before(issued) {
		return mv.Verification{}, ErrInvalid
	}
	sig := lowerHex(signed.Signature, ed25519.SignatureSize)
	body, _ := json.Marshal(r)
	if !ed25519.Verify(key, append([]byte("lpmm/receipt/v1\n"), body...), sig) {
		return mv.Verification{}, ErrInvalid
	}
	leg := mv.Leg{
		LegID: "in", ExternalID: a.ExternalID, ExternalVersion: a.ExternalVersion,
		LedgerKey: a.LedgerKey, Source: a.Source, Channel: r.Network, Network: r.Network,
		Currency: r.Currency, Amount: r.Amount, Reference: r.Reference, Proof: r.Proof,
	}
	v := mv.Verification{
		Entity: a.Entity, Verifier: a.Verifier, Party: a.Party, Kind: r.Kind,
		Legs: []mv.Evidence{{Leg: leg, Counter: a.Counter, OccurredAt: r.OccurredAt}},
	}
	// Validate using the same identifiers, scales and direction rules as the
	// journal. Discard the sealed copy so VerifyMovement receives the original.
	if _, err := v.Seal(); err != nil {
		return mv.Verification{}, ErrInvalid
	}
	return v, nil
}
