// Package simmail accepts rendered messages into memory. Nothing is sent.
package simmail

import (
	"context"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

// OpSend is the operation name for FailNext and Calls.
const OpSend = "send"

type delivered struct {
	message mail.Message
	body    string
	receipt mail.Receipt
}

type Mailbox struct {
	*simkit.Core
	messages map[string]delivered
	order    []string
}

func New(now func() time.Time, next func(kind string) string) (*Mailbox, error) {
	core, err := simkit.NewCore(now, next)
	if err != nil {
		return nil, err
	}
	return &Mailbox{Core: core, messages: make(map[string]delivered)}, nil
}

// Send delivers one message per number.
func (m *Mailbox) Send(ctx context.Context, in mail.Message) (mail.Receipt, error) {
	if !in.Valid() {
		return mail.Receipt{}, ports.ErrInvalid
	}
	var out mail.Receipt
	err := m.Call(ctx, OpSend, func() error {
		body := in.Body.Reveal()
		in.Body = ports.Secret{} // Compare the text, not the pointer that hides it.
		old, found := m.messages[in.MessageID]
		if found && (old.message != in || old.body != body) {
			return ports.ErrConflict
		}
		if !found {
			old = delivered{in, body, mail.Receipt{MessageID: in.MessageID, ProviderRef: m.NextID("mail"), At: m.Now()}}
			m.messages[in.MessageID] = old
			m.order = append(m.order, in.MessageID)
		}
		out = old.receipt
		return nil
	})
	if err != nil {
		return mail.Receipt{}, err
	}
	return out, nil
}

// Inbox lists what one address has received, oldest first. Tests read the
// one-time link here with Body.Reveal.
func (m *Mailbox) Inbox(to string) []mail.Message {
	var out []mail.Message
	_ = m.Script(func() error {
		for _, id := range m.order {
			if d := m.messages[id]; d.message.To == to {
				d.message.Body = ports.NewSecret(d.body)
				out = append(out, d.message)
			}
		}
		return nil
	})
	return slices.Clip(out)
}
