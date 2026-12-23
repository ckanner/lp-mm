package inbox

import (
	"errors"
	"fmt"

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

// Decision binds a review to one application version. A late reply about an
// older version has another subject and cannot touch the newer one.
func Decision(provider string, d kyc.Decision) Evidence {
	id := ""
	if d.ApplicationID != "" {
		id = fmt.Sprintf("%s:%d", d.ApplicationID, d.Version)
	}
	return Evidence{
		Fact: Fact{Subject: subject("kyc", provider, id), Stage: stage(d.State != kyc.Unknown, d.State.Final()), Outcome: string(d.State),
			Content: ports.Fingerprint(d.VendorRef), At: d.At},
		Detail: map[string]string{"vendor_ref": d.VendorRef, "application_id": d.ApplicationID, "version": fmt.Sprint(d.Version), "reason": d.Reason},
	}
}

// Account treats the customer and the holder as fixed, and the bank details as
// fixed once the account is open.
func Account(provider string, a fiatrail.VirtualAccount) Evidence {
	f := Fact{Subject: subject("account", provider, a.VendorRef), Stage: stage(a.State != fiatrail.AccountUnknown, a.State.Final()), Outcome: string(a.State),
		Content: ports.Fingerprint(a.CustomerRef, a.Currency, a.HolderName.Reveal()), At: a.At}
	if f.Stage == Final {
		f.Proof = ports.Fingerprint(a.BankName, a.AccountNumber.Reveal(), a.RoutingNumber, a.SwiftCode, a.Reference)
	}
	return Evidence{Fact: f, Detail: map[string]string{"vendor_ref": a.VendorRef, "customer_ref": a.CustomerRef, "currency": a.Currency, "reason": a.Reason}}
}

func Payout(provider string, o ports.PayoutObservation) Evidence {
	f := Fact{Subject: subject("payout", provider, o.PayoutID), Stage: stage(o.Outcome != ports.Unknown, o.Final()), Outcome: string(o.Outcome),
		Content:  ports.Fingerprint(o.Requested.Asset, o.Network, o.Requested.Value.String(), o.Target.String()),
		Progress: o.Settled, Cost: o.Cost, At: o.At}
	if f.Stage == Final {
		f.Proof = ports.Fingerprint(o.ExternalRef)
	}
	return Evidence{Fact: f, Detail: map[string]string{"payout_id": o.PayoutID, "outcome": string(o.Outcome), "network": o.Network, "asset": o.Requested.Asset,
		"requested": o.Requested.Value.String(), "settled": o.Settled.String(), "failed": o.Failed.String(),
		"cost_asset": o.Cost.Asset, "cost": o.Cost.Value.String(), "external_ref": o.ExternalRef, "reason": o.Reason}}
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

func movement(kind, provider string, t ports.Transfer, at Stage, outcome string) Evidence {
	return Evidence{
		Fact: Fact{Subject: subject(kind, provider, t.ID.Key()), Stage: at, Outcome: outcome, At: t.At,
			Content: ports.Fingerprint(string(t.Kind), t.ID.Asset, t.ID.Network, t.Amount.String(), t.Deducted.String(), t.Contract,
				t.Counterparty.Reveal(), t.Destination, t.PayoutID)},
		Counterparty: t.Counterparty,
		Detail: map[string]string{"env": t.ID.Env, "provider_account": t.ID.ProviderAccount, "asset": t.ID.Asset, "network": t.ID.Network,
			"external_tx_id": t.ID.ExternalTxID, "line_index": fmt.Sprint(t.ID.LineIndex), "kind": string(t.Kind), "status": string(t.Status),
			"amount": t.Amount.String(), "deducted": t.Deducted.String(), "payout_id": t.PayoutID,
			"destination": t.Destination, "contract": t.Contract, "risk": string(t.Risk)},
	}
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
		e.Kind = ports.EventUnreadable
		e.Evidence = Evidence{Fact: Fact{Subject: subject("unreadable", d.Provider, d.EventID), At: d.OccurredAt}, Detail: map[string]string{"error": failure.Error()}}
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
