package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cloudwego/hertz/pkg/app"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// callbackTotal ends before the provider stops waiting for the answer.
const callbackTotal = 8 * time.Second

// KycCallback takes the messages of the provider of identity reviews. A message
// decides nothing. It only brings the next question to the provider forward. No
// listener of this program has the route yet, because a public entrance needs a
// decision of its own.
//
// The provider repeats whatever is not answered with success, but only for a while,
// and some refusals not at all. So success means that the message is stored, or that
// it is genuine and of no use here. Everything else may never look like success.
type KycCallback struct {
	Provider  string
	Signature string   // The header with the signature.
	Signed    []string // The other headers that the verifier wants, in lower case.
	Verify    func(ports.SignedPayload) (kyc.WebhookEvent, error)
	Accept    func(context.Context, inbox.Event) (inbox.Record, error)
	Report    func(code string) // Receives codes only.
}

func (k KycCallback) Valid() bool {
	return k.Provider != "" && k.Signature != "" && k.Verify != nil && k.Accept != nil && k.Report != nil
}

// Handle answers with a status alone. It needs a listener that streams bodies.
func (k KycCallback) Handle(ctx context.Context, c *app.RequestContext) {
	ctx, cancel := context.WithTimeout(ctx, callbackTotal)
	defer cancel()
	status, code := k.answer(ctx, c)
	if code != "" {
		k.Report(code)
	}
	c.AbortWithStatus(status)
}

func (k KycCallback) answer(ctx context.Context, c *app.RequestContext) (int, string) {
	if c.Request.Header.ContentLength() > ports.MaxWebhookBody {
		return http.StatusRequestEntityTooLarge, "KYC_CALLBACK_TOO_LARGE"
	}
	size, err := receive(c, ports.MaxWebhookBody, 0)
	if err != nil {
		return http.StatusRequestTimeout, "KYC_CALLBACK_STALLED"
	}
	if size > ports.MaxWebhookBody {
		return http.StatusRequestEntityTooLarge, "KYC_CALLBACK_TOO_LARGE"
	}
	payload, ok := k.payload(c)
	if !ok {
		return http.StatusUnauthorized, "KYC_CALLBACK_REFUSED"
	}
	event, err := k.Verify(payload)
	switch {
	case errors.Is(err, ports.ErrUnkeyed):
		return http.StatusServiceUnavailable, "KYC_CALLBACK_UNKEYED"
	case errors.Is(err, ports.ErrSignature), errors.Is(err, ports.ErrWindow):
		return http.StatusUnauthorized, "KYC_CALLBACK_REFUSED"
	case errors.Is(err, ports.ErrUnneeded):
		return http.StatusOK, ""
	}
	message, err := inbox.FromKYC(payload, event, err)
	if err != nil {
		return http.StatusServiceUnavailable, "KYC_CALLBACK_UNFILED"
	}
	_, err = k.Accept(ctx, message)
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, inbox.ErrUnfiled):
		return http.StatusServiceUnavailable, "KYC_CALLBACK_UNFILED"
	case errors.Is(err, inbox.ErrSuspended):
		return http.StatusOK, "KYC_CALLBACK_SUSPENDED"
	case errors.Is(err, inbox.ErrConflict):
		return http.StatusOK, "KYC_CALLBACK_CONFLICT"
	}
	return http.StatusServiceUnavailable, "KYC_CALLBACK_FAILED"
}

// payload refuses a header that comes twice, instead of choosing one of them.
func (k KycCallback) payload(c *app.RequestContext) (ports.SignedPayload, bool) {
	out := ports.SignedPayload{Provider: k.Provider, Headers: map[string]string{}, RawBody: c.Request.Body()}
	signature := c.Request.Header.PeekAll(k.Signature)
	if len(signature) != 1 {
		return out, false
	}
	out.Signature = string(signature[0])
	for _, name := range k.Signed {
		values := c.Request.Header.PeekAll(name)
		if len(values) != 1 {
			return out, false
		}
		out.Headers[name] = string(values[0])
	}
	return out, true
}
