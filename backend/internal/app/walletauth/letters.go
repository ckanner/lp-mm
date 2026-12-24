package walletauth

import (
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Kind joins a letter to the page that its link opens and to the only use of
// its token.
type Kind struct{ Template, Page, Purpose string }

var (
	VerifyEmail   = Kind{"mail.verifyEmail", "/verify-email", "VERIFY_EMAIL"}
	ResetPassword = Kind{"mail.resetPassword", "/reset-password", "RESET_PASSWORD"}
	LeaveAddress  = Kind{"mail.changeEmailOld", "/change-email", "CHANGE_EMAIL"}
	EnterAddress  = Kind{"mail.changeEmailNew", "/change-email", "CHANGE_EMAIL"}
	Recover       = Kind{"mail.recovery", "/recovery", "RECOVERY"}
	// accountExists goes to somebody who has an account already. Its link opens
	// the site and proves nothing.
	accountExists = Kind{Template: "mail.accountExists"}
)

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
	token, page := newToken(), l.Origin+"/app"
	if kind.Purpose != "" {
		page += "#" + kind.Page + "?token=" + token
	}
	text := strings.NewReplacer("{brand}", l.Brand, "{minutes}", strconv.Itoa(int(life.Minutes())),
		"{link}", "\n"+page+" ", "{supportEmail}", l.Support)
	return Link{Digest: tokenDigest(token), Purpose: kind.Purpose, Letter: Letter{
		Template: kind.Template, To: to,
		Subject: text.Replace(l.Text(locale, kind.Template+".subject")),
		Body:    ports.NewSecret(text.Replace(l.Text(locale, kind.Template+".body"))),
	}}
}
