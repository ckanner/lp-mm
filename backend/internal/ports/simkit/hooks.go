package simkit

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// EventHeader repeats the event number outside the body and is signed too.
const EventHeader = "x-sim-event-id"

const (
	MaxAge  = 5 * time.Minute
	MaxSkew = 30 * time.Second
)

// Fault changes how queued events are delivered.
type Fault uint8

const (
	Repeated  Fault = iota + 1 // Each event arrives twice.
	Reordered                  // The newest event arrives first.
	Altered                    // Each event number returns later with other content and a genuine signature.
	Forged                     // The signature does not match.
	Expired                    // Signed exactly MaxAge ago.
)

type event struct {
	id   string
	body []byte
}

type envelope struct {
	EventID    string          `json:"event_id"`
	Kind       ports.EventKind `json:"kind"`
	OccurredAt time.Time       `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
	Note       string          `json:"note,omitempty"`
}

// Hooks is a Core with an outgoing queue of signed events.
type Hooks struct {
	*Core
	provider string
	key      ports.WebhookKey
	verifier *ports.Verifier
	queue    []event
}

// NewHooks signs with the last key and verifies with all of them.
func NewHooks(core *Core, provider string, keys ...ports.WebhookKey) (*Hooks, error) {
	v, err := ports.NewVerifier(ports.VerifierConfig{
		Provider: provider, Keys: keys, Headers: []string{EventHeader}, MaxAge: MaxAge, MaxSkew: MaxSkew, Now: core.now,
	})
	if err != nil {
		return nil, err
	}
	return &Hooks{Core: core, provider: provider, key: keys[len(keys)-1], verifier: v}, nil
}

// Emit queues one event. Call it inside Call or Script. The data types are
// plain records of this package and the ports, which always encode.
func (h *Hooks) Emit(kind ports.EventKind, data any) {
	raw, _ := json.Marshal(data)
	e := envelope{EventID: h.next("evt"), Kind: kind, OccurredAt: h.Now(), Data: raw}
	body, _ := json.Marshal(e)
	h.queue = append(h.queue, event{e.EventID, body})
}

// Drain delivers the queue in order, signed now, and applies the faults one
// after another.
func (h *Hooks) Drain(faults ...Fault) []ports.SignedPayload {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ports.SignedPayload, 0, len(h.queue))
	for _, e := range h.queue {
		out = append(out, h.sign(e, h.Now()))
	}
	h.queue = nil
	for _, fault := range faults {
		var next []ports.SignedPayload
		for _, p := range out {
			switch fault {
			case Repeated:
				next = append(next, p, p)
			case Reordered:
				next = append([]ports.SignedPayload{p}, next...)
			case Altered:
				var e envelope
				_ = json.Unmarshal(p.RawBody, &e)
				e.Note = "altered"
				body, _ := json.Marshal(e)
				next = append(next, p, h.sign(event{e.EventID, body}, h.Now()))
			case Forged:
				digest := sha256.Sum256([]byte(p.Signature))
				p.Signature = ports.WebhookKey{Secret: digest[:]}.Sign(p)
				next = append(next, p)
			case Expired:
				next = append(next, h.sign(event{p.Headers[EventHeader], p.RawBody}, h.Now().Add(-MaxAge)))
			}
		}
		out = next
	}
	return out
}

func (h *Hooks) sign(e event, at time.Time) ports.SignedPayload {
	p := ports.SignedPayload{Provider: h.provider, KeyVersion: h.key.Version, Timestamp: at.Unix(),
		Headers: map[string]string{EventHeader: e.id}, RawBody: slices.Clone(e.body)}
	p.Signature = h.key.Sign(p)
	return p
}

// Frame is an authenticated event whose data has not been interpreted yet.
type Frame struct {
	Delivery ports.Delivery
	Kind     ports.EventKind
	data     json.RawMessage
}

// Open verifies the raw bytes before it reads a single field.
func (h *Hooks) Open(p ports.SignedPayload) (Frame, error) {
	if err := h.verifier.Verify(p); err != nil {
		return Frame{}, err
	}
	var e envelope
	if err := json.Unmarshal(p.RawBody, &e); err != nil || e.EventID == "" || e.EventID != p.Headers[EventHeader] || e.OccurredAt.IsZero() {
		return Frame{}, ports.ErrMalformed
	}
	return Frame{Kind: e.Kind, data: e.Data, Delivery: ports.Delivery{
		Provider: p.Provider, EventID: e.EventID, Digest: sha256.Sum256(p.RawBody), OccurredAt: e.OccurredAt,
	}}, nil
}

func (f Frame) Into(v any) error {
	if err := json.Unmarshal(f.data, v); err != nil {
		return ports.ErrMalformed
	}
	return nil
}

// Amounts travel as decimal text.
type payoutFrame struct {
	PayoutID  string        `json:"payout_id"`
	Outcome   ports.Outcome `json:"outcome"`
	Network   string        `json:"network"`
	Asset     string        `json:"asset"`
	Requested string        `json:"requested"`
	Settled   string        `json:"settled"`
	Failed    string        `json:"failed"`
	CostAsset string        `json:"cost_asset,omitempty"`
	Cost      string        `json:"cost,omitempty"`
	Reference string        `json:"external_ref,omitempty"`
	Reason    string        `json:"reason,omitempty"`
	At        time.Time     `json:"at"`
}

func framePayout(o ports.PayoutObservation) payoutFrame {
	f := payoutFrame{PayoutID: o.PayoutID, Outcome: o.Outcome, Network: o.Network, Asset: o.Requested.Asset,
		Requested: o.Requested.Value.String(), Settled: o.Settled.String(), Failed: o.Failed.String(),
		Reference: o.ExternalRef, Reason: o.Reason, At: o.At}
	if o.Cost.Asset != "" {
		f.CostAsset, f.Cost = o.Cost.Asset, o.Cost.Value.String()
	}
	return f
}

type transferFrame struct {
	ports.TransferID
	Kind         ports.TransferKind   `json:"kind"`
	Status       ports.TransferStatus `json:"status"`
	Amount       string               `json:"amount"`
	Deducted     string               `json:"deducted"`
	PayoutID     string               `json:"payout_id,omitempty"`
	Counterparty string               `json:"counterparty"`
	Destination  string               `json:"destination"`
	Contract     string               `json:"contract,omitempty"`
	Risk         ports.Risk           `json:"risk,omitempty"`
	At           time.Time            `json:"at"`
}

func frameTransfer(t ports.Transfer) transferFrame {
	return transferFrame{TransferID: t.ID, Kind: t.Kind, Status: t.Status, Amount: t.Amount.String(), Deducted: t.Deducted.String(),
		PayoutID: t.PayoutID, Counterparty: t.Counterparty, Destination: t.Destination, Contract: t.Contract, Risk: t.Risk, At: t.At}
}

type numbers struct{ bad bool }

func (n *numbers) read(asset, text string) amount.Decimal {
	m, err := ports.ParseMoney(asset, text)
	n.bad = n.bad || err != nil
	return m.Value
}

// Payout refuses text that does not parse and amounts that contradict the
// outcome. A missing outcome is refused as well: a signed event without one
// says nothing.
func (f Frame) Payout() (ports.PayoutObservation, error) {
	var w payoutFrame
	var n numbers
	err := f.Into(&w)
	o := ports.PayoutObservation{PayoutID: w.PayoutID, Outcome: w.Outcome, Network: w.Network,
		Requested: ports.Money{Asset: w.Asset, Value: n.read(w.Asset, w.Requested)},
		Settled:   n.read(w.Asset, w.Settled), Failed: n.read(w.Asset, w.Failed),
		ExternalRef: w.Reference, Reason: w.Reason, At: w.At}
	if w.CostAsset != "" {
		o.Cost = ports.Money{Asset: w.CostAsset, Value: n.read(w.CostAsset, w.Cost)}
	}
	if err != nil || n.bad || o.Outcome == ports.Unknown || !o.Valid() {
		return ports.PayoutObservation{}, ports.ErrMalformed
	}
	return o, nil
}

func (f Frame) Transfer() (ports.Transfer, error) {
	var w transferFrame
	var n numbers
	err := f.Into(&w)
	t := ports.Transfer{ID: w.TransferID, Kind: w.Kind, Status: w.Status, Amount: n.read(w.Asset, w.Amount), Deducted: n.read(w.Asset, w.Deducted),
		PayoutID: w.PayoutID, Counterparty: w.Counterparty, Destination: w.Destination, Contract: w.Contract, Risk: w.Risk, At: w.At}
	if err != nil || n.bad || !t.Valid() {
		return ports.Transfer{}, ports.ErrMalformed
	}
	return t, nil
}
