package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type IdentityChange struct {
	Profile         identity.Profile
	Credential      identity.Credential
	Expected        int64
	Enabled, Unlock bool
}

// PutIdentity is for trusted enrollment and authorized admin adapters only.
// Never bind an untrusted public body to IdentityChange or the actor argument.
// Revision changes invalidate sessions and cannot reset the spent TOTP step.
func (f *Facts) PutIdentity(ctx context.Context, r identity.Request, actor string, x IdentityChange) (Result, error) {
	return f.record(func() (Result, error) {
		p, c := x.Profile, x.Credential
		if !r.Valid() || r.Surface != identity.Operations || !identity.ValidID(actor) || !p.Valid() || p.Organization != r.Organization ||
			actor == p.Principal || x.Expected < 0 || x.Expected == 0 && (!c.Valid() || x.Unlock) ||
			x.Expected > 0 && (c.Salt != nil || c.Hash != nil || c.Box != nil) {
			return Result{}, identity.ErrInvalid
		}
		profile, _ := json.Marshal(p)
		var rev int64
		var err error
		if x.Expected == 0 {
			rev, err = f.q.CreateIdentity(ctx, db.CreateIdentityParams{EntityID: p.Organization, Principal: p.Principal, Profile: profile, Salt: c.Salt, PasswordHash: c.Hash, EncryptedFactor: c.Box, Enabled: x.Enabled})
		} else {
			rev, err = f.q.ChangeIdentity(ctx, db.ChangeIdentityParams{EntityID: p.Organization, Principal: p.Principal, Profile: profile, Enabled: x.Enabled, Unlock: x.Unlock, Revision: x.Expected})
			if errors.Is(err, pgx.ErrNoRows) {
				return Result{}, ErrConflict
			}
			if err == nil {
				err = f.dropSessions(ctx, p.Organization, p.Principal)
			}
		}
		if err != nil {
			return Result{}, err
		}
		if err = f.q.SaveIdentityHistory(ctx, db.SaveIdentityHistoryParams{EntityID: p.Organization, Principal: p.Principal, Revision: rev, Actor: actor, Profile: profile, Enabled: x.Enabled}); err != nil {
			return Result{}, err
		}
		ev := newAudit(r, actor, "IDENTITY")
		ev.Revision, ev.Resource = rev, p.Principal
		return Result{ID: rev}, f.q.AuditAccess(ctx, ev)
	})
}

func (f *Facts) dropSessions(ctx context.Context, org, user string) error {
	return f.q.DropPrincipalSessions(ctx, db.DropPrincipalSessionsParams{EntityID: org, Principal: user})
}

func newAudit(r identity.Request, user string, action identity.Action) db.AuditAccessParams {
	return db.AuditAccessParams{EntityID: r.Organization, RequestID: r.RequestID, Site: string(r.Surface), Peer: r.Address, Principal: user, Action: string(action), Outcome: "OK"}
}

// Do not roll back the failed-attempt counter or the security event when the
// user is denied. Conversely, never treat a failed audit/commit as successful.
func (s *Store) accessDecision(ctx context.Context, a admission, ev db.AuditAccessParams, fn func(*Facts, *db.AuditAccessParams) error) error {
	var decision error
	err := s.WithinFacts(ctx, func(f *Facts) error {
		if err := fn(f, &ev); err != nil {
			return err
		}
		switch ev.Outcome {
		case "OK", "ADMITTED":
		case "DENIED":
			decision = identity.ErrDenied
		case "LIMITED":
			decision = identity.ErrLimited
		default:
			decision = identity.ErrLogin
		}
		return f.audit(ctx, a, ev)
	})
	if err != nil {
		return err
	}
	return decision
}

func (f *Facts) quota(ctx context.Context, ev *db.AuditAccessParams, bucket, subject string, window int64, limit int) error {
	_, err := f.q.TryBudget(ctx, db.TryBudgetParams{EntityID: ev.EntityID, Bucket: bucket, Subject: subject, WindowNo: window, Capacity: int32(limit)})
	if errors.Is(err, pgx.ErrNoRows) {
		ev.Outcome = "LIMITED"
		return nil
	}
	return err
}

func (s *Store) Challenge(ctx context.Context, r identity.Request, user string, policy identity.Rules) (authn.Challenge, error) {
	var out authn.Challenge
	err := s.accessDecision(ctx, admission{}, newAudit(r, user, "LOGIN_ATTEMPT"), func(f *Facts, ev *db.AuditAccessParams) error {
		at, err := f.q.IdentityTime(ctx)
		if err != nil {
			return err
		}
		if err = f.quota(ctx, ev, "LOGIN", r.Address, at/60000, policy.LoginPerMinute); err != nil || ev.Outcome != "OK" {
			return err
		}
		row, err := f.q.LoginSecret(ctx, db.LoginSecretParams{EntityID: r.Organization, Principal: user})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = authn.Challenge{Credential: identity.Credential{Salt: row.Salt, Hash: row.PasswordHash, Box: row.EncryptedFactor}, Revision: row.Revision, Step: row.TimeStep}
		return err
	})
	if err != nil {
		return authn.Challenge{}, err
	}
	return out, nil
}

func decodeGrants(data []byte, org, user string) (identity.Profile, error) {
	var p identity.Profile
	if json.Unmarshal(data, &p) != nil || !p.Valid() || p.Organization != org || p.Principal != user {
		return p, identity.ErrInvalid
	}
	return p, nil
}

func (f *Facts) failedLogin(ctx context.Context, ev *db.AuditAccessParams, policy identity.Rules) error {
	locked, err := f.q.LoginFailure(ctx, db.LoginFailureParams{EntityID: ev.EntityID, Principal: ev.Principal, Threshold: int32(policy.Failures)})
	if err != nil || !locked {
		return err
	}
	ev.Outcome = "LOCKED"
	return f.dropSessions(ctx, ev.EntityID, ev.Principal)
}

func (s *Store) Establish(ctx context.Context, r identity.Request, user string, policy identity.Rules, x authn.Proof) (identity.Session, error) {
	var out identity.Session
	err := s.accessDecision(ctx, admission{}, newAudit(r, user, "LOGIN"), func(f *Facts, ev *db.AuditAccessParams) error {
		ev.Outcome = "FAILED"
		row, err := f.q.LockIdentity(ctx, db.LockIdentityParams{EntityID: r.Organization, Principal: user})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ev.Revision = row.Revision
		if !row.Enabled || row.Locked || x.Revision != row.Revision {
			return nil
		}
		profile, err := decodeGrants(row.Profile, r.Organization, user)
		if err != nil {
			return err
		}
		if profile.Surface() != r.Surface {
			return nil
		}
		at, err := f.q.IdentityTime(ctx)
		if err != nil {
			return err
		}
		if x.Step <= row.LastStep || x.Step > at/30000 || x.Step < at/30000-1 {
			return f.failedLogin(ctx, ev, policy)
		}
		if err = f.q.ConfirmFactor(ctx, db.ConfirmFactorParams{EntityID: r.Organization, Principal: user, LastStep: x.Step}); err != nil {
			return err
		}
		entry := db.CreateSessionParams{Digest: x.Digest, EntityID: r.Organization, Principal: user, Revision: row.Revision, Site: string(r.Surface),
			IdleUntil: at + policy.Idle.Milliseconds(), Deadline: at + policy.Absolute.Milliseconds()}
		ev.Outcome = "OK"
		out = identity.Session{Profile: profile, Revision: entry.Revision, ExpiresAt: time.UnixMilli(entry.IdleUntil).UTC()}
		return f.q.CreateSession(ctx, entry)
	})
	if err != nil {
		return identity.Session{}, err
	}
	return out, nil
}
