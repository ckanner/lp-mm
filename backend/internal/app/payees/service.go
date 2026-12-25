package payees

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Request asks to save a target under a number that the browser has chosen. It
// keeps the number until something is found under it.
type Request struct {
	ports.Redacted
	Number, Label string
	Target        Target
	// The proofs of the customer. A repeat does not have to bring the same ones.
	FundPassword, Code, Token ports.Secret
}

// Payee is a target as its customer sees it.
type Payee struct {
	ports.Redacted
	ID, Number, Label    string
	Rail, Currency       string
	Holder, Bank, Shown  string
	Verified             bool
	CreatedAt, DeletedAt time.Time
}

// Entry is what the store compares and keeps. The ID is made before the first try,
// so that every try writes the same record.
type Entry struct {
	ports.Redacted
	ID, Number, Rail, Currency, Shown string
	Content                           Content
	// Wrong is what the target fails, for the moment at which that counts.
	Wrong error
}

// Store keeps the targets. Every method is one transaction. The two that take a
// number answer only what is true of that number: a refusal means that this request
// has saved nothing, and until it is certain that the number is free, a failure is
// RESULT_UNKNOWN.
type Store interface {
	// FindPayee looks for the number first, and then whether the customer may save
	// anything at all.
	FindPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e Entry) (p Payee, found bool, err error)
	// AddPayee looks once more under the same lock that it writes under.
	AddPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e Entry, token []byte, proof walletauth.Proof) (p Payee, found bool, err error)
	// MailPayee does not tell whether the target is saved already.
	MailPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e Entry, link walletauth.Link) (time.Time, error)
	Payees(ctx context.Context, uid, after string, most int) ([]Payee, error)
	PayeeByNumber(ctx context.Context, uid, number string) (Payee, error)
	// DeletePayee succeeds also for one that was deleted before.
	DeletePayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, id string) error
}

// Prover is the part of walletauth.Service that is needed here.
type Prover interface {
	ProveFunds(ctx context.Context, from walletauth.Origin, who walletauth.Session, password, code ports.Secret) (walletauth.Proof, error)
	Excuse(context.Context, walletauth.Proof)
}

// Page is a part of the list. Next is empty on the last one.
type Page struct {
	Items []Payee
	Next  string
}

type Service struct {
	Store  Store
	Funds  Prover
	Checks Checks
	// Compare gives the two texts of a target that digests are made of: everything
	// about it, and only where the money goes.
	Compare func(Target) (full, place ports.Secret, err error)
	Letters *walletauth.Letters // Missing without a mail server.
	Life    time.Duration       // Of a link.
	Gate    *walletauth.Gate
	Page    int // The most of one page.
}

func (s Service) entry(number, label string, t Target) (Entry, error) {
	full, place, err := s.Compare(t)
	if err != nil {
		return Entry{}, walletauth.ErrInvalid
	}
	return Entry{ID: rand.Text(), Number: number, Rail: t.Rail, Currency: t.Currency(), Shown: t.shown(),
		Content: Content{Label: label, Target: t, Full: full, Place: place}, Wrong: s.Checks.pass(t)}, nil
}

// Mail sends the letter that names the target. The token in it is good for this
// target only.
func (s Service) Mail(ctx context.Context, from walletauth.Origin, who walletauth.Session, label string, t Target) (time.Time, error) {
	if s.Letters == nil {
		return time.Time{}, walletauth.ErrUnavailable
	}
	e, err := s.entry("", label, t)
	if err != nil {
		return time.Time{}, err
	}
	about := walletauth.Recipient{Label: label, Rail: t.Rail, Address: t.Number}
	if t.bank() {
		about = walletauth.Recipient{Label: label, Rail: t.Rail, Holder: t.Holder, Bank: t.Bank, Tail: t.tail()}
	}
	return s.Store.MailPayee(ctx, from, who, e, s.Letters.Confirm(who.Email, who.Locale, s.Life, about))
}

// Add works in three steps, because no lock is held while the password is hashed.
// Whatever fails before the last one has found the number free is unknown: an
// earlier request with it may be about to end.
func (s Service) Add(ctx context.Context, from walletauth.Origin, who walletauth.Session, in Request) (Payee, error) {
	e, err := s.entry(in.Number, in.Label, in.Target)
	if err != nil {
		return Payee{}, err
	}
	leave := s.Gate.Enter(who.UID)
	if leave == nil {
		return Payee{}, walletauth.ErrUnknown
	}
	defer leave()
	p, found, err := s.Store.FindPayee(ctx, from, who, e)
	if err != nil || found {
		return p, err
	}
	proof, err := s.Funds.ProveFunds(ctx, from, who, in.FundPassword, in.Code)
	if err != nil {
		return Payee{}, walletauth.ErrUnknown
	}
	p, found, err = s.Store.AddPayee(ctx, from, who, e, walletauth.LinkDigest(in.Token), proof)
	if found {
		s.Funds.Excuse(ctx, proof)
	}
	return p, err
}

func (s Service) List(ctx context.Context, who walletauth.Session, after string, limit int) (Page, error) {
	if limit < 1 || limit > s.Page {
		limit = s.Page
	}
	items, err := s.Store.Payees(ctx, who.UID, after, limit+1)
	if err != nil {
		return Page{}, err
	}
	if len(items) <= limit {
		return Page{Items: items}, nil
	}
	return Page{Items: items[:limit], Next: items[limit-1].ID}, nil
}

func (s Service) Lookup(ctx context.Context, who walletauth.Session, number string) (Payee, error) {
	return s.Store.PayeeByNumber(ctx, who.UID, number)
}

func (s Service) Delete(ctx context.Context, from walletauth.Origin, who walletauth.Session, id string) error {
	return s.Store.DeletePayee(ctx, from, who, id)
}

var errNoCompare = errors.New("payout targets need their rules")

// Ready reports a service that was not put together completely.
func (s Service) Ready() error {
	if s.Store == nil || s.Funds == nil || s.Compare == nil || s.Gate == nil || s.Checks.Country == nil || s.Checks.Stray() != "" || s.Page < 1 || s.Life <= 0 {
		return errNoCompare
	}
	return nil
}
