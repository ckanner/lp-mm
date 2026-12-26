package postgres

import (
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// RunOperations obtains the authenticated identity and locks the current
// authorization for the whole command. A platform ticket can never enter.
func (s *Store) RunOperations(ctx context.Context, r id.Request, rules id.Rules, t authn.Ticket, input ops.Request) (any, error) {
	if r.Surface != id.Operations {
		return nil, id.ErrDenied
	}
	access, e := input.Access()
	if e != nil {
		return nil, e
	}
	var data any
	var actor ops.Operator
	// Fill cursors select a delivery window, never the facts used for a
	// decision. Do not feed them to the generic SQL list cursor parser.
	query := input.Query
	if query.Resource == "review" || query.Resource == "operations" {
		input.Query.Cursor = ""
	}
	err := s.WithAccess(ctx, r, rules, t, access, func(f *Facts, g Grant) error {
		var err error
		actor = ops.Scope(g.Session)
		actor.RequestID, actor.Peer = r.RequestID, r.Address
		switch input.Command.(type) {
		case movements.Command:
			data, err = f.movementCommand(ctx, actor, hex.EncodeToString(t.Digest()), input.Command.(movements.Command))
		case ops.BalanceExport, reconboard.BankEntry, reconboard.Verification:
			data, err = f.writeFinance(ctx, actor, input.Command)
		case policyboard.Change, policyboard.Halt, policyboard.Resume, policyboard.Restore:
			data, err = f.writeBoard(ctx, actor, input.Command)
		case registry.DictionaryChange, registry.AccountChange, registry.RecipientChange, registry.ExternalChange, registry.Reveal:
			data, err = f.writeRegistry(ctx, actor, hex.EncodeToString(t.Digest()), s.protector, input.Command)
		case ops.WalletDecision:
			data, err = f.decideWallet(ctx, actor, s.reviews, input.Command.(ops.WalletDecision))
		case ops.RecoveryDecision:
			data, err = f.decideRecovery(ctx, actor, s.reviews, input.Command.(ops.RecoveryDecision))
		case ops.PolicyProposal:
			data, err = f.proposePolicy(ctx, actor, input.Command.(ops.PolicyProposal))
		case ops.PolicyDecision:
			data, err = f.decidePolicy(ctx, actor, input.Command.(ops.PolicyDecision))
		case ops.PolicyStop:
			data, err = f.stopPolicy(ctx, actor, input.Command.(ops.PolicyStop))
		case ops.FieldView:
			data, err = f.viewFields(ctx, actor, s.reviews, input.Command.(ops.FieldView))
		case ops.PaperView:
			data, err = f.viewPaper(ctx, actor, s.reviews, input.Command.(ops.PaperView))
		default:
			if opWalletResource(input.Query.Resource) {
				data, err = f.readWallet(ctx, actor, s.reviews, input.Query)
			} else {
				data, err = f.operations(ctx, r, actor, input)
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	// An oversize reply must not roll back a committed fill or quarantine.
	return reviewDelivery(actor, query, data)
}
func (f *Facts) operations(ctx context.Context, r id.Request, s ops.Operator, in ops.Request) (any, error) {
	s.Peer = r.Address
	s.RequestID = r.RequestID
	if in.Command == nil {
		if in.Query.Resource == "customer-users" {
			return f.opCustomers(ctx, s, in.Query)
		}
		return f.ReadOperations(ctx, s, in.Query)
	}
	if c, ok := in.Command.(ops.StaffChange); ok {
		return f.writeCommand(ctx, s, c, func(ctx context.Context) (ops.Audit, error) { return f.changeStaff(ctx, r, s, c) })
	}
	if c, ok := in.Command.(ops.UserChange); ok {
		return f.WriteUserOperation(ctx, s, c, func(ctx context.Context) (ops.Audit, error) { return f.changeCustomer(ctx, r, s, c) })
	}
	return f.WriteOperations(ctx, s, in.Command)
}
func (f *Facts) opCustomers(ctx context.Context, s ops.Operator, q ops.Query) (ops.CustomerPage, error) {
	if !s.Manages(q.ID) {
		return ops.CustomerPage{}, opForbidden()
	}
	c, size, e := pageFor(s, q)
	if e != nil {
		return ops.CustomerPage{}, e
	}
	rows, e := f.q.OpsCustomers(ctx, db.OpsCustomersParams{Entity: s.Entity, Party: q.ID, Actor: s.Actor, AfterPrincipal: c.Last, BeforeUs: c.At, MaxRows: size + 1})
	if e != nil {
		return ops.CustomerPage{}, e
	}
	page := ops.CustomerPage{AsOf: opStamp(rows.AsOfUs)}
	if json.Unmarshal(rows.Items, &page.Items) != nil || page.Items == nil {
		return ops.CustomerPage{}, ErrInvalid
	}
	if len(page.Items) > int(size) {
		page.Items = page.Items[:size]
		c.Last, c.At = page.Items[size-1].Principal, rows.LastUs
		page.NextCursor = c.encode()
	}
	return page, nil
}
func customerStatus(role id.Role, enabled, locked bool) string {
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	if locked {
		state += " / locked"
	}
	return string(role) + " / " + state
}
func customerRole(role id.Role) bool { return role == id.Customer || role == id.CustomerReader }
func (f *Facts) changeCustomer(ctx context.Context, r id.Request, s ops.Operator, c ops.UserChange) (ops.Audit, error) {
	role := id.Role(c.Role)
	expected := opID(c.ExpectedVersion, "")
	if c.Principal == s.Actor || !s.Manages(c.Party) {
		return ops.Audit{}, opForbidden()
	}
	if !customerRole(role) || !id.ValidID(c.Principal) || expected == 0 {
		return ops.Audit{}, opInvalid()
	}
	row, e := f.q.LockOpsCustomer(ctx, db.LockOpsCustomerParams{Entity: s.Entity, Principal: c.Principal, Party: c.Party})
	if e != nil {
		return ops.Audit{}, e
	}
	p, e := decodeGrants(row.Profile, s.Entity, c.Principal)
	if e != nil || !customerRole(p.Role) || p.Account != c.Party {
		return ops.Audit{}, opForbidden()
	}
	if row.Revision != expected {
		return ops.Audit{}, opVersion(row.Revision)
	}
	if c.Unlock && !row.Locked || !c.Unlock && p.Role == role && c.Enabled == row.Enabled {
		return ops.Audit{}, opInvalid()
	}
	old := customerStatus(p.Role, row.Enabled, row.Locked)
	p.Role = role
	// Only profile, enablement and lock state may change. Credential fields
	// remain absent. PutIdentity revokes every prior session in this commit.
	saved, e := f.PutIdentity(ctx, r, s.Actor, IdentityChange{Profile: p, Expected: expected, Enabled: c.Enabled, Unlock: c.Unlock})
	if e != nil {
		return ops.Audit{}, e
	}
	return ops.Audit{Section: "users", Kind: "USER_ADMIN", ResourceID: p.Principal, OldValue: old, NewValue: customerStatus(role, c.Enabled, row.Locked && !c.Unlock), Version: opNumber(saved.ID)}, nil
}
