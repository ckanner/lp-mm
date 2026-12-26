package postgres

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

const (
	policyLife = 7 * 24 * time.Hour
	stopTries  = 2
)

// errStopHeld says that somebody else has the series for too long. Nothing is stopped.
var errStopHeld = opError(ops.PolicyHeld)

// appliedPolicy is the version of a series that applies. Zero is none.
type appliedPolicy struct {
	version int64
	content walletpolicy.Columns
}

func (p appliedPolicy) text() string {
	if p.version == 0 {
		return ""
	}
	return p.content.Text()
}

func policyColumns(raw []byte) (walletpolicy.Columns, error) {
	var out walletpolicy.Columns
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return nil, ErrInvalid
	}
	return out, nil
}

func (f *Facts) currentPolicy(ctx context.Context, entity, kind, key string) (appliedPolicy, error) {
	rows, err := f.q.WalletPolicies(ctx, db.WalletPoliciesParams{Entity: entity, Kind: kind, Key: key})
	if err != nil || len(rows) == 0 {
		return appliedPolicy{}, err
	}
	content, err := policyColumns(rows[0].Content)
	return appliedPolicy{rows[0].Version, content}, err
}

// heldPolicy reads what applies, and nobody publishes meanwhile. Alone, nobody else acts
// under it either. The lock and the version are two statements: one of them would read
// before it waits.
func (f *Facts) heldPolicy(ctx context.Context, entity, kind, key string, alone bool) (appliedPolicy, error) {
	if err := f.q.LockWalletPolicy(ctx, db.LockWalletPolicyParams{Kind: kind, Entity: entity, Key: key, Alone: alone}); err != nil {
		return appliedPolicy{}, err
	}
	return f.currentPolicy(ctx, entity, kind, key)
}

// publishPolicy writes the version of a proposal that is decided. Every kind has its table.
func (f *Facts) publishPolicy(ctx context.Context, entity, proposal, kind string, first bool) (version int64, err error) {
	switch {
	case kind == walletpolicy.Limits:
		version, err = f.q.PublishWithdrawLimits(ctx, db.PublishWithdrawLimitsParams{Entity: entity, ProposalID: proposal})
	case kind == walletpolicy.Fees:
		version, err = f.q.PublishWithdrawFees(ctx, db.PublishWithdrawFeesParams{Entity: entity, ProposalID: proposal})
	case kind == walletpolicy.Recon:
		version, err = f.q.PublishReconLimits(ctx, db.PublishReconLimitsParams{Entity: entity, ProposalID: proposal})
	case first:
		version, err = f.q.StartWalletControl(ctx, db.StartWalletControlParams{Entity: entity, ProposalID: proposal})
	default:
		version, err = f.q.MoveWalletControl(ctx, db.MoveWalletControlParams{Entity: entity, ProposalID: proposal})
	}
	return version, err
}

// writePolicy records one command about a policy. The database checks again what was
// checked here, so its refusal is a mistake of this program, and no conflict that goes
// away by loading the page again.
func (f *Facts) writePolicy(ctx context.Context, s ops.Operator, intent ops.WalletIntent, apply func(context.Context) (ops.Receipt, error)) (ops.Receipt, error) {
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: intent, apply: func(ctx context.Context) (opResult, error) {
		out, err := apply(ctx)
		if known := classify(err); errors.Is(known, ErrConflict) || errors.Is(known, ErrInvalid) {
			slog.ErrorContext(ctx, "数据库拒绝了程序认为可以写入的钱包策略", "operation", intent.CommandID(), "action", intent.Action(), "code", sqlState(err))
			err = opError(ops.PolicyRefused)
		}
		return opResult{Receipt: out}, err
	}})
}

func policyReceipt(status, action, kind, key string, version int64, before, after string) ops.Receipt {
	return ops.Receipt{Status: status, Audit: &ops.Audit{Section: "wallet-policy", Kind: action, ResourceID: kind + ":" + key, Version: opNumber(version), OldValue: before, NewValue: after}}
}

// proposePolicy writes down what somebody wants to apply. Nothing changes by it.
func (f *Facts) proposePolicy(ctx context.Context, s ops.Operator, c ops.PolicyProposal) (ops.Receipt, error) {
	kind, known := walletpolicy.Find(c.Kind, c.Key)
	expected := opID(c.ExpectedVersion, "")
	if !known || expected == 0 && c.ExpectedVersion != "0" {
		return ops.Receipt{}, opInvalid()
	}
	content, err := kind.Check(c.Key, c.Content)
	if err != nil {
		return ops.Receipt{}, opInvalid()
	}
	intent := c.Intent(s.Entity)
	return f.writePolicy(ctx, s, intent, func(ctx context.Context) (ops.Receipt, error) {
		// A stop at the same moment ends this one too, or comes before it.
		now, err := f.heldPolicy(ctx, s.Entity, c.Kind, c.Key, false)
		if err != nil {
			return ops.Receipt{}, err
		}
		if now.version != expected {
			return ops.Receipt{}, opVersion(now.version)
		}
		if now.version > 0 && content.Equal(now.content) {
			return ops.Receipt{}, opError(ops.PolicySame)
		}
		return policyReceipt(ops.PolicyProposed, intent.Action(), c.Kind, c.Key, now.version, now.text(), content.Text()), f.q.ProposeWalletPolicy(ctx, db.ProposeWalletPolicyParams{Entity: s.Entity, ProposalID: c.OperationID, Kind: c.Kind, Key: c.Key, Expected: expected,
			Content: []byte(content.Text()), Reason: c.Reason, Actor: s.Actor, LifeUs: micros(policyLife)})
	})
}

// decidePolicy lets another person publish a proposal or refuse it, and its author take
// it back.
func (f *Facts) decidePolicy(ctx context.Context, s ops.Operator, c ops.PolicyDecision) (ops.Receipt, error) {
	if !identity.ValidID(c.ProposalID) || c.Consent != ops.Agree && c.Consent != ops.Refuse {
		return ops.Receipt{}, opInvalid()
	}
	intent := c.Intent(s.Entity)
	return f.writePolicy(ctx, s, intent, func(ctx context.Context) (ops.Receipt, error) {
		var now appliedPolicy
		if c.Consent == ops.Agree {
			// A stop has the series alone before it ends the proposals, so this does too.
			series, err := f.q.WalletProposalSeries(ctx, db.WalletProposalSeriesParams{Entity: s.Entity, ProposalID: c.ProposalID})
			if err != nil {
				return ops.Receipt{}, err
			}
			if now, err = f.heldPolicy(ctx, s.Entity, series.Kind, series.Key, true); err != nil {
				return ops.Receipt{}, err
			}
		}
		plan, err := f.q.LockWalletProposal(ctx, db.LockWalletProposalParams{Entity: s.Entity, ProposalID: c.ProposalID})
		if err != nil {
			return ops.Receipt{}, err
		}
		if plan.Status == ops.PolicyStale && c.Consent == ops.Agree {
			return ops.Receipt{}, opVersion(now.version)
		}
		if plan.Status != ops.PolicyProposed {
			return ops.Receipt{}, opError(ops.PolicyDecided)
		}
		decided := db.DecideWalletProposalParams{Entity: s.Entity, ProposalID: c.ProposalID, Status: ops.PolicyRejected, Actor: s.Actor, DecisionID: c.OperationID, Reason: c.Reason}
		if c.Consent == ops.Refuse {
			_, err = f.q.DecideWalletProposal(ctx, decided) // It is never too late to clear one away.
			return policyReceipt(ops.PolicyRejected, intent.Action(), plan.Kind, plan.Key, plan.ExpectedVersion, ops.PolicyProposed, ops.PolicyRejected), err
		}
		content, err := f.approvable(ctx, s, c.ProposalID, plan, now)
		if err != nil {
			return ops.Receipt{}, err
		}
		decided.Status = ops.PolicyProposed // Until its version is there.
		intime, err := f.q.DecideWalletProposal(ctx, decided)
		if err != nil {
			return ops.Receipt{}, err
		}
		if !intime {
			return ops.Receipt{}, opError(ops.PolicyLate)
		}
		version, err := f.publishPolicy(ctx, s.Entity, c.ProposalID, plan.Kind, now.version == 0)
		return policyReceipt(ops.PolicyPublished, intent.Action(), plan.Kind, plan.Key, version, now.text(), content.Text()), err
	})
}

// approvable gives the content once nothing is in the way of the proposal. What applies
// is held alone since before the proposal was read.
func (f *Facts) approvable(ctx context.Context, s ops.Operator, proposal string, plan db.LockWalletProposalRow, now appliedPolicy) (walletpolicy.Columns, error) {
	if plan.RequestedBy == s.Actor {
		return nil, opError(kyc.SamePerson)
	}
	if there, err := f.stillMay(ctx, s.Entity, plan.RequestedBy, identity.WalletPolicies, proposal); err != nil || !there {
		return nil, cmp.Or(err, opError(kyc.Lapsed))
	}
	if now.version != plan.ExpectedVersion {
		return nil, opVersion(now.version)
	}
	content, err := policyColumns(plan.Content)
	if err != nil {
		return nil, err
	}
	// The rules may have become stricter since the proposal.
	kind, known := walletpolicy.Find(plan.Kind, plan.Key)
	if !known {
		return nil, opInvalid()
	}
	if same, err := kind.Check(plan.Key, content); err != nil || !same.Equal(content) {
		return nil, opInvalid()
	}
	return content, nil
}

// stopPolicy takes effect at once. It goes by what applies under the lock, and leaves
// everything else as it is there. Whatever was proposed until then has ended, also where
// nothing was open: starting again takes a new proposal and two people.
func (f *Facts) stopPolicy(ctx context.Context, s ops.Operator, c ops.PolicyStop) (ops.Receipt, error) {
	kind, known := walletpolicy.Find(c.Kind, c.Key)
	if !known || kind.Stop == nil {
		return ops.Receipt{}, opInvalid()
	}
	intent := c.Intent(s.Entity)
	out, err := f.writePolicy(ctx, s, intent, func(ctx context.Context) (ops.Receipt, error) {
		if err := f.bound(ctx, stopWait, 0); err != nil {
			return ops.Receipt{}, err
		}
		now, err := f.heldPolicy(ctx, s.Entity, c.Kind, c.Key, true)
		if err != nil {
			return ops.Receipt{}, err
		}
		if err = f.q.EndWalletProposals(ctx, db.EndWalletProposalsParams{Entity: s.Entity, Kind: c.Kind, Key: c.Key, Actor: s.Actor, DecisionID: c.OperationID, Reason: c.Reason}); err != nil {
			return ops.Receipt{}, err
		}
		content := now.content
		if now.version > 0 {
			content = kind.Stopped(content)
		}
		if content.Equal(now.content) {
			return policyReceipt(ops.PolicyUnchanged, intent.Action(), c.Kind, c.Key, now.version, now.text(), now.text()), nil
		}
		if err = f.q.StopWalletPolicy(ctx, db.StopWalletPolicyParams{Entity: s.Entity, ProposalID: c.OperationID, Kind: c.Kind, Key: c.Key, Expected: now.version,
			Content: []byte(content.Text()), Reason: c.Reason, Actor: s.Actor, LifeUs: micros(policyLife)}); err != nil {
			return ops.Receipt{}, err
		}
		version, err := f.publishPolicy(ctx, s.Entity, c.OperationID, c.Kind, false)
		return policyReceipt(ops.PolicyPublished, intent.Action(), c.Kind, c.Key, version, now.text(), content.Text()), err
	})
	if sqlState(err) == "55P03" {
		slog.ErrorContext(ctx, "停用钱包策略没有生效，等锁超时", "kind", c.Kind, "key", c.Key)
		err = errStopHeld
	}
	return out, err
}

// walletPolicies gives every series that this program knows, in one order.
func (f *Facts) walletPolicies(ctx context.Context, s ops.Operator) (ops.WalletPolicyPage, error) {
	if !s.ReadsPolicies() {
		return ops.WalletPolicyPage{}, opForbidden()
	}
	now, err := f.ClockUS(ctx)
	if err != nil {
		return ops.WalletPolicyPage{}, err
	}
	rows, err := f.q.WalletPolicies(ctx, db.WalletPoliciesParams{Entity: s.Entity})
	if err != nil {
		return ops.WalletPolicyPage{}, err
	}
	page := ops.WalletPolicyPage{AsOf: opStamp(now), Items: []ops.WalletPolicy{}}
	for _, kind := range walletpolicy.Kinds {
		for _, key := range kind.Keys {
			item := ops.WalletPolicy{Kind: kind.Name, Key: key, Version: "0", Stoppable: kind.Stop != nil, Stopped: kind.Stop != nil}
			if i := slices.IndexFunc(rows, func(r db.WalletPoliciesRow) bool { return r.Kind == kind.Name && r.Key == key }); i >= 0 {
				r := rows[i]
				if item.Content, err = policyColumns(r.Content); err != nil {
					return ops.WalletPolicyPage{}, err
				}
				item.Stopped = item.Stoppable && kind.Stopped(item.Content).Equal(item.Content)
				item.Version, item.ProposalID, item.Reason, item.RequestedBy, item.PublishedAt = opNumber(r.Version), r.ProposalID, r.Reason, r.RequestedBy, opOptionalTime(r.DecidedUs)
				if !r.Stop {
					item.ApprovedBy = r.DecidedBy
				}
			}
			page.Items = append(page.Items, item)
		}
	}
	return page, nil
}

func (f *Facts) walletProposals(ctx context.Context, s ops.Operator, q ops.Query) (ops.WalletProposalPage, error) {
	none := ops.WalletProposalPage{}
	if !s.ReadsPolicies() {
		return none, opForbidden()
	}
	if q.Status != "" && !slices.Contains(ops.ProposalStates, q.Status) || (q.Kind == "") != (q.ResourceID == "") {
		return none, opInvalid()
	}
	if _, known := walletpolicy.Find(q.Kind, q.ResourceID); q.Kind != "" && !known {
		return none, opInvalid()
	}
	c, size, err := pageFor(s, ops.Query{Resource: q.Resource, Section: q.Status, Scope: q.Kind, ID: q.ResourceID, Limit: q.Limit, Cursor: q.Cursor})
	if err != nil {
		return none, err
	}
	now, err := f.ClockUS(ctx)
	if err != nil {
		return none, err
	}
	rows, err := f.q.WalletProposals(ctx, db.WalletProposalsParams{Entity: s.Entity, Kind: q.Kind, Key: q.ResourceID, State: q.Status, BeforeUs: c.At, BeforeID: c.Last, MaxRows: size + 1})
	if err != nil {
		return none, err
	}
	page := ops.WalletProposalPage{AsOf: opStamp(now), Items: []ops.WalletProposal{}}
	if len(rows) > int(size) {
		rows = rows[:size]
		c.Last, c.At = rows[size-1].ProposalID, rows[size-1].RequestedUs
		page.NextCursor = c.encode()
	}
	for _, r := range rows {
		content, err := policyColumns(r.Content)
		if err != nil {
			return none, err
		}
		page.Items = append(page.Items, ops.WalletProposal{ProposalID: r.ProposalID, Kind: r.Kind, Key: r.Key, ExpectedVersion: opNumber(r.ExpectedVersion), CurrentVersion: opNumber(r.CurrentVersion),
			PublishedVersion: opNumber(r.PublishedVersion), Content: content, Stop: r.Stop, Reason: r.Reason, Status: r.State, RequestedBy: r.RequestedBy, RequestedAt: opStamp(r.RequestedUs), ExpiresAt: opStamp(r.ExpiresUs),
			DecidedBy: r.DecidedBy, DecidedAt: opOptionalTime(r.DecidedUs), DecisionReason: r.DecisionReason, Actions: proposalActions(s, r)})
	}
	return page, nil
}

// proposalActions leaves out what the server would refuse. Whoever proposed something
// takes it back, and what is overtaken or too late can only be cleared away.
func proposalActions(s ops.Operator, r db.WalletProposalsRow) []string {
	switch {
	case r.DecidedBy != "" || !s.CanWrite(identity.WalletPolicies):
		return []string{}
	case r.State != ops.PolicyProposed || r.RequestedBy == s.Actor:
		return []string{ops.Refuse}
	}
	return []string{ops.Agree, ops.Refuse}
}
