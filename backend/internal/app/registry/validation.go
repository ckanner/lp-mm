package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

var (
	ErrInvalid   = errors.New("invalid registry command")
	ErrProtected = errors.New("protected bank material unavailable")
	currency     = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,11}$`)
	digits       = regexp.MustCompile(`[0-9]{8}`)
	number       = regexp.MustCompile(`^[0-9]{8,34}$`)
	region       = regexp.MustCompile(`^[A-Z]{2}$`)
	reference    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func labelText(v string) bool {
	return utf8.ValidString(v) && len(v) > 0 && utf8.RuneCountInString(v) <= 120 &&
		strings.TrimSpace(v) == v &&
		strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func safeText(v string) bool { return !HasLongNumber(v) && labelText(v) }

// Independently verified payment evidence must reproduce the original
// target/v1 digest, even for a payee registered before grouped numbers
// were rejected. This check never admits a new registry entry.
func proofText(v string) bool { return !digits.MatchString(v) && labelText(v) }

func version(v string) bool {
	n, e := strconv.ParseInt(v, 10, 64)
	return e == nil && n > 0 && strconv.FormatInt(n, 10) == v
}

func validEdit(e Edit, label func(string) bool) bool {
	return orders.ValidID(e.OperationID) && label(e.Reason) && recon.ValidRef(e.Proof) && !number.MatchString(e.Proof) &&
		((e.Action == "CREATE" && e.ExpectedVersion == "0") ||
			((e.Action == "DISABLE" || e.Action == "RENAME" || e.Action == "REVEAL") && version(e.ExpectedVersion)))
}

func validDictionary(entity string, d DictionaryChange, label func(string) bool) bool {
	if !slices.Contains([]string{"ENTITY", "VENUE", "CURRENCY", "CHANNEL"}, d.Kind) || !catalog.ValidSubject(d.Code) ||
		(d.Kind == "ENTITY" && d.Code != entity) || (d.Kind == "CURRENCY" && !currency.MatchString(d.Code)) {
		return false
	}
	switch d.Action {
	case "CREATE":
		return label(d.Name) && ((d.Kind == "CHANNEL" && (d.ChannelType == "BANK" || d.ChannelType == "CHAIN" && (d.Code == "BITCOIN" || d.Code == "ETHEREUM"))) || (d.Kind != "CHANNEL" && d.ChannelType == ""))
	case "RENAME":
		return label(d.Name) && d.ChannelType == ""
	case "DISABLE":
		return d.Name == "" && d.ChannelType == ""
	}
	return false
}

func (b Bank) valid(label func(string) bool) bool {
	return label(b.Holder) && label(b.BankName) && region.MatchString(b.Region) && number.MatchString(b.Number) &&
		strings.Trim(b.Number, "0") != ""
}

func Assets(a []string) bool {
	if len(a) == 0 || len(a) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, v := range a {
		if !currency.MatchString(v) || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

func validExternal(x ExternalChange, label func(string) bool, original bool) bool {
	if !orders.ValidID(x.ID) || number.MatchString(x.ID) {
		return false
	}
	if x.Action == "DISABLE" {
		return x.Kind == "" && x.Name == "" && x.Provider == "" && x.AccountAlias == "" && x.Assets == nil && x.Bank == nil
	}
	if x.Action != "CREATE" || !label(x.Name) || !catalog.ValidSubject(x.Provider) ||
		!catalog.ValidSubject(x.AccountAlias) || digits.MatchString(x.AccountAlias) || !Assets(x.Assets) {
		return false
	}
	switch x.Kind {
	case "BANK":
		for _, a := range x.Assets {
			if _, e := amount.FiatScale(a); e != nil {
				return false
			}
		}
		return x.Bank != nil && x.Bank.valid(label) && (original || !HasLongNumber(x.AccountAlias))
	case "CEX", "BROKER":
		return x.Bank == nil
	}
	return false
}

func owner(kind, party string) bool {
	return kind == "OWN" && party == "" || kind == "CUSTOMER" && catalog.ValidSubject(party)
}

func validTarget(x RecipientChange, label func(string) bool) bool {
	if !owner(x.OwnerKind, x.Party) || !currency.MatchString(x.Currency) || !catalog.ValidSubject(x.Channel) {
		return false
	}
	if x.Bank != nil {
		_, e := amount.FiatScale(x.Currency)
		return e == nil && x.Network == "" && x.Tag == "" && x.Address == "" && x.Bank.valid(label)
	}
	return x.Channel == x.Network && address.Valid(x.Currency, x.Network, x.Address, x.Tag)
}

func validRecipient(x RecipientChange, label func(string) bool) bool {
	if !orders.ValidID(x.ID) || number.MatchString(x.ID) {
		return false
	}
	if x.Action == "DISABLE" {
		return x == (RecipientChange{Edit: x.Edit, ID: x.ID})
	}
	return x.Action == "CREATE" && validTarget(x, label)
}

func validReveal(r Reveal) bool {
	if r.Action != "REVEAL" || !orders.ValidID(r.ID) {
		return false
	}
	if r.Target == "EXTERNAL" {
		return r == (Reveal{Edit: r.Edit, Target: r.Target, ID: r.ID})
	}
	scale, e := amount.FiatScale(r.Currency)
	n, err := amount.ParsePositive(r.Amount, scale)
	return r.Target == "RECIPIENT" && orders.ValidID(r.MovementID) && r.MovementID != r.OperationID && orders.ValidID(r.LegID) &&
		e == nil && err == nil && n.String() == r.Amount && recon.ValidRef(r.LedgerKey) && orders.ValidID(r.ExternalID) && version(r.ExternalRevision)
}

func digest(v any) string {
	data, _ := json.Marshal(v)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// Preview derives both the immutable posting key and its display label.
// Ledger identity includes currency as a separate column, so generated keys
// remain stable across a broker's base and quote accounts.
func Preview(entity string, d Dimensions) (Account, error) {
	// CUSTODY and every wallet_ subaccount belong to the wallet book, which has
	// no operator form. Neither can be opened, previewed or disabled here.
	if !catalog.ValidSubject(entity) || !catalog.ValidSubject(d.Owner) || !recon.ValidRef(d.Subaccount) || !currency.MatchString(d.Currency) ||
		strings.HasPrefix(d.Subaccount, "wallet_") {
		return Account{}, ErrInvalid
	}
	category := d.Role
	switch d.Role {
	case "CLIENT":
		if d.Subaccount != "SETTLEMENT" && d.Subaccount != "UNALLOCATED" {
			return Account{}, ErrInvalid
		}
	case "TRADING", "FEE", "EQUITY":
		if d.Owner != entity || digits.MatchString(d.Subaccount) {
			return Account{}, ErrInvalid
		}
	case "VENUE", "BANK":
		if !catalog.ValidSubject(d.Subaccount) || digits.MatchString(d.Subaccount) || d.Role == "BANK" && HasLongNumber(d.Subaccount) {
			return Account{}, ErrInvalid
		}
	case "BROKER_POSITION", "BROKER_MARGIN":
		suffix := "." + strings.ToLower(strings.TrimPrefix(d.Role, "BROKER_"))
		alias, ok := strings.CutSuffix(d.Subaccount, suffix)
		if !ok || !catalog.ValidSubject(alias) || digits.MatchString(alias) {
			return Account{}, ErrInvalid
		}
		category = "BROKER"
	default:
		return Account{}, ErrInvalid
	}
	return ledgerAccount(entity, d, category), nil
}

// ClientDeposit derives the separate collateral ledger for an approved
// client opening. The public Preview command must not offer this role.
func ClientDeposit(entity, party, asset string) Account {
	d := Dimensions{Role: "MARGIN", Owner: party, Subaccount: "DEPOSIT", Currency: asset}
	return ledgerAccount(entity, d, d.Role)
}

func ledgerAccount(entity string, d Dimensions, category string) Account {
	key := "A-" + digest([]string{entity, d.Role, d.Owner, d.Subaccount})[:40]
	return Account{Dimensions: d, LedgerKey: key, Category: category, Name: DisplayName(d), Balance: "0"}
}

func DisplayName(d Dimensions) string {
	return strings.Join([]string{d.Role, d.Owner, d.Subaccount, d.Currency}, " / ")
}

// Accounts returns only roles generated from the authoritative mapping.
// Callers operate on an already validated, active external registration.
func (x ExternalChange) Accounts(entity string) ([]Account, error) {
	roles := map[string][]string{"CEX": {"VENUE"}, "BANK": {"BANK"}, "BROKER": {"BROKER_POSITION", "BROKER_MARGIN"}}[x.Kind]
	if len(roles) == 0 || !Assets(x.Assets) {
		return nil, ErrInvalid
	}
	var out []Account
	for _, role := range roles {
		sub := x.AccountAlias
		if x.Kind == "BROKER" {
			sub += "." + strings.ToLower(strings.TrimPrefix(role, "BROKER_"))
		}
		for _, asset := range x.Assets {
			a, e := Preview(entity, Dimensions{role, x.Provider, sub, asset})
			if e != nil {
				return nil, e
			}
			a.ExternalID = x.ID
			out = append(out, a)
		}
	}
	return out, nil
}
