package operations

import (
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Request has one selected operation. The route descriptor supplies the path
// fields. The payload never supplies the current actor, grants or organization.
type Request struct {
	Query   Query
	Command Command
}

// RuleHistory requires a separate audit read. It is not part of Receipt.
type RuleHistory struct {
	Audit  Audit                    `json:"audit"`
	Status string                   `json:"status"`
	Detail *policyboard.AppliedRule `json:"detail,omitempty"`
}

// MovementCommand is a funds request, with preview and commit subject to
// the same admission grant. Only the movement adapter executes the intent.
type MovementCommand interface {
	Command
	PreviewOnly() bool
}
type UserChange struct {
	OperationID     string `json:"operationId"`
	Party           string `json:"party"`
	Principal       string `json:"principal"`
	ExpectedVersion string `json:"expectedVersion"`
	Role            string `json:"role"`
	Enabled         bool   `json:"enabled"`
	Unlock          bool   `json:"unlock"`
	Reason          string `json:"reason"`
}

func (c UserChange) CommandID() string            { return c.OperationID }
func (c UserChange) UserAction() (string, string) { return c.Party, c.Reason }

type CustomerPage struct {
	AsOf       string     `json:"asOf"`
	Items      []Customer `json:"items"`
	NextCursor string     `json:"nextCursor"`
}
type Customer struct {
	Party     string `json:"party"`
	Principal string `json:"principal"`
	Role      string `json:"role"`
	Enabled   bool   `json:"enabled"`
	Locked    bool   `json:"locked"`
	Version   string `json:"version"`
}

func Scope(session id.Session) Operator {
	s := Operator{Entity: session.Organization, Actor: session.Principal, Role: string(session.Role), TradingLead: session.TradingLead, Revision: session.Revision, Grants: slices.Clone(session.Grants)}
	for _, a := range session.Accounts {
		s.Parties = append(s.Parties, a.ID)
		if !a.Internal {
			s.Customers = append(s.Customers, a.ID)
		}
	}
	s.AllParties, s.AllAccounts = s.Has("OPS_ALL_PARTIES"), s.Has("OPS_ALL_ACCOUNTS")
	for _, g := range s.Grants {
		if name, ok := strings.CutPrefix(g, "LEDGER_"); ok {
			s.Accounts = append(s.Accounts, name)
		}
	}
	return s
}
func (s Operator) Manages(party string) bool {
	return s.CanWrite("USER_ADMIN") && slices.Contains(s.Customers, party)
}

func (r Request) Access() (id.Access, error) {
	q := r.Query
	if r.Command == nil {
		if q.Resource == "customer-users" {
			return id.Access{Action: id.UserAdmin, Account: q.ID}, nil
		}
		if q.Resource == "wallet-application" || q.Resource == "wallet-recovery" { // Whose papers somebody has opened, or tried to.
			return id.Access{Action: id.OpsView, Resource: q.Resource + ":" + q.ID}, nil
		}
		return id.Access{Action: id.OpsView, Resource: q.Resource}, nil
	}
	if q != (Query{}) {
		return id.Access{}, id.ErrInvalid
	}
	// Only USER_ADMIN and CONFIGURE can be checked without exposing an
	// untrusted target account in the admission request. Configure consumes
	// the exact named grant. The business transaction additionally resolves
	// the actual institution and asset scope from locked server-side records.
	a := id.Access{Action: id.Configure}
	switch c := r.Command.(type) {
	case BalanceExport:
		a.Resource = "BALANCE_EXPORT"
	case reconboard.BankEntry:
		a.Resource = reconboard.EnterBank
	case reconboard.Verification:
		a.Resource = reconboard.Verify
	case policyboard.Change:
		a.Resource = "RULE_MANAGE"
	case policyboard.Halt:
		a = id.Access{Action: id.Halt, Resource: "HALT"}
	case policyboard.Resume:
		a = id.Access{Action: id.RestoreSending, Resource: "HALT"}
	case policyboard.Restore:
		a = id.Access{Action: id.Resume, Resource: "RESUME_RISK"}
	case registry.DictionaryChange:
		a.Resource = "DICTIONARY_MANAGE"
	case registry.ExternalChange:
		a.Resource = "EXTERNAL_MANAGE"
	case registry.AccountChange:
		a.Resource = "ACCOUNT_MANAGE"
	case registry.RecipientChange:
		a.Resource = "RECIPIENT_MANAGE"
	case registry.Reveal:
		a.Resource = "BANK_REVEAL"
	case StaffChange:
		a.Resource = "STAFF_ADMIN"
	case UserChange:
		a = id.Access{Action: id.UserAdmin, Account: c.Party, Resource: c.Principal}
	case WalletDecision, RecoveryDecision, FieldView, PaperView:
		a.Resource = id.WalletCompliance
	case PolicyProposal, PolicyDecision:
		a.Resource = id.WalletPolicies
	case PolicyStop:
		a.Resource = id.WalletStops
	case Change:
		// Policy resource identifiers occupy a distinct namespace from role
		// grants. The adapter then requires the exact current catalogue key.
		kind, digest, ok := strings.Cut(c.ResourceID, "-")
		if !ok || !id.ValidID(c.ResourceID) || kind == "" || len(digest) != 24 || strings.Trim(digest, "0123456789abcdef") != "" {
			return id.Access{}, id.ErrInvalid
		}
		a.Resource = c.ResourceID
	case MovementCommand, CashEvent:
		a.Resource = string(id.CashRegister)
	case Reversal:
		a.Resource = string(id.CashReverse)
	case Followup:
		a.Resource = string(id.Reconcile)
	case Review:
		a.Resource = string(id.Investigate)
	case HedgeResume:
		a = id.Access{Action: id.RestoreSending, Resource: "HEDGE_RESUME"}
	case Allocation:
		a.Resource = string(id.CashAllocate)
	default:
		return id.Access{}, id.ErrInvalid
	}
	return a, nil
}

// RevealReceipt is only a response envelope. A replay has no disclosure.
type RevealReceipt struct {
	Receipt    Receipt              `json:"receipt"`
	Disclosure *registry.Disclosure `json:"disclosure,omitempty"`
}
