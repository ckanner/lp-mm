package walletauth

import (
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Kind joins a letter to the only use of its token, which also names the page
// that the link opens.
type Kind struct{ Template, Purpose string }

var (
	VerifyEmail   = Kind{"mail.verifyEmail", "VERIFY_EMAIL"}
	ResetPassword = Kind{"mail.resetPassword", "RESET_PASSWORD"}
	LeaveAddress  = Kind{"mail.changeEmailOld", "CHANGE_EMAIL"}
	EnterAddress  = Kind{"mail.changeEmailNew", "CHANGE_EMAIL"}
	Recover       = Kind{"mail.recovery", "RECOVERY"}
	SaveRecipient = Kind{"mail.verifyBeneficiary", "VERIFY_BENEFICIARY"}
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
	Text func(locale, key string) string
	// Pages holds the page of each purpose. The site reads the same table.
	Pages                  map[string]string
	Origin, Brand, Support string
}

func (l *Letters) Valid() bool {
	for _, kind := range []Kind{VerifyEmail, ResetPassword, LeaveAddress, EnterAddress, Recover, SaveRecipient} {
		if !strings.HasPrefix(l.Pages[kind.Purpose], "/") {
			return false
		}
	}
	return l.Text != nil && strings.HasPrefix(l.Origin, "https://") && l.Brand != "" && strings.Contains(l.Support, "@")
}

// link makes a token that exists only in this letter. The page and the token
// are in the fragment, which no browser sends to a server. The blank keeps mail
// programs from taking the punctuation behind the address for a part of it.
func (l *Letters) link(to ports.Secret, locale string, kind Kind, life time.Duration, more ...string) Link {
	token, page := newToken(), l.Origin+"/app"
	if kind.Purpose != "" {
		page += "#" + l.Pages[kind.Purpose] + "?token=" + token
	}
	// What a customer has typed is put in once and never read for a name itself.
	text := strings.NewReplacer(append(more, "{brand}", l.Brand, "{minutes}", strconv.Itoa(int(life.Minutes())),
		"{link}", "\n"+page+" ", "{supportEmail}", l.Support)...)
	return Link{Digest: tokenDigest(token), Purpose: kind.Purpose, Letter: Letter{
		Template: kind.Template, To: to,
		Subject: text.Replace(l.Text(locale, kind.Template+".subject")),
		Body:    ports.NewSecret(text.Replace(l.Text(locale, kind.Template+".body"))),
	}}
}

// Recipient is what the letter about a new payout target says of it. The customer
// compares it before the link is opened. A target on a chain has an Address and
// nothing of a bank.
type Recipient struct {
	ports.Redacted
	Label, Rail, Holder, Bank, Last4, Address string
}

// Confirm writes to the customer who is about to save a payout target.
func (l *Letters) Confirm(to ports.Secret, locale string, life time.Duration, r Recipient) Link {
	part := "mail.target.bank"
	if r.Address != "" {
		part = "mail.target.chain"
	}
	target := strings.NewReplacer("{rail}", l.Text(locale, "rail."+r.Rail), "{holder}", r.Holder, "{bank}", r.Bank, "{last4}", r.Last4, "{address}", r.Address).Replace(l.Text(locale, part))
	return l.link(to, locale, SaveRecipient, life, "{label}", r.Label, "{target}", target)
}
