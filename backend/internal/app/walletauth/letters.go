package walletauth

import (
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Kind joins a letter to the page that its link opens.
type Kind struct{ Template, Page string }

var VerifyEmail = Kind{"mail.verifyEmail", "/verify-email"}

// Letter is a rendered mail. It is readable through Reveal only.
type Letter struct {
	ports.Redacted
	Template string
	To       ports.Secret
	Subject  string
	Body     ports.Secret
}

// Letters renders the shared texts for one site.
type Letters struct {
	// Text finds a shared text, or returns nothing.
	Text                   func(locale, key string) string
	Origin, Brand, Support string
}

func (l *Letters) Valid() bool {
	return l.Text != nil && strings.HasPrefix(l.Origin, "https://") && l.Brand != "" && strings.Contains(l.Support, "@")
}

// link makes a token that exists only in this letter. The page and the token
// are in the fragment, which no browser sends to a server. The blank keeps mail
// programs from taking the punctuation behind the address for a part of it.
func (l *Letters) link(to ports.Secret, locale string, kind Kind, life time.Duration) Link {
	token := newToken()
	text := strings.NewReplacer("{brand}", l.Brand, "{minutes}", strconv.Itoa(int(life.Minutes())),
		"{link}", "\n"+l.Origin+"/app#"+kind.Page+"?token="+token+" ", "{supportEmail}", l.Support)
	return Link{Digest: tokenDigest(token), Letter: Letter{
		Template: kind.Template, To: to,
		Subject: text.Replace(l.Text(locale, kind.Template+".subject")),
		Body:    ports.NewSecret(text.Replace(l.Text(locale, kind.Template+".body"))),
	}}
}
