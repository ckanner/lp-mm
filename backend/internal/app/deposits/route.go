package deposits

import (
	"context"
	"fmt"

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
		return Settled, r.respelled(ctx, known.Other, t)
	}
	seen, err := r.confirm(ctx, &t)
	if err != nil {
		return Pending, err
	}
	var at Place
	if !known.Listed {
		var found Found
		var goes bool
		if at, found, goes, err = r.sort(ctx, t, seen != nil); err != nil {
			return Pending, err
		}
		if !goes {
			return found, r.follow(ctx, known, t.ID, found)
		}
	}
	final, risk, divergent, err := r.merge(ctx, t, known.Adopted, seen)
	if err != nil {
		return Pending, err
	}
	if !known.Listed {
		err = r.list(ctx, at, t)
	} else if !divergent {
		err = r.complete(ctx, known, t)
	}
	if err != nil {
		return Pending, err
	}
	// Why this report is final says nothing about another one, whose money would be
	// booked with it.
	why := seen
	if divergent {
		why = nil
	}
	d, settled, err := r.decide(ctx, key, final, risk, why)
	if err != nil {
		return Pending, err
	}
	found := Settled
	if back := final && seen == nil && !divergent && r.from.Channel == inbox.Query; back || !settled {
		if found = Pending; back {
			r.tell(Receded, key)
		}
	}
	if d.Status == Reversed && seen != nil {
		if _, err := r.about(ctx, rebooked, key, t, nil); err != nil {
			return Pending, err
		}
	}
	return found, r.follow(ctx, known, t.ID, found)
}

// follow asks about what is still open, from now on until it is decided.
func (r *round[T]) follow(ctx context.Context, known Listing, id ports.TransferID, found Found) error {
	if r.ours = found == Pending; !r.ours || known.Asked {
		return nil
	}
	return r.tx.Ask(ctx, r.question(id, true), r.patience.pace.Delay(1))
}

// question about a movement. Only what is recorded is asked about without a limit.
func (r *round[T]) question(id ports.TransferID, recorded bool) inbox.Lookup {
	return inbox.Lookup{Provider: r.provider, Environment: id.Env, Kind: ports.EventTransfer, Reference: id.Key(), Transfer: id, Recorded: recorded}
}

// decide takes the deposit of a movement as far as the facts allow. It says whether
// nobody has to ask about the deposit any more. Without one there is nothing to ask.
func (r *round[T]) decide(ctx context.Context, key string, final bool, risk ports.Risk, seen *Confirmed) (Deposit, bool, error) {
	d, err := r.tx.Deposit(ctx, key)
	if err != nil || d.ID == "" {
		return d, true, err
	}
	steps := judge(d, final, risk, seen)
	for _, step := range steps {
		if err := r.tx.Step(ctx, d, step, r.from); err != nil {
			return d, false, err
		}
	}
	return d, d.settled(steps, risk != ports.Unscreened), nil
}

// followed is the subject of a fact. Every report that contradicts what is known has
// facts of its own, under its case: it has its own end and its own screening. Once the
// report is adopted they are those of the movement.
func followed(subject string, id int64) string {
	if id != 0 {
		return fmt.Sprint("case-", id, "-", subject)
	}
	return subject
}

// known says whether a movement is final, and what its screening has found.
func (r *round[T]) known(ctx context.Context, key string, adopted int64) (final bool, risk ports.Risk, err error) {
	transfer, screening := inbox.Subjects(r.provider, key)
	arrived, err := r.tx.Fact(ctx, followed(transfer, adopted))
	if err != nil {
		return false, "", err
	}
	screened, err := r.tx.Fact(ctx, followed(screening, adopted))
	return arrived.Stage == inbox.Final, ports.Risk(screened.Outcome), err
}

// about files a case about a movement, and gives its number. The report is final if seen
// says why.
func (r *round[T]) about(ctx context.Context, kind, transfer string, t ports.Transfer, seen *Confirmed) (int64, error) {
	subject, screening := inbox.Subjects(r.provider, t.ID.Key())
	if kind == screeningDiffers {
		subject = screening
	}
	return r.file(ctx, Case{Account: Account{r.provider, t.ID.Env, t.ID.ProviderAccount}, Kind: kind, Subject: subject, Transfer: transfer, Final: seen, Evidence: evidence(kind, r.provider, t, t.ID)})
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
// What a contradicting report says about its end and its screening is kept under its
// case. Its money counts only if two people adopt it, and a high risk counts anyway.
func (r *round[T]) merge(ctx context.Context, t ports.Transfer, adopted int64, seen *Confirmed) (final bool, risk ports.Risk, divergent bool, err error) {
	found, err := r.compare(ctx, t, adopted, inbox.Transfer)
	if divergent = found == inbox.Divergent; divergent {
		var id int64
		if id, err = r.about(ctx, transferDivergent, t.ID.Key(), t, seen); err == nil {
			_, err = r.compare(ctx, t, id, inbox.Transfer)
		}
		if err == nil {
			err = r.aside(ctx, t, id)
		}
	} else if err == nil {
		_, err = r.screen(ctx, t, adopted)
	}
	if err != nil {
		return false, "", divergent, err
	}
	final, risk, err = r.known(ctx, t.ID.Key(), adopted)
	return final, risk, divergent, err
}

// aside keeps the screening of a report that does not count under its case, and tells
// about a high risk: whatever the case comes to, it is about the same money.
func (r *round[T]) aside(ctx context.Context, t ports.Transfer, id int64) error {
	news, err := r.screen(ctx, t, id)
	if err == nil && news && t.Risk == ports.RiskHigh {
		r.tell(RiskReported, t.ID.Key())
	}
	return err
}

// respelled files a wire that is listed under the other network already. It is never
// booked twice. Its screening belongs to the listed one, whose deposit has to know.
func (r *round[T]) respelled(ctx context.Context, listed string, t ports.Transfer) error {
	id, err := r.about(ctx, secondSpelling, listed, t, nil)
	if err != nil {
		return err
	}
	if t.ID.Network = "USD_ABA"; t.ID.Key() != listed {
		t.ID.Network = "USD_SWIFT"
	}
	if err = r.aside(ctx, t, id); err == nil {
		_, _, err = r.decide(ctx, listed, false, ports.Unscreened, nil)
	}
	return err
}

// screen says whether the report has brought the first screening.
func (r *round[T]) screen(ctx context.Context, t ports.Transfer, id int64) (news bool, err error) {
	found, err := r.compare(ctx, t, id, inbox.Screening)
	if found == inbox.Divergent {
		_, err = r.about(ctx, screeningDiffers, t.ID.Key(), t, nil)
	}
	return found == inbox.Applied, err
}

func (r *round[T]) compare(ctx context.Context, t ports.Transfer, id int64, says func(string, ports.Transfer) inbox.Evidence) (inbox.Disposition, error) {
	e := says(r.provider, t)
	e.Fact.Subject = followed(e.Fact.Subject, id)
	merged, err := r.merger.Apply(ctx, r.tx, r.from, e)
	return merged.Disposition, err
}

// sort says where a movement belongs that is not on the books yet. Only the place where
// the money has arrived decides about that, never who has sent it. What is no money of a
// customer goes there once it is final: until then its amount may still change, and
// nothing in the books could follow it back. Without a place there is only a verdict.
func (r *round[T]) sort(ctx context.Context, t ports.Transfer, final bool) (at Place, found Found, goes bool, err error) {
	if t.Kind != ports.Deposit {
		return at, Pending, final, nil
	}
	native := t.Contract == "" && coins[t.ID.Network] == t.ID.Asset
	if t.ID.Asset != "USD" && !native {
		contract := r.tokens[t.ID.Network]
		if contract == "" {
			r.tell(NoContract, t.ID.Network)
			return at, Pending, false, nil
		}
		// The label alone can be forged. No such money is in our pool.
		if t.ID.Asset != "USDT" || address.Spelling(t.ID.Network, t.Contract) != address.Spelling(t.ID.Network, contract) {
			_, err = r.about(ctx, fakeToken, t.ID.Key(), t, nil)
			return at, Settled, false, err
		}
	}
	at, err = r.tx.Place(ctx, r.provider, t.ID, t.Destination)
	switch {
	case err != nil:
		return at, Pending, false, err
	case !at.Ours && !native:
		return at, Pending, true, nil
	case final && at.Ours && at.Receiver == "":
		// Nobody owes it to a customer, and there is no pool to put it in.
		_, err = r.about(ctx, unregisteredAsset, t.ID.Key(), t, nil)
		return at, Settled, false, err
	}
	return at, Pending, final, nil
}

// list writes the movement down, and opens a deposit if it may be owed to a customer.
func (r *round[T]) list(ctx context.Context, at Place, t ports.Transfer) error {
	key := t.ID.Key()
	if err := r.tx.List(ctx, r.provider, at.Receiver, r.from, t); err != nil {
		return err
	}
	switch {
	case t.Kind == ports.Payout && t.PayoutID == "" || at.Ours:
		r.tell(Unclaimed, key)
	case t.Kind != ports.Deposit:
	case coins[t.ID.Network] == t.ID.Asset:
		_, err := r.about(ctx, nativeToCustomer, key, t, nil)
		return err
	default:
		return r.tx.Open(ctx, key, at.Account, r.from)
	}
	return nil
}

// complete adds what an earlier report did not say. If that shows the money at a place
// of ours, it was taken for somebody else's until now.
func (r *round[T]) complete(ctx context.Context, known Listing, t ports.Transfer) error {
	placed := !known.Destination && t.Destination != ""
	if !placed && (known.Payer || t.Counterparty == (ports.Secret{})) {
		return nil
	}
	if err := r.tx.Complete(ctx, r.provider, t); err != nil || !placed {
		return err
	}
	at, err := r.tx.Place(ctx, r.provider, t.ID, t.Destination)
	if err == nil && at.Ours {
		_, err = r.about(ctx, ownUnmatched, t.ID.Key(), t, nil)
	}
	return err
}
