// Package identity defines actor and account authorization independently of
// transport, credential storage and the two listening addresses.
package identity

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrDenied  = errors.New("forbidden")
	ErrLogin   = errors.New("authentication required")
	ErrLimited = errors.New("request quota exceeded")
	ErrInvalid = errors.New("invalid identity request")
	key        = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
)

func ValidID(k string) bool { return key.MatchString(k) }

// The rights over the wallet. Whoever approves what is paid to a customer neither
// judges the applicant nor sets the limits of what needs an approval. Stopping is a
// right of its own, for people on duty who must not change anything else.
const (
	WalletCustomers   = "WALLET_CUSTOMER_READ"
	WalletCompliance  = "WALLET_COMPLIANCE"
	WalletPayouts     = "WALLET_PAYOUT_APPROVER"
	WalletPayoutsRead = "WALLET_PAYOUT_READ"
	WalletPolicies    = "WALLET_POLICY_ADMIN"
	WalletStops       = "WALLET_STOP"
)

type Surface string
type Role string
type Action string

const (
	Platform       Surface = "platform"
	Operations     Surface = "ops"
	Wallet         Surface = "wallet"
	Customer       Role    = "customer"
	CustomerReader Role    = "platform-reader"
	Trader         Role    = "dealer"
	Operator       Role    = "operator"
	OpsReader      Role    = "ops-reader"
	Read           Action  = "READ"
	Export         Action  = "EXPORT"
	Quote          Action  = "QUOTE"
	Trade          Action  = "TRADE"
	Manual         Action  = "MANUAL"
	Desk           Action  = "DESK"
	Halt           Action  = "HALT"
	OpsView        Action  = "OPS_VIEW"
	Configure      Action  = "CONFIGURE"
	UserAdmin      Action  = "USER_ADMIN"
	Resume         Action  = "RESUME_RISK"
	RestoreSending Action  = "RESUME_SENDING"
	Current        Action  = "SESSION"
	Renew          Action  = "RENEW"
	Logout         Action  = "LOGOUT"
	CashRegister   Action  = "CASH_REGISTER"
	CashReverse    Action  = "CASH_REVERSE"
	CashAllocate   Action  = "SETTLEMENT_ALLOCATE"
	Reconcile      Action  = "RECON_FOLLOWUP"
	Investigate    Action  = "EXTERNAL_REVIEW"
)

type Account struct {
	ID, Name string
	Internal bool
}
type Profile struct {
	Organization, Principal, Account string
	Role                             Role
	Accounts                         []Account
	Grants                           []string
	TradingLead                      bool
}

// Wallet customers are not institution profiles. No Role maps to Wallet, so
// no institution or staff session can ever authorize a request on it.
func (s Surface) Valid() bool { return s == Platform || s == Operations || s == Wallet }
func (p Profile) Surface() Surface {
	switch p.Role {
	case Customer, CustomerReader, Trader:
		return Platform
	case Operator, OpsReader:
		return Operations
	default:
		return ""
	}
}
func cleanName(n string) bool {
	return strings.TrimSpace(n) != "" && len(n) <= 128 && utf8.ValidString(n) && strings.IndexFunc(n, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}
func readGrant(g string) bool {
	switch g {
	case "OPS_CONTEXT", "AUDIT_READ", "STAFF_READ", "HEALTH_READ", "HEALTH_DETAIL", "REGISTRY_READ", "BENEFICIARY_READ", "JOURNAL_READ", "BALANCE_READ", "CHECKS_READ",
		"CONFIG_READ", "RISK_READ", "CASH_READ", "RECON_READ", "EXTERNAL_READ", "SETTLEMENT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", WalletCustomers, WalletPayoutsRead:
		return true
	}
	return strings.HasPrefix(g, "LEDGER_") && ValidID(g[len("LEDGER_"):])
}

func (p Profile) Valid() bool {
	if !ValidID(p.Organization) || !ValidID(p.Principal) || !p.Surface().Valid() || len(p.Accounts) == 0 && p.Surface() == Platform || len(p.Accounts) > 128 || len(p.Grants) > 128 {
		return false
	}
	known := make(map[string]bool)
	for _, a := range p.Accounts {
		if !ValidID(a.ID) || !cleanName(a.Name) || known[a.ID] {
			return false
		}
		known[a.ID] = true
	}
	if p.Role != Operator && p.TradingLead {
		return false
	}
	if p.Role == Customer || p.Role == CustomerReader {
		return len(p.Grants) == 0 && len(p.Accounts) == 1 && known[p.Account] && !p.Accounts[0].Internal
	}
	if p.Account != "" {
		return false
	}
	seen := make(map[string]bool)
	for _, g := range p.Grants {
		if !ValidID(g) || seen[g] || p.Role == OpsReader && !readGrant(g) || p.Role == Trader && g != "RISK_READ" {
			return false
		}
		seen[g] = true
	}
	if seen[WalletPayouts] && (seen[WalletCompliance] || seen[WalletPolicies]) {
		return false
	}
	// The records tell these people apart without regard to case, so their numbers have only one.
	return !seen[WalletCompliance] && !seen[WalletPolicies] && !seen[WalletStops] || p.Principal == strings.ToLower(p.Principal)
}

type Access struct {
	Action            Action
	Account, Resource string
}

// The account header may select a grant, never create one. The institution of
// a customer is fixed even if a hostile request supplies a different target.
func (p Profile) Authorize(site Surface, r Access) (string, error) {
	if !p.Valid() || p.Surface() != site {
		return "", ErrDenied
	}
	target := r.Account
	if p.Account != "" && target == "" {
		target = p.Account
	}
	if target != "" && !slices.ContainsFunc(p.Accounts, func(a Account) bool { return a.ID == target }) {
		return "", ErrDenied
	}
	var ok bool
	switch r.Action {
	case Read, Export:
		ok = site == Platform && target != ""
	case Quote, Trade:
		ok = (p.Role == Trader || p.Role == Customer) && target != ""
	case Manual:
		ok = p.Role == Trader && target != ""
	case Desk:
		ok = p.Role == Trader
	case Halt:
		ok = p.Role == Trader || p.Role == Operator && p.TradingLead && slices.Contains(p.Grants, string(Halt))
	case OpsView:
		ok = site == Operations
	case Configure:
		ok = p.Role == Operator && r.Resource != "" && slices.Contains(p.Grants, r.Resource)
	case UserAdmin:
		ok = p.Role == Operator && slices.Contains(p.Grants, string(UserAdmin))
	case Current, Renew, Logout:
		ok = true
	case Resume, RestoreSending:
		ok = p.Role == Operator && p.TradingLead && slices.Contains(p.Grants, string(r.Action))
	case CashRegister, CashReverse, CashAllocate, Reconcile, Investigate:
		ok = p.Role == Operator && target != "" && slices.Contains(p.Grants, string(r.Action))
	}
	if !ok {
		return "", ErrDenied
	}
	return target, nil
}

type Rules struct {
	Failures, LoginPerMinute, UserPerSecond, ClientPerSecond int
	Idle, Absolute                                           time.Duration
}

func (r Rules) Valid() bool {
	return min(r.Failures, r.LoginPerMinute, r.UserPerSecond, r.ClientPerSecond) > 0 &&
		max(r.Failures, r.LoginPerMinute, r.UserPerSecond, r.ClientPerSecond) <= 1000000 &&
		r.Idle >= time.Second && r.Absolute >= r.Idle && r.Absolute <= 24*time.Hour
}

type Credential struct {
	Salt, Hash, Box []byte `json:"-"`
}

func (c Credential) Valid() bool      { return len(c.Salt) == 16 && len(c.Hash) == 32 && len(c.Box) == 60 }
func (c Credential) String() string   { return "[credential]" }
func (c Credential) GoString() string { return c.String() }

type Session struct {
	Profile
	Revision  int64
	ExpiresAt time.Time
}

type Request struct {
	Surface                          Surface
	Organization, Address, RequestID string
	// Arrived is set for a halt alone. It may have to wait for the database, and
	// its session is judged by the moment it arrived.
	Arrived time.Time
}

func (r Request) Valid() bool {
	return r.Surface.Valid() && ValidID(r.Organization) && ValidID(r.RequestID) && r.Address != "" && len(r.Address) <= 64
}
