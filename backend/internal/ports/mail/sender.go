// Package mail sends one rendered transactional message.
package mail

import (
	"context"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Sender delivers a MessageID at most once. After ports.ErrUnknown the same
// message may be sent again under the same number.
type Sender interface {
	Send(context.Context, Message) (Receipt, error)
}

// Message is already rendered. Body contains the one-time link, so it is
// readable through Body.Reveal only and never through a log.
type Message struct {
	ports.Redacted
	MessageID string
	Template  string // The i18n key, such as mail.verifyEmail.
	To        string
	Subject   string
	Body      ports.Secret
}

func (m Message) Valid() bool {
	return orders.ValidID(m.MessageID) && m.Template != "" && strings.Contains(m.To, "@") && !strings.ContainsAny(m.To+m.Subject, "\r\n") &&
		m.Subject != "" && m.Body.Reveal() != ""
}

type Receipt struct {
	MessageID, ProviderRef string
	At                     time.Time
}
