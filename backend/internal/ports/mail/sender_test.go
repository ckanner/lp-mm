package mail

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestMessageShape(t *testing.T) {
	good := Message{MessageID: "M1", Template: "mail.verifyEmail", To: ports.NewSecret("a@example.test"), Subject: "Verify", Body: ports.NewSecret("link?token=canary")}
	if !good.Valid() {
		t.Fatal("valid message")
	}
	if out := fmt.Sprintf("%v %+v %#v", good, good, &good); strings.Contains(out, "canary") || strings.Contains(out, "example") {
		t.Fatal(out)
	}
	for name, change := range map[string]func(*Message){
		"number": func(m *Message) { m.MessageID = "" }, "template": func(m *Message) { m.Template = "" }, "address": func(m *Message) { m.To = ports.NewSecret("a") },
		"header in address": func(m *Message) { m.To = ports.NewSecret("a@example.test\r\nBcc: b@example.test") }, "header in subject": func(m *Message) { m.Subject = "x\nBcc: b@example.test" },
		"subject": func(m *Message) { m.Subject = "" }, "body": func(m *Message) { m.Body = ports.Secret{} },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
}
