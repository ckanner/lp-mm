package walletauth

import (
	"context"
	"errors"
	"sync"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Proof is what the fund password and the code of a request were worth. The request
// is judged by it only once nothing earlier was found under its number, so nobody
// has answered yet. A proof without a Refusal is good.
type Proof struct {
	ports.Redacted
	Refusal Refusal
	Reason  string // For the security log. A lock that runs has none: its start is there.
	Factor  string
	Step    int64 // The window of the code, for the store to spend.
	back    func(context.Context) error
}

// ProveFunds counts both secrets before it looks at either, and works both out
// whatever becomes of the first. Whoever knows one of them gets that look back at
// once. An error means that nobody can tell what they were worth.
func (s Service) ProveFunds(ctx context.Context, from Origin, who Session, password, code ports.Secret) (Proof, error) {
	c, err := s.Store.Examine(ctx, from, who.UID, AtFund, AtCode)
	if err != nil {
		return limited(err)
	}
	pardon := func(ctx context.Context) error { return s.Store.Pardon(ctx, from, c) }
	spare := func(at Look) func(context.Context) error {
		return func(ctx context.Context) error { return s.Store.Spare(ctx, from, c, at) }
	}
	if c.Disabled || c.Identity != who.Revision {
		return Proof{Refusal: ErrUnauthenticated, Reason: "CHANGED"}, s.unjudged(ctx, pardon, nil)
	}
	if err = s.Store.Guess(ctx, from, c, AtFund, AtCode); err != nil {
		return limited(s.unjudged(ctx, pardon, err))
	}
	if err = s.Store.Guess(ctx, from, c, AtCode); err != nil {
		return limited(s.unjudged(ctx, each(pardon, spare(AtFund)), err))
	}
	right, err := s.Hasher.Verify(ctx, password, c.Fund)
	if err != nil {
		return Proof{}, s.unjudged(ctx, each(pardon, spare(AtFund), spare(AtCode)), err)
	}
	out := Proof{Factor: c.Factor.ID, Step: c.Factor.step(code, c.At)}
	var known, wrong []func(context.Context) error
	if right {
		known = append(known, spare(AtFund))
	} else {
		out.Refusal, out.Reason, wrong = ErrFundPassword, "BAD_FUND_PASSWORD", append(wrong, spare(AtFund))
	}
	if out.Step != 0 {
		known = append(known, spare(AtCode))
	} else {
		wrong = append(wrong, spare(AtCode))
		if right {
			out.Refusal, out.Reason = ErrCode, "BAD_CODE"
		}
	}
	if wrong == nil {
		known = append(known, pardon)
	} else {
		out.back = each(append(wrong, pardon)...)
	}
	return out, s.unjudged(ctx, each(known...), nil)
}

// Excuse gives back what is still counted. The request had been accepted before, so
// nobody has asked whether its secrets are right.
func (s Service) Excuse(ctx context.Context, p Proof) {
	if p.back != nil {
		_ = s.unjudged(ctx, p.back, nil)
	}
}

// limited keeps a limit for later, like a wrong secret. Anything else is an error.
func limited(err error) (Proof, error) {
	if refusal, ok := errors.AsType[Refusal](err); ok && !refusal.RetryAt.IsZero() {
		return Proof{Refusal: refusal}, nil
	}
	return Proof{}, err
}

func each(all ...func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		for _, do := range all {
			if err := do(ctx); err != nil {
				return err
			}
		}
		return nil
	}
}

// Prover is the part of Service that looks at the secrets of a payout.
type Prover interface {
	ProveFunds(ctx context.Context, from Origin, who Session, password, code ports.Secret) (Proof, error)
	Excuse(context.Context, Proof)
}

// Numbered carries out a request that has a number of its own. It takes three steps,
// because no lock is held while the password is hashed. Whatever fails before the last
// one has found the number free is unknown: an earlier request with it may be about to
// end. Both find and write tell whether they have found that earlier one.
func Numbered[T any](ctx context.Context, g *Gate, funds Prover, from Origin, who Session, password, code ports.Secret,
	find func() (T, bool, error), write func(Proof) (T, bool, error),
) (T, error) {
	var none T
	leave := g.Enter(who.UID)
	if leave == nil {
		return none, ErrUnknown
	}
	defer leave()
	out, found, err := find()
	if err != nil || found {
		return out, err
	}
	proof, err := funds.ProveFunds(ctx, from, who, password, code)
	if err != nil {
		return none, ErrUnknown
	}
	out, found, err = write(proof)
	if found {
		funds.Excuse(ctx, proof)
	}
	return out, err
}

// Gate bounds the numbered requests that this process works on: one of each
// customer, and so few in all that they never take the connections of the other
// desks. Nobody waits here.
type Gate struct {
	mu   sync.Mutex
	room int
	busy map[string]bool
}

func NewGate(room int) *Gate { return &Gate{room: room, busy: map[string]bool{}} }

// Enter returns nothing when there is no room.
func (g *Gate) Enter(uid string) (leave func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[uid] || len(g.busy) >= g.room {
		return nil
	}
	g.busy[uid] = true
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.busy, uid)
	}
}
