package withdrawals

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strconv"

	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	ErrFeeChanged = walletauth.Refusal{Code: "FEE_CHANGED"}
	ErrBalance    = walletauth.Refusal{Code: "INSUFFICIENT_BALANCE"}
)

// Request asks to be paid out under a number that the browser has chosen. It goes to a
// saved target, or to one that was typed for it.
type Request struct {
	ports.Redacted
	Number, Amount, Bearer string
	// The fee that the customer has agreed to.
	FeeRevision int64
	Payee       string // The number of a saved target, or
	Target      payees.Target
	Save        bool // The typed one, under this label.
	Label       string
	Contact     string // An address for questions about this withdrawal.
	// The proofs of the customer. A repeat does not have to bring the same ones.
	FundPassword, Code, Token ports.Secret
}

// Content is what was asked for, as it is stored for the staff who look at it. It has
// the whole target also when the customer has only named a saved one.
type Content struct {
	ports.Redacted
	Amount, Bearer, Payee, Contact string
	FeeRevision                    int64
	Save                           bool
	Target                         payees.Content
}

// Intent is what makes two requests the same. A saved target is the one that was named,
// whatever is in it.
func (c Content) Intent() []string {
	out := []string{c.Amount, c.Bearer, strconv.FormatInt(c.FeeRevision, 10), c.Contact, c.Payee}
	if c.Payee == "" {
		out = append(out, strconv.FormatBool(c.Save), c.Target.Label, c.Target.Full.Reveal())
	}
	return out
}

type sealed struct {
	Amount  string          `json:"amount"`
	Bearer  string          `json:"bearer,omitempty"`
	Payee   string          `json:"payee,omitempty"`
	Contact string          `json:"contact"`
	Fee     int64           `json:"fee"`
	Save    bool            `json:"save,omitempty"`
	Target  json.RawMessage `json:"target"`
}

func (c Content) Bytes() []byte {
	out, _ := json.Marshal(sealed{c.Amount, c.Bearer, c.Payee, c.Contact, c.FeeRevision, c.Save, c.Target.Bytes()}) // Texts only.
	return out
}

func ReadContent(raw []byte) (Content, error) {
	var in sealed
	if json.Unmarshal(raw, &in) != nil {
		return Content{}, walletauth.ErrUnavailable // The error could quote the customer.
	}
	target, err := payees.ReadContent(in.Target)
	return Content{Amount: in.Amount, Bearer: in.Bearer, Payee: in.Payee, Contact: in.Contact, FeeRevision: in.Fee, Save: in.Save, Target: target}, err
}

// Entry is what the store compares and keeps. The ID is made before the first try, so
// that every try writes the same order.
type Entry struct {
	ports.Redacted
	ID, Number string
	Content    Content
	Typed      payees.Entry // Without a rail when a saved target is named.
	Token      []byte       // Of the link that lets the typed target be saved.
	Rails      map[string]bool
}

// Reasons are what a person has to look at before the money goes out.
const (
	SingleLimit     = "SINGLE_LIMIT"
	ClientDayLimit  = "CLIENT_DAY_LIMIT"
	GlobalHourLimit = "GLOBAL_HOUR_LIMIT"
	GlobalDayLimit  = "GLOBAL_DAY_LIMIT"
	NoLimits        = "NO_LIMITS"
	NotAssessed     = "GLOBAL_NOT_ASSESSED"
	Unverified      = "TARGET_UNVERIFIED"
	Cooling         = "TARGET_COOLDOWN"
	IsOurs          = "TARGET_IS_OURS"
)

// Limits are those of now, with what others have taken of them already.
type Limits struct {
	Version                          int64 // Zero when nobody has published any.
	Single, ClientDay, Hour, Day     amount.Decimal
	UsedClientDay, UsedHour, UsedDay amount.Decimal
}

// Aim is what is known about the target.
type Aim struct {
	Verified bool // By a person, and the customer has named this very record.
	Settled  bool // And long enough ago.
	Ours     bool // Money that would come back to us as a deposit.
}

// over tells whether a limit is passed. What is exactly at it is within, and a sum that is
// too long for an amount is beyond every one.
func over(limit, used, asked amount.Decimal) bool {
	sum, err := used.Add(asked)
	return err != nil || sum.Cmp(limit) > 0
}

// Judge gives every reason why a person has to look. Without one the money goes out by
// itself.
func Judge(asked amount.Decimal, l Limits, to Aim) (out []string) {
	known := l.Version != 0
	for _, x := range []struct {
		is     bool
		reason string
	}{
		{!known, NoLimits}, {!known, NotAssessed},
		{known && over(l.Single, amount.Decimal{}, asked), SingleLimit}, {known && over(l.ClientDay, l.UsedClientDay, asked), ClientDayLimit},
		{known && over(l.Hour, l.UsedHour, asked), GlobalHourLimit}, {known && over(l.Day, l.UsedDay, asked), GlobalDayLimit},
		// Without limits nobody has set a time either.
		{!to.Verified, Unverified}, {to.Verified && !to.Settled, Cooling}, {to.Ours, IsOurs},
	} {
		if x.is {
			out = append(out, x.reason)
		}
	}
	return out
}

// Submit freezes the money and decides whether a person has to look. Nothing is sent.
func (s Service) Submit(ctx context.Context, from walletauth.Origin, who walletauth.Session, in Request) (Order, error) {
	e, err := s.entry(in)
	if err != nil {
		return Order{}, err
	}
	return walletauth.Numbered(ctx, s.Gate, s.Funds, from, who, in.FundPassword, in.Code,
		func() (Order, bool, error) { return s.Store.FindWithdrawal(ctx, from, who, e) },
		func(proof walletauth.Proof) (Order, bool, error) {
			return s.Store.AddWithdrawal(ctx, from, who, e, proof)
		})
}

func (s Service) entry(in Request) (Entry, error) {
	// How precise it may be depends on the currency, which a saved target tells later.
	asked, err := amount.ParsePositive(in.Amount, amount.MaxScale)
	if err != nil {
		return Entry{}, walletauth.ErrInvalid
	}
	out := Entry{ID: "W-" + rand.Text(), Number: in.Number, Rails: s.Rails,
		Content: Content{Amount: asked.String(), Bearer: in.Bearer, Payee: in.Payee, Contact: in.Contact, FeeRevision: in.FeeRevision, Save: in.Save}}
	if in.Payee == "" {
		if out.Typed, err = s.Target(in.Label, in.Target); err != nil {
			return Entry{}, err
		}
		out.Content.Target = out.Typed.Content
	}
	if in.Save {
		out.Token = walletauth.LinkDigest(in.Token)
	}
	return out, nil
}

// Use is what somebody is about to do with an order that was accepted before.
type Use string

const (
	// ToApprove is for the person who lets it go out. A stop of either kind holds it.
	ToApprove Use = "APPROVE"
	// ToSend is for the moment at which the right to send is taken. Whether new orders
	// are accepted does not matter any more.
	ToSend Use = "SEND"
)

// The reasons why an accepted order must not go on, whatever anybody has approved. The
// first three pass, the others do not by themselves.
const (
	Halted    = "HALTED"
	Owing     = "OUTSTANDING_DUE"
	Unsafe    = "SECURITY_COOLDOWN"
	Suspended = "ACCOUNT_SUSPENDED"
	Revoked   = "TARGET_REVOKED"
)
