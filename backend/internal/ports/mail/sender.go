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

// Message is already rendered. Body contains the one-time link, so it and the
// address are readable through Reveal only and never through a log.
type Message struct {
	ports.Redacted
	MessageID string
	Template  string // The i18n key, such as mail.verifyEmail.
	To        ports.Secret
	Subject   string
	Body      ports.Secret
}

func (m Message) Valid() bool {
	to := m.To.Reveal()
	return orders.ValidID(m.MessageID) && m.Template != "" && strings.Contains(to, "@") && !strings.ContainsAny(to+m.Subject, "\r\n") &&
		m.Subject != "" && m.Body.Reveal() != ""
}

type Receipt struct {
	MessageID, ProviderRef string
	At                     time.Time
}
