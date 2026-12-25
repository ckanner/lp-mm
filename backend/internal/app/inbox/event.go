package inbox

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// subject names one thing at one provider. Two providers may use the same
// number for different things, so the provider is always part of it. Nothing
// that might change belongs here: it would split one subject into two and hide
// the contradiction. An incomplete subject is empty, which Apply refuses.
func subject(kind, provider, id string) string {
	if provider == "" || id == "" {
		return ""
	}
	return kind + ":" + provider + ":" + id
}

func stage(known, final bool) Stage {
	if final {
		return Final
	}
	if known {
		return Open
	}
	return None
}

// content takes names and values in turn. An empty value was not reported, and
// Merge treats it as missing, not as different.
func content(pairs ...string) map[string]ports.Secret {
	out := make(map[string]ports.Secret)
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			out[pairs[i]] = ports.NewSecret(pairs[i+1])
		}
	}
	return out
}

// reasons are the causes that may be stored and shown in the clear. An adapter turns
// the words of its provider into one of them.
var reasons = []string{"", "ADDRESS_PROOF_INVALID", "BANK_REJECTED", "COMPLIANCE", "DATA_MISMATCH", "DOCUMENT_EXPIRED", "DOCUMENT_INCOMPLETE", "DOCUMENT_UNREADABLE",
	"INSUFFICIENT_FUNDS", "NETWORK_REJECTED", "SELFIE_MISMATCH"}

// reason hides anything else, however much it looks like a code: a provider may put
// a name or an account number there. The original stays in the encrypted message.
func reason(text string) string {
	if slices.Contains(reasons, text) {
		return text
	}
	return "OTHER"
}

// Decision binds a review to one application version. A late reply about an
// older version has another subject and cannot touch the newer one.
func Decision(provider string, d kyc.Decision) Evidence {
	id := ""
	if d.ApplicationID != "" {
		id = fmt.Sprintf("%s:%d", d.ApplicationID, d.Version)
	}
	return Evidence{
		Fact:    Fact{Subject: subject("kyc", provider, id), Stage: stage(d.State != kyc.Unknown, d.State.Final()), Outcome: string(d.State), At: d.At},
		Content: content("vendor_ref", d.VendorRef),
		Detail:  map[string]string{"vendor_ref": d.VendorRef, "application_id": d.ApplicationID, "version": fmt.Sprint(d.Version), "level": d.Level, "reason": reason(d.Reason)},
	}
}

// Account treats the customer, the holder and every bank detail as fixed. The
// details are missing until the account is open.
func Account(provider string, a fiatrail.VirtualAccount) Evidence {
	return Evidence{
		Fact: Fact{Subject: subject("account", provider, a.VendorRef), Stage: stage(a.State != fiatrail.AccountUnknown, a.State.Final()), Outcome: string(a.State), At: a.At},
		Content: content("customer_ref", a.CustomerRef, "currency", a.Currency, "holder", ports.PlainName(a.HolderName.Reveal()), "bank", ports.PlainName(a.BankName),
			"account_number", a.AccountNumber.Reveal(), "routing_number", a.RoutingNumber, "swift_code", a.SwiftCode, "reference", a.Reference),
		Detail: map[string]string{"vendor_ref": a.VendorRef, "customer_ref": a.CustomerRef, "currency": a.Currency, "reason": reason(a.Reason)},
	}
}

// Intent registers what the platform is about to request. Apply it with the
// REQUEST channel in the transaction that creates the payout, before anything is
// sent. Every later report is then compared with the platform's own receiver
// and amount instead of with whatever the provider said first. Every part is
// required: ErrInvalid means that the payout must not be sent.
func Intent(provider, payoutID, network string, requested ports.Money, target ports.Secret, at time.Time) (Evidence, error) {
	if provider == "" || payoutID == "" || network == "" || !requested.Valid() || requested.Value.Sign() == 0 || target == (ports.Secret{}) || at.IsZero() {
		return Evidence{}, ErrInvalid
	}
	return Evidence{
		Fact:    Fact{Subject: subject("payout", provider, payoutID), Stage: Planned, Outcome: "REQUESTED", Registered: true, At: at},
		Content: terms(network, requested, target),
		Detail:  map[string]string{"payout_id": payoutID, "network": network, "asset": requested.Asset, "requested": requested.Value.String()},
	}, nil
}

func terms(network string, requested ports.Money, target ports.Secret) map[string]ports.Secret {
	return content("asset", requested.Asset, "network", network, "requested", requested.Value.String(), "target", target.Reveal())
}

// Payout reports a receiver, or none, and by itself verifies nothing. Merge does
// that by comparing it with the registered one. The transaction number counts once
// the payout is final, because each part of a partial payout has its own.
func Payout(provider string, o ports.PayoutObservation) Evidence {
	known := o.Outcome != ports.Unknown
	e := Evidence{
		Fact: Fact{Subject: subject("payout", provider, o.PayoutID), Stage: stage(known, o.Final()), Outcome: string(o.Outcome),
			Progress: o.Settled, Cost: o.Cost, Unverified: known, At: o.At},
		Content: terms(o.Network, o.Requested, o.Target),
		Detail: map[string]string{"payout_id": o.PayoutID, "outcome": string(o.Outcome), "network": o.Network, "asset": o.Requested.Asset,
			"requested": o.Requested.Value.String(), "settled": o.Settled.String(), "failed": o.Failed.String(),
			"cost_asset": o.Cost.Asset, "cost": o.Cost.Value.String(), "external_ref": o.ExternalRef, "reason": reason(o.Reason)},
	}
	if e.Fact.Stage == Final && o.ExternalRef != "" {
		e.Content["external_ref"] = ports.NewSecret(ports.TransactionID(o.Network, o.ExternalRef))
	}
	return e
}

// Transfer describes one external movement. A bank return is a transfer with its
// own identity, so it can never reopen the payout it refers to.
func Transfer(provider string, t ports.Transfer) Evidence {
	return movement("transfer", provider, t, stage(t.Status != "", t.Status == ports.Booked), string(t.Status))
}

// Screening is a subject of its own: it may arrive before the transfer.
func Screening(provider string, t ports.Transfer) Evidence {
	return movement("screening", provider, t, stage(t.Risk != ports.Unscreened, t.Risk != ports.Unscreened), string(t.Risk))
}

// Subjects are the names under which the facts about a movement are kept: whether it
// has arrived, and what its screening has found.
func Subjects(provider, key string) (transfer, screening string) {
	return subject("transfer", provider, key), subject("screening", provider, key)
}

func movement(kind, provider string, t ports.Transfer, at Stage, outcome string) Evidence {
	from := address.Spelling(t.ID.Network, t.Counterparty.Reveal())
	if t.ID.Asset == "USD" {
		from = ports.PlainName(from)
	}
	to, token := address.Spelling(t.ID.Network, t.Destination), address.Spelling(t.ID.Network, t.Contract)
	return Evidence{
		Fact: Fact{Subject: subject(kind, provider, t.ID.Key()), Stage: at, Outcome: outcome, At: t.At},
		Content: content("kind", string(t.Kind), "asset", t.ID.Asset, "network", t.ID.Network, "amount", t.Amount.String(), "deducted", t.Deducted.String(),
			"contract", token, "counterparty", from, "destination", to, "payout_id", t.PayoutID),
		Counterparty: t.Counterparty,
		Detail: map[string]string{"env": t.ID.Env, "provider_account": t.ID.ProviderAccount, "asset": t.ID.Asset, "network": t.ID.Network,
			"external_tx_id": ports.TransactionID(t.ID.Network, t.ID.ExternalTxID), "line_index": fmt.Sprint(t.ID.LineIndex), "kind": string(t.Kind), "status": string(t.Status),
			"amount": t.Amount.String(), "deducted": t.Deducted.String(), "payout_id": t.PayoutID,
			"destination": t.Destination, "contract": t.Contract, "risk": string(t.Risk), "confirmations": fmt.Sprint(t.Confirmations)},
	}
}

const codeMalformed, codeRefused = "MALFORMED", "REFUSED"

// storable is what a table accepts as the number of an event.
var storable = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")

// unreadable files the bytes of a genuine event and why nothing else is known about
// it. The provider may send a complete body under the same number later, so this
// one gets a number of its own. The same bytes keep the same number.
func unreadable(key Key, digest ports.Digest, raw []byte, code string) Event {
	number := key.EventID
	if !storable.MatchString(number) {
		number = "unnumbered" // Its own is in the bytes only.
	}
	id := number + ":" + digest.String()
	return Event{Key: Key{key.Provider, "unreadable:" + id}, Digest: digest, Kind: ports.EventUnreadable, Raw: raw,
		Evidence: Evidence{Fact: Fact{Subject: subject("unreadable", key.Provider, id)}, Detail: map[string]string{"event_id": number, "error": code}}}
}

// received turns the result of VerifyWebhook into an event. An event that is
// genuine but unreadable becomes one too, so that its evidence is filed. Any
// other error rejects the delivery.
func received(p ports.SignedPayload, d ports.Delivery, kind ports.EventKind, failure error, read func() Evidence) (Event, error) {
	if failure != nil && !errors.Is(failure, ports.ErrMalformed) {
		return Event{}, failure
	}
	e := Event{Key: Key{d.Provider, d.EventID}, Digest: d.Digest, Kind: kind, OccurredAt: d.OccurredAt, Raw: p.RawBody}
	if failure != nil {
		e = unreadable(e.Key, d.Digest, p.RawBody, codeMalformed)
		e.OccurredAt, e.Fact.At = d.OccurredAt, d.OccurredAt
		return e, nil
	}
	e.Evidence = read()
	return e, nil
}

// FromKYC takes the event and the error of VerifyWebhook as they are.
func FromKYC(p ports.SignedPayload, in kyc.WebhookEvent, err error) (Event, error) {
	return received(p, in.Delivery, in.Kind, err, func() Evidence { return Decision(in.Delivery.Provider, in.Decision) })
}

// FromRail takes the event and the error of VerifyWebhook as they are.
func FromRail(p ports.SignedPayload, in fiatrail.WebhookEvent, err error) (Event, error) {
	return received(p, in.Delivery, in.Kind, err, func() Evidence {
		switch in.Kind {
		case ports.EventAccount:
			return Account(in.Delivery.Provider, in.Account)
		case ports.EventPayout:
			return Payout(in.Delivery.Provider, in.Payout)
		}
		return Transfer(in.Delivery.Provider, in.Transfer)
	})
}

// FromCustody takes the event and the error of VerifyWebhook as they are.
func FromCustody(p ports.SignedPayload, in custody.WebhookEvent, err error) (Event, error) {
	return received(p, in.Delivery, in.Kind, err, func() Evidence {
		switch in.Kind {
		case ports.EventPayout:
			return Payout(in.Delivery.Provider, in.Payout)
		case ports.EventScreening:
			return Screening(in.Delivery.Provider, in.Transfer)
		}
		return Transfer(in.Delivery.Provider, in.Transfer)
	})
}
