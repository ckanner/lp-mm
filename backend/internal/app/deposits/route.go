package deposits

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// coins are the coins of the chains themselves. They have no contract.
var coins = map[string]string{"ERC20": "ETH", "TRC20": "TRX", "SOL": "SOL"}

// apply is the only way into the books, for an answer and for a line of a statement. A
// report that says nothing new still leads to a decision, because something else may
// have changed in the meantime.
func (r *round[T]) apply(ctx context.Context, t ports.Transfer) (Found, error) {
	if err := r.tx.Guard(ctx, t.ID.Lock()); err != nil {
		return Pending, err
	}
	key := t.ID.Key()
	known, err := r.tx.Listing(ctx, r.provider, t.ID)
	if err != nil {
		return Pending, err
	}
	if !known.Registered {
		return Pending, ErrUnregistered
	}
	if known.Other != "" {
		return Settled, r.about(ctx, secondSpelling, known.Other, t)
	}
	seen, err := r.confirm(ctx, &t)
	if err != nil {
		return Pending, err
	}
	final, risk, divergent, err := r.merge(ctx, t)
	if err != nil {
		return Pending, err
	}
	found := Pending
	if !divergent {
		found, err = r.route(ctx, known, t, final)
	} else if known.Listed {
		found = Settled
	}
	if err != nil {
		return Pending, err
	}
	d, err := r.tx.Deposit(ctx, key)
	if err != nil {
		return Pending, err
	}
	if d.ID != "" {
		steps := judge(d, final, risk, seen)
		for _, step := range steps {
			if err := r.tx.Step(ctx, d, step, r.from); err != nil {
				return Pending, err
			}
		}
		if !d.settled(steps, risk != ports.Unscreened) {
			found = Pending
		}
		if d.Status == Reversed && seen != nil {
			if err := r.about(ctx, rebooked, key, t); err != nil {
				return Pending, err
			}
		}
	}
	r.ours = found == Pending
	if r.ours && !known.Asked {
		// From now on it is asked about until it is decided.
		return found, r.tx.Ask(ctx, inbox.Lookup{Provider: r.provider, Environment: t.ID.Env, Kind: ports.EventTransfer, Reference: key, Transfer: t.ID, Recorded: true}, r.patience.pace.Delay(1))
	}
	return found, nil
}

// about files a case about a movement.
func (r *round[T]) about(ctx context.Context, kind, transfer string, t ports.Transfer) error {
	subject, screening := inbox.Subjects(r.provider, t.ID.Key())
	if kind == screeningDiffers {
		subject = screening
	}
	return r.file(ctx, Case{Account: Account{r.provider, t.ID.Env, t.ID.ProviderAccount}, Kind: kind, Subject: subject, Transfer: transfer, Evidence: evidence(kind, r.provider, t)})
}

// confirm says why a report is final. If our own rule is not met, or there is none, it
// is not, whatever the provider calls it. A wire is final once it is booked.
func (r *round[T]) confirm(ctx context.Context, t *ports.Transfer) (*Confirmed, error) {
	var rule Policy
	if t.Kind == ports.Deposit && t.ID.Asset != "USD" {
		var err error
		if rule, err = r.tx.Policy(ctx, t.ID.Network); err != nil {
			return nil, err
		}
		if rule.Version == 0 {
			r.tell(NoPolicy, t.ID.Network)
			t.Status = ports.Confirming
		}
	}
	if t.Status != ports.Booked || t.Confirmations < rule.Required {
		t.Status = ports.Confirming
		return nil, nil
	}
	return &Confirmed{t.Confirmations, rule.Required, rule.Version}, nil
}

// merge compares the report with what is known, and gives what is known afterwards.
// The screening that comes with a contradicting report is about other money, so
// nothing of it counts.
func (r *round[T]) merge(ctx context.Context, t ports.Transfer) (final bool, risk ports.Risk, divergent bool, err error) {
	key := t.ID.Key()
	merged, err := r.merger.Apply(ctx, r.tx, r.from, inbox.Transfer(r.provider, t))
	if err != nil {
		return false, "", false, err
	}
	if divergent = merged.Disposition == inbox.Divergent; divergent {
		err = r.about(ctx, transferDivergent, key, t)
	} else if merged, err = r.merger.Apply(ctx, r.tx, r.from, inbox.Screening(r.provider, t)); err == nil && merged.Disposition == inbox.Divergent {
		err = r.about(ctx, screeningDiffers, key, t)
	}
	if err != nil {
		return false, "", divergent, err
	}
	transfer, screening := inbox.Subjects(r.provider, key)
	arrived, err := r.tx.Fact(ctx, transfer)
	if err != nil {
		return false, "", divergent, err
	}
	screened, err := r.tx.Fact(ctx, screening)
	return arrived.Stage == inbox.Final, ports.Risk(screened.Outcome), divergent, err
}

// route writes a movement down where it belongs. Only the place where the money has
// arrived decides about that, never who has sent it. It says whether anything but the
// deposit still has to be asked about.
func (r *round[T]) route(ctx context.Context, known Listing, t ports.Transfer, final bool) (Found, error) {
	key := t.ID.Key()
	if known.Listed {
		if !known.Payer && t.Counterparty != (ports.Secret{}) || !known.Destination && t.Destination != "" {
			return Settled, r.tx.Complete(ctx, r.provider, t)
		}
		return Settled, nil
	}
	if t.Kind != ports.Deposit {
		if !final {
			return Pending, nil
		}
		if t.Kind == ports.Payout && t.PayoutID == "" {
			r.tell(Unclaimed, key)
		}
		return Settled, r.tx.List(ctx, r.provider, "", r.from, t)
	}
	native := t.Contract == "" && coins[t.ID.Network] == t.ID.Asset
	if t.ID.Asset != "USD" && !native {
		contract := r.tokens[t.ID.Network]
		if contract == "" {
			r.tell(NoContract, t.ID.Network)
			return Pending, nil
		}
		// The label alone can be forged. No such money is in our pool.
		if t.ID.Asset != "USDT" || address.Spelling(t.ID.Network, t.Contract) != address.Spelling(t.ID.Network, contract) {
			return Settled, r.about(ctx, fakeToken, key, t)
		}
	}
	place, err := r.tx.Place(ctx, r.provider, t.ID, t.Destination)
	switch {
	case err != nil:
		return Pending, err
	case !place.Ours && !native:
		if err := r.tx.List(ctx, r.provider, "", r.from, t); err != nil {
			return Pending, err
		}
		return Settled, r.tx.Open(ctx, key, place.Account, r.from)
	case !final:
		return Pending, nil // Nothing in the books can follow it back.
	case !place.Ours:
		err = r.about(ctx, nativeToCustomer, key, t)
	case place.Receiver == "":
		// Nobody owes it to a customer, and there is no pool to put it in.
		return Settled, r.about(ctx, unregisteredAsset, key, t)
	default:
		r.tell(Unclaimed, key)
	}
	if err != nil {
		return Pending, err
	}
	return Settled, r.tx.List(ctx, r.provider, place.Receiver, r.from, t)
}
