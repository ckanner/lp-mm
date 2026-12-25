package deposits

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"regexp"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// What two people can register, by the table that holds it.
const (
	accounts  = "channel_accounts"
	receivers = "channel_own_receivers"
	policies  = "wallet_deposit_policies"
)

// Registration is what one person proposes to register, and what has become of it. The
// content names the columns.
type Registration struct {
	Request, By, Kind, Content string
	Status                     CaseStatus
	DecidedBy, Decision        string
	Reason                     string // Why it was sent back.
}

// ProposalReturned ends a proposal that nobody has approved.
const ProposalReturned CaseStatus = "RETURNED"

// Receiver is a place of our own for one asset. Its number is that of the request that
// has registered it.
type Receiver struct {
	Account
	Network, Location, Asset, Vault, Pool, Reference string
}

// DepositPolicy says when a deposit on a chain is final. Minimum is only shown.
type DepositPolicy struct {
	Network       string
	Version       int64  // The next one.
	Finality      string // PROVIDER, or PROVIDER_AND_COUNT.
	Confirmations uint32
	Minimum       amount.Decimal
	RecheckHours  uint32
}

// Registry is where the proposals are kept. The table of each kind takes a row only if
// it says exactly what was approved.
type Registry interface {
	// Enter writes the proposal down unless there is one with this number.
	Enter(ctx context.Context, r Registration) (fresh bool, err error)
	// Registration locks one, or it is ErrNoProposal. Same says whether it is about
	// that content.
	Registration(ctx context.Context, request, content string) (known Registration, same bool, err error)
	Decide(ctx context.Context, request string, to CaseStatus, by, number, reason string) error
	// Apply writes the row that has been approved.
	Apply(ctx context.Context, r Registration) error
	Receiver(ctx context.Context, id string) (Receiver, error)
	// Unmatched are the movements that arrived at this place of ours and whose deposits
	// belong to nobody. Whoever comes later sees the place.
	Unmatched(ctx context.Context, receiver string) ([]string, error)
}

// storable is every name that the tables take. What they could never take is refused when
// it is proposed, and not when the second person has agreed. What depends on other rows
// is decided then: the account, the pool, the customers and the versions there are.
var storable = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")

func named(names ...string) bool {
	return !slices.ContainsFunc(names, func(s string) bool { return !storable.MatchString(s) })
}

// valid means that the place holds this asset. The number of a bank account has no
// network, however the wire came.
func (r Receiver) valid() bool {
	kept := r.Vault == "BANK" && r.Network == "" && r.Asset == "USD"
	if coin := coins[r.Network]; coin != "" {
		kept = slices.Contains([]string{"HOT", "COLD", "GAS"}, r.Vault) && (r.Asset == "USDT" || r.Asset == coin)
	}
	return kept && named(r.Provider, r.Number, r.Location, r.Pool, r.Reference)
}

func (p DepositPolicy) valid() bool {
	counted := p.Finality == "PROVIDER_AND_COUNT"
	return coins[p.Network] != "" && p.Version > 0 && (counted || p.Finality == "PROVIDER") && counted == (p.Confirmations > 0) && p.Confirmations <= math.MaxInt32 &&
		p.RecheckHours > 0 && p.RecheckHours <= 365*24 && ports.Money{Asset: "USDT", Value: p.Minimum}.Valid()
}

// ProposeAccount is about an account of ours with a provider.
func (s *Reviews[T]) ProposeAccount(ctx context.Context, request, by, reference string, at Account) (replay bool, err error) {
	return s.enter(ctx, request, by, accounts, at.Environment, named(at.Provider, at.Number, reference), map[string]any{"provider": at.Provider, "environment": at.Environment, "provider_account": at.Number, "reference": reference})
}

// ProposeReceiver is about a place of ours, once for each asset.
func (s *Reviews[T]) ProposeReceiver(ctx context.Context, request, by string, r Receiver) (replay bool, err error) {
	return s.enter(ctx, request, by, receivers, r.Environment, r.valid(), r.content(request))
}

func (r Receiver) content(id string) map[string]any {
	out := map[string]any{"receiver_id": id, "provider": r.Provider, "environment": r.Environment, "provider_account": r.Number, "location": address.Spelling(r.Network, r.Location),
		"asset": r.Asset, "vault": r.Vault, "pool_key": r.Pool, "reference": r.Reference}
	if r.Network != "" {
		out["network"] = r.Network
	}
	return out
}

// ProposeEnd ends the registration of a place. Nothing else about it changes: it is not
// used any more, and still never becomes a customer's.
func (s *Reviews[T]) ProposeEnd(ctx context.Context, request, by, receiver, reference string) (replay bool, err error) {
	var known Receiver
	if err = s.store.Within(ctx, true, func(ctx context.Context, tx T) (err error) {
		known, err = tx.Receiver(ctx, receiver)
		return err
	}); err != nil {
		return false, err
	}
	known.Reference = reference
	content := known.content(request)
	content["ended_receiver_id"] = receiver
	return s.enter(ctx, request, by, receivers, known.Environment, known.valid(), content)
}

// ProposePolicy is about the next version of the policy of a chain.
func (s *Reviews[T]) ProposePolicy(ctx context.Context, request, by string, p DepositPolicy) (replay bool, err error) {
	return s.enter(ctx, request, by, policies, s.env, p.valid(), map[string]any{"network": p.Network, "version": p.Version, "finality": p.Finality, "confirmations": p.Confirmations,
		"minimum": json.Number(p.Minimum.String()), "recheck_hours": p.RecheckHours})
}

func (s *Reviews[T]) enter(ctx context.Context, request, by, kind, env string, valid bool, content map[string]any) (replay bool, err error) {
	if env != s.env || !valid || request == "" || by == "" {
		return false, inbox.ErrInvalid
	}
	text, _ := json.Marshal(content) // Texts and numbers.
	next := Registration{Request: request, By: by, Kind: kind, Content: string(text), Status: CaseProposed}
	err = s.store.Within(ctx, true, func(ctx context.Context, tx T) error {
		fresh, err := tx.Enter(ctx, next)
		if replay = !fresh; fresh || err != nil {
			return err
		}
		if known, same, err := tx.Registration(ctx, request, next.Content); err != nil || !same || known.Kind != kind || known.By != by {
			return cmp.Or(err, ErrRequest)
		}
		return nil
	})
	return replay && err == nil, err
}

// Admit is the word of a second person on a proposal, and registers what it says. If
// money was put on hold at a place because nobody knew that it is ours, there is a case
// about each such movement now.
func (s *Reviews[T]) Admit(ctx context.Context, proposal, request, by string) (replay bool, err error) {
	return s.settle(ctx, proposal, request, by, CaseApproved, "")
}

// Decline sends a proposal back for good. Another one needs another number.
func (s *Reviews[T]) Decline(ctx context.Context, proposal, request, by, reason string) (replay bool, err error) {
	return s.settle(ctx, proposal, request, by, ProposalReturned, reason)
}

func (s *Reviews[T]) settle(ctx context.Context, proposal, request, by string, to CaseStatus, reason string) (replay bool, err error) {
	if proposal == "" || request == "" || by == "" {
		return false, inbox.ErrInvalid
	}
	var opened []string
	err = s.store.Within(ctx, true, func(ctx context.Context, tx T) error {
		opened = nil
		known, _, err := tx.Registration(ctx, proposal, "{}")
		if err != nil {
			return err
		}
		switch replay = known.Status == to && known.Decision == request && known.DecidedBy == by && known.Reason == reason; {
		case replay:
			return nil
		case known.Decision == request:
			return ErrRequest
		case known.Status != CaseProposed:
			return ErrDecided
		case to == CaseApproved && known.By == by:
			return ErrSamePerson
		}
		if err = tx.Decide(ctx, proposal, to, by, request, reason); err != nil || to != CaseApproved {
			return err
		}
		if err = tx.Apply(ctx, known); err != nil || known.Kind != receivers {
			return err
		}
		opened, err = arrived(ctx, tx, proposal, request)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, subject := range opened {
		s.alarm(ctx, inbox.Incident{Kind: CaseOpened, Subject: subject, Source: inbox.Source{Channel: inbox.Operator, Reference: request}})
	}
	return replay, nil
}

// arrived opens a case about every movement that is on hold for nobody at a place that
// is ours from now on.
func arrived(ctx context.Context, tx ReviewTx, receiver, request string) (opened []string, err error) {
	place, err := tx.Receiver(ctx, receiver)
	if err != nil {
		return nil, err
	}
	keys, err := tx.Unmatched(ctx, receiver)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		known, err := tx.Record(ctx, key)
		if err != nil {
			return nil, err
		}
		subject, _ := inbox.Subjects(place.Provider, key)
		_, fresh, err := tx.File(ctx, Case{Account: Account{place.Provider, known.ID.Env, known.ID.ProviderAccount}, Kind: ownUnmatched, Subject: subject, Transfer: key,
			Source: inbox.Source{Channel: inbox.Operator, Reference: request}, Evidence: evidence(ownUnmatched, place.Provider, known.Transfer, known.ID)})
		if err != nil {
			return nil, err
		}
		if fresh {
			opened = append(opened, ownUnmatched+"/"+subject)
		}
	}
	return opened, nil
}
