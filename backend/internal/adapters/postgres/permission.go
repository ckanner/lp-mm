package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Account is resolved from grants; an empty value denotes a role-wide
// operation (desk control, for example). It never means unrestricted data.
type Grant struct {
	identity.Session
	Target string
}

type admission struct {
	request identity.Request
	rules   identity.Rules
	access  identity.Access
	ticket  authn.Ticket
}

func (a admission) valid() bool {
	return a.request.Valid() && a.rules.Valid() && a.ticket.Cookie() != "" && identity.ValidID(string(a.access.Action)) &&
		(a.access.Account == "" || identity.ValidID(a.access.Account)) &&
		(a.access.Resource == "" || identifier.MatchString(a.access.Resource))
}

func (a admission) event() db.AuditAccessParams {
	ev := newAudit(a.request, "", a.access.Action)
	ev.Target, ev.Resource = a.access.Account, a.access.Resource
	return ev
}

// Ask the primary for time AFTER all potentially blocking row locks.
func (f *Facts) readGrant(ctx context.Context, a admission, exclusive bool) (Grant, int64, int64, error) {
	input := db.ReadSessionParams{EntityID: a.request.Organization, Digest: a.ticket.Digest(), Site: string(a.request.Surface)}
	var row db.ReadSessionRow
	var err error
	if exclusive {
		locked, e := f.q.LockSession(ctx, db.LockSessionParams(input))
		row, err = db.ReadSessionRow(locked), e
	} else {
		row, err = f.q.ReadSession(ctx, input)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, 0, 0, identity.ErrLogin
	}
	if err != nil {
		return Grant{}, 0, 0, err
	}
	now := row.AtMs
	if now >= row.IdleUntil || now >= row.Deadline {
		return Grant{}, 0, 0, identity.ErrLogin
	}
	p, err := decodeGrants(row.Profile, a.request.Organization, row.Principal)
	if err != nil {
		return Grant{}, 0, 0, err
	}
	target, err := p.Authorize(a.request.Surface, a.access)
	return Grant{Session: identity.Session{Profile: p, Revision: row.Revision, ExpiresAt: time.UnixMilli(row.IdleUntil).UTC()}, Target: target}, now, row.Deadline, err
}

func (f *Facts) meter(ctx context.Context, a admission, ev *db.AuditAccessParams, second, until int64) error {
	// Control and session termination do not queue behind trading quotas.
	if a.access.Action == identity.Halt || a.access.Action == identity.Logout {
		return nil
	}
	slide := a.access.Action != identity.Renew
	row, err := f.q.MeterSession(ctx, db.MeterSessionParams{
		Entity: ev.EntityID, Principal: ev.Principal, Target: ev.Target, WindowNo: second,
		UserLimit: int32(a.rules.UserPerSecond), ClientLimit: int32(a.rules.ClientPerSecond),
		Digest: a.ticket.Digest(), Slide: slide, IdleUntil: until,
	})
	if err != nil {
		return err
	}
	if row.Slid != (row.Admitted && slide) {
		return ErrInvalid
	}
	if !row.Admitted {
		ev.Outcome = "LIMITED"
	}
	return nil
}

func (s *Store) admit(ctx context.Context, a admission) (authn.Ticket, error) {
	if !a.valid() {
		return authn.Ticket{}, identity.ErrInvalid
	}
	release, err := s.sessions.acquire(ctx, a.ticket)
	if err != nil {
		return authn.Ticket{}, err
	}
	defer release()
	out := a.ticket
	err = s.accessDecision(ctx, a.event(), func(f *Facts, ev *db.AuditAccessParams) error {
		g, now, end, err := f.readGrant(ctx, a, a.access.Action != identity.Halt)
		ev.Principal, ev.Revision = g.Principal, g.Revision
		if errors.Is(err, identity.ErrLogin) {
			ev.Outcome = "EXPIRED"
			return nil
		}
		if errors.Is(err, identity.ErrDenied) {
			ev.Outcome = "DENIED"
			return nil
		}
		if err != nil {
			return err
		}
		ev.Target = g.Target
		until := min(now+a.rules.Idle.Milliseconds(), end)
		if err = f.meter(ctx, a, ev, now/1000, until); err != nil || ev.Outcome != "OK" {
			return err
		}
		if !sessionAction(a.access.Action) {
			ev.Outcome = "ADMITTED"
		}
		if a.access.Action == identity.Halt {
			out.Session = g.Session
			return nil
		}
		if a.access.Action == identity.Renew || a.access.Action == identity.Logout {
			if err = f.q.DropSession(ctx, a.ticket.Digest()); err != nil {
				return err
			}
			if a.access.Action == identity.Logout {
				out = authn.Ticket{}
				return nil
			}
			out = authn.Issue()
			if err = f.q.CreateSession(ctx, db.CreateSessionParams{Digest: out.Digest(), EntityID: g.Organization, Principal: g.Principal, Revision: g.Revision,
				Site: string(a.request.Surface), IdleUntil: until, Deadline: end}); err != nil {
				return err
			}
		}
		out.Session = g.Session
		out.ExpiresAt = time.UnixMilli(until).UTC()
		return nil
	})
	if err != nil {
		return authn.Ticket{}, err
	}
	return out, nil
}

func sessionAction(action identity.Action) bool {
	return action == identity.Current || action == identity.Renew || action == identity.Logout
}

func (s *Store) Session(ctx context.Context, r identity.Request, rules identity.Rules, t authn.Ticket, action identity.Action) (authn.Ticket, error) {
	if !sessionAction(action) {
		return authn.Ticket{}, identity.ErrDenied
	}
	return s.admit(ctx, admission{r, rules, identity.Access{Action: action}, t})
}

// WithAccess charges rejected requests too. It revalidates the ticket inside
// the business transaction, retaining shared locks until commit. Never call
// the network from apply. Ignore provisional output when this returns error.
// On the operations site a deadlock starts the whole transaction again, with
// the grant as it is by then, so apply sets its output anew each time.
func (s *Store) WithAccess(ctx context.Context, r identity.Request, rules identity.Rules, t authn.Ticket, x identity.Access, apply func(*Facts, Grant) error) error {
	if sessionAction(x.Action) || apply == nil {
		return identity.ErrDenied
	}
	a := admission{r, rules, x, t}
	admitted, err := s.admit(ctx, a)
	if err != nil {
		return err
	}
	ev := a.event()
	ev.Principal, ev.Revision = admitted.Principal, admitted.Revision
	business := func(f *Facts) error {
		g, _, _, err := f.readGrant(ctx, a, false)
		if err != nil {
			return err
		}
		ev.Target = g.Target
		if err = apply(f, g); err != nil {
			return err
		}
		written, err := f.q.AuditActiveAccess(ctx, db.AuditActiveAccessParams{
			EntityID: ev.EntityID, RequestID: ev.RequestID, Site: ev.Site, Peer: ev.Peer,
			Principal: ev.Principal, Revision: ev.Revision, Action: ev.Action, Target: ev.Target,
			Resource: ev.Resource, ExpiresAt: g.ExpiresAt.UnixMilli(),
		})
		if err != nil {
			return err
		}
		if written != 1 {
			return identity.ErrLogin
		}
		return nil
	}
	once := func() error { return s.withDecisionSlot(ctx, x.Action, t, business) }
	if r.Surface == identity.Operations {
		err = repeated(ctx, false, once)
	} else {
		err = once()
	}
	if err == nil || errors.Is(err, ErrCommitUnknown) {
		return err
	}
	// The business transaction (including any attempted success audit) failed.
	// Do not let a disconnected client erase evidence of this rejected action.
	audit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	ev.Outcome = "REJECTED"
	if e := s.WithinFacts(audit, func(f *Facts) error { return f.q.AuditAccess(audit, ev) }); e != nil {
		return errors.Join(err, e)
	}
	return err
}
