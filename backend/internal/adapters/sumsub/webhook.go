package sumsub

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"hash"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// Headers of a callback. The HTTP adapter puts the first one into Signature and
// the second one, in lower case, into Headers. The provider signs no time, so there
// is no window: a copy is told by its content, and a callback decides nothing.
const (
	DigestHeader    = "x-payload-digest"
	AlgorithmHeader = "x-payload-digest-alg"
)

// The provider still knows SHA-1, which is deprecated and not taken here.
var algorithms = map[string]func() hash.Hash{"HMAC_SHA256_HEX": sha256.New, "HMAC_SHA512_HEX": sha512.New}

// heard are the callbacks that may bring the next question forward.
var heard = []string{"applicantPending", "applicantReviewed", "applicantOnHold", "applicantAwaitingUser"}

type callback struct {
	Applicant string `json:"applicantId"`
	Request   string `json:"externalUserId"`
	Kind      string `json:"applicantType"`
	Level     string `json:"levelName"`
	Type      string `json:"type"`
	Sandbox   bool   `json:"sandboxMode"`
	Test      bool   `json:"testMode"`
	Status    string `json:"reviewStatus"`
	Result    result `json:"reviewResult"`
	Created   string `json:"createdAtMs"`
}

func (a *Adapter) genuine(p ports.SignedPayload) bool {
	made := algorithms[p.Headers[AlgorithmHeader]]
	if made == nil || len(p.Headers) != 1 || p.Provider != Provider || p.KeyVersion != "" || p.Timestamp != 0 || len(p.RawBody) > ports.MaxWebhookBody {
		return false
	}
	return slices.ContainsFunc(a.webhooks, func(secret ports.Secret) bool {
		mac := hmac.New(made, []byte(secret.Reveal()))
		_, _ = mac.Write(p.RawBody)
		return hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(p.Signature))
	})
}

// VerifyWebhook gives every callback a number made of its bytes, because the
// provider sends none. ErrUnneeded is genuine and of no use here. One from the
// other environment is kept as unreadable for a person. One without its level still
// brings the next question forward.
func (a *Adapter) VerifyWebhook(p ports.SignedPayload) (kyc.WebhookEvent, error) {
	if len(a.webhooks) == 0 {
		return kyc.WebhookEvent{}, ports.ErrUnkeyed
	}
	if !a.genuine(p) {
		return kyc.WebhookEvent{}, ports.ErrSignature
	}
	digest := ports.Digest(sha256.Sum256(p.RawBody))
	out := kyc.WebhookEvent{Delivery: ports.Delivery{Provider: Provider, EventID: "unread:" + digest.String()[:32], Digest: digest}}
	var in callback
	if json.Unmarshal(p.RawBody, &in) != nil || !identifier.MatchString(in.Type) || !identifier.MatchString(in.Applicant) {
		return out, ports.ErrMalformed
	}
	out.Delivery.EventID = in.Type + ":" + in.Applicant + ":" + digest.String()[:32]
	application, version, ours := kyc.Request(in.Request)
	if in.Test || !slices.Contains(heard, in.Type) || in.Kind != "individual" || !ours {
		return out, ports.ErrUnneeded
	}
	at, err := time.Parse(time.DateTime, in.Created) // It takes the milliseconds too.
	state, reason := verdict(in.Status, in.Result)
	if err != nil || state == kyc.Unknown || in.Sandbox != a.sandbox {
		return out, ports.ErrMalformed
	}
	out.Delivery.OccurredAt, out.Kind = at, ports.EventDecision
	out.Decision = kyc.Decision{VendorRef: in.Applicant, ApplicationID: application, Version: version, Level: in.Level, State: state, Reason: reason, At: at.Truncate(time.Second)}
	return out, nil
}
