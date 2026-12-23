package simmail_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simmail"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

func start(t *testing.T) *simmail.Mailbox {
	t.Helper()
	m, err := simmail.New(func() time.Time { return time.Unix(1, 0) }, simkit.Sequence(1))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func message(id string) mail.Message {
	return mail.Message{MessageID: id, Template: "mail.verifyEmail", To: ports.NewSecret("a@example.test"), Subject: "Verify", Body: ports.NewSecret("https://example.test/?token=" + id)}
}

func TestContract(t *testing.T) {
	m := start(t)
	porttest.Mail{
		Sender: m, Message: message("M1"), Delivered: func() int { return len(m.Inbox("a@example.test")) },
		Fail: func(call string, executed bool) {
			m.FailNext(call, map[bool]simkit.Reply{true: simkit.TimeoutExecuted, false: simkit.TimeoutLost}[executed])
		},
	}.Run(t.Context(), t)
	if m.Calls(simmail.OpSend) != 5 {
		t.Fatal(m.Calls(simmail.OpSend))
	}
}

func TestInbox(t *testing.T) {
	m := start(t)
	other := message("M2")
	other.To = ports.NewSecret("b@example.test")
	for _, x := range []mail.Message{message("M1"), other, message("M3")} {
		if _, err := m.Send(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	got := m.Inbox("a@example.test")
	if len(got) != 2 || got[0].Body.Reveal() != "https://example.test/?token=M1" || got[1].MessageID != "M3" || len(m.Inbox("c@example.test")) != 0 {
		t.Fatal(len(got))
	}
	changed := message("M1")
	changed.Subject = "Other"
	if _, err := m.Send(t.Context(), changed); !errors.Is(err, ports.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := simmail.New(nil, nil); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
}
