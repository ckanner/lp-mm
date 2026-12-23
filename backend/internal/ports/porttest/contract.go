// Package porttest states what every implementation of a channel port must do.
// Simulators run these suites now and a real adapter reuses them against its
// sandbox. A suite reports every broken rule instead of stopping at the first.
package porttest

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

// Reporter is the part of testing.TB the suites need.
type Reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// The calls whose next answer a harness must be able to lose.
const (
	Submit  = "submit"
	Open    = "open"
	Address = "address"
	Payout  = "payout"
	Send    = "send"
)

// Fail loses the answer to the next call. The request itself takes effect only
// if executed is true. The implementation must not reveal which one happened.
type Fail func(call string, executed bool)

type suite struct {
	Reporter
	port string
}

func (s suite) rule(ok bool, text string, seen ...any) {
	s.Helper()
	if !ok {
		s.Errorf("%s: %s, got %v", s.port, text, seen)
	}
}

// numbered checks a call that owns a stable request number.
func numbered[T comparable](s suite, name string, fail Fail, call, altered func() (T, error)) T {
	s.Helper()
	var none T
	for _, executed := range []bool{false, true} {
		fail(name, executed)
		got, err := call()
		s.rule(errors.Is(err, ports.ErrUnknown) && got == none, name+" with a lost answer is unknown", got, err)
	}
	first, err := call()
	s.rule(err == nil && first != none, name+" returns a result", first, err)
	second, err := call()
	s.rule(err == nil && second == first, name+" repeated returns the original", second, err)
	other, err := altered()
	s.rule(errors.Is(err, ports.ErrConflict) && other == none, name+" with other content conflicts", other, err)
	return first
}

// webhooks checks that authentication covers the raw bytes and everything
// around them, and that nothing is returned from a rejected payload.
func (s suite) webhooks(event ports.SignedPayload, verify func(ports.SignedPayload) (ports.Delivery, error)) {
	s.Helper()
	first, err := verify(event)
	s.rule(err == nil && first.EventID != "" && first.Provider == event.Provider && first.Digest == sha256.Sum256(event.RawBody),
		"a genuine event names its provider, number and digest", first, err)
	second, err := verify(event)
	s.rule(err == nil && second == first, "verification has no side effect", second, err)
	for name, change := range map[string]func(*ports.SignedPayload){
		"body":        func(p *ports.SignedPayload) { p.RawBody = append(slices.Clone(p.RawBody), ' ') },
		"signature":   func(p *ports.SignedPayload) { p.Signature = "" },
		"provider":    func(p *ports.SignedPayload) { p.Provider += "x" },
		"key version": func(p *ports.SignedPayload) { p.KeyVersion += "x" },
		"timestamp":   func(p *ports.SignedPayload) { p.Timestamp++ },
		"extra header": func(p *ports.SignedPayload) {
			p.Headers = maps.Clone(p.Headers)
			p.Headers["x-forwarded-for"] = "203.0.113.7"
		},
	} {
		bad := event
		change(&bad)
		got, err := verify(bad)
		s.rule(errors.Is(err, ports.ErrSignature) && got == (ports.Delivery{}), "a changed "+name+" is rejected", got, err)
	}
}

type payouts struct {
	id                string
	requested         ports.Money
	initiate, altered func() (ports.PayoutObservation, error)
	query             func(string) (ports.PayoutObservation, error)
	list              func(ports.Cursor) (ports.StatementPage, error)
	settle            func(string) error
	fail              Fail
}

// payouts checks the rules that protect real money: an open question is never a
// failure, and one payout_id pays once however often it is sent.
func (s suite) payouts(p payouts) {
	s.Helper()
	unknown := func(o ports.PayoutObservation, err error) bool {
		return errors.Is(err, ports.ErrUnknown) && o == ports.UnknownPayout(p.id)
	}
	seen, err := p.query(p.id)
	s.rule(unknown(seen, err), "an empty query is unknown", seen, err)
	p.fail(Payout, false)
	seen, err = p.initiate()
	s.rule(unknown(seen, err), "a lost request is unknown", seen, err)
	seen, err = p.query(p.id)
	s.rule(unknown(seen, err), "a lost request stays unknown when queried", seen, err)
	p.fail(Payout, true)
	seen, err = p.initiate()
	s.rule(unknown(seen, err), "a lost answer is unknown", seen, err)
	seen, err = p.query(p.id)
	s.rule(err == nil && seen.Valid() && seen.Outcome != ports.Unknown && seen.Outcome != ports.FailedUnpaid && seen.Requested == p.requested,
		"a query finds the payout behind a lost answer", seen, err)
	seen, err = p.initiate()
	s.rule(err == nil && seen.Valid() && seen.PayoutID == p.id, "a repeated payout returns the original", seen, err)
	seen, err = p.altered()
	s.rule(errors.Is(err, ports.ErrConflict) && seen == ports.UnknownPayout(p.id), "a payout with other content conflicts", seen, err)
	err = p.settle(p.id)
	s.rule(err == nil, "the harness settles the payout", err)
	for name, read := range map[string]func() (ports.PayoutObservation, error){
		"query": func() (ports.PayoutObservation, error) { return p.query(p.id) }, "repeated payout": p.initiate,
	} {
		seen, err = read()
		s.rule(err == nil && seen.Final() && seen.Outcome == ports.Succeeded && seen.Requested == p.requested, "a "+name+" reports the final success", seen, err)
	}
	var paid amount.Decimal
	for _, line := range s.statement(p.list) {
		if line.Kind == ports.Payout && line.PayoutID == p.id {
			paid, _ = paid.Add(line.Amount)
		}
	}
	s.rule(paid == p.requested.Value, "the statement shows the payout exactly once", paid)
}

// statement walks one cut to its end.
func (s suite) statement(list func(ports.Cursor) (ports.StatementPage, error)) []ports.Transfer {
	s.Helper()
	var all []ports.Transfer
	seen := make(map[ports.TransferID]bool)
	first, err := list("")
	page := first
	for range 1000 {
		s.rule(err == nil && len(page.Balances) > 0 && slices.Equal(page.Balances, first.Balances) && page.AsOf.Equal(first.AsOf),
			"every page of a cut has the same balances and time", page, err)
		for _, line := range page.Transfers {
			s.rule(line.Valid() && !seen[line.ID], "each external movement is listed once", line)
			seen[line.ID] = true
			all = append(all, line)
		}
		if err != nil || !page.More {
			break
		}
		page, err = list(page.Next)
	}
	s.rule(!page.More, "the statement ends")
	for _, b := range page.Balances {
		held, err := b.Frozen.Add(b.InTransit)
		s.rule(err == nil && b.Posted.Cmp(held) >= 0, "posted funds include frozen and in-transit funds", b)
	}
	return all
}

type KYC struct {
	Provider   kyc.Provider
	Submission kyc.Submission
	Fail       Fail
	Decide     func(vendorRef string) error // Approve the review.
	Event      func() ports.SignedPayload   // Any genuine event of this provider.
}

func (h KYC) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "kyc"}
	other := h.Submission
	other.Version++
	receipt := numbered(s, Submit, h.Fail,
		func() (kyc.VendorReceipt, error) { return h.Provider.SubmitApplication(ctx, h.Submission) },
		func() (kyc.VendorReceipt, error) { return h.Provider.SubmitApplication(ctx, other) })
	_, err := h.Provider.SubmitApplication(ctx, kyc.Submission{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty submission is invalid", err)
	d, err := h.Provider.QueryStatus(ctx, receipt.VendorRef+"-none")
	s.rule(errors.Is(err, ports.ErrUnknown) && d.State == kyc.Unknown, "an empty query is unknown", d, err)
	d, err = h.Provider.QueryStatus(ctx, receipt.VendorRef)
	s.rule(err == nil && d.ApplicationID == h.Submission.ApplicationID && d.Version == h.Submission.Version, "a decision names the application version", d, err)
	err = h.Decide(receipt.VendorRef)
	s.rule(err == nil, "the harness decides the review", err)
	d, err = h.Provider.QueryStatus(ctx, receipt.VendorRef)
	s.rule(err == nil && d.State == kyc.Approved, "an approval is reported", d, err)
	s.webhooks(h.Event(), func(p ports.SignedPayload) (ports.Delivery, error) {
		e, err := h.Provider.VerifyWebhook(p)
		return e.Delivery, err
	})
}

type Rail struct {
	Provider fiatrail.Provider
	Account  fiatrail.AccountRequest
	Payout   fiatrail.WirePayoutRequest
	Fail     Fail
	Approve  func(vendorRef string) error
	Settle   func(payoutID string) error
	Event    func() ports.SignedPayload
}

func double(m ports.Money) ports.Money {
	m.Value, _ = m.Value.Add(m.Value)
	return m
}

func (h Rail) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "fiatrail"}
	other := h.Account
	other.HolderName += " Other"
	open := func() (fiatrail.VirtualAccount, error) { return h.Provider.OpenVirtualAccount(ctx, h.Account) }
	account := numbered(s, Open, h.Fail, open,
		func() (fiatrail.VirtualAccount, error) { return h.Provider.OpenVirtualAccount(ctx, other) })
	_, err := h.Provider.OpenVirtualAccount(ctx, fiatrail.AccountRequest{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty account request is invalid", err)
	a, err := h.Provider.QueryAccount(ctx, account.VendorRef+"-none")
	s.rule(errors.Is(err, ports.ErrUnknown) && a.State == fiatrail.AccountUnknown, "an empty account query is unknown", a.State, err)
	err = h.Approve(account.VendorRef)
	s.rule(err == nil, "the harness approves the account", err)
	a, err = h.Provider.QueryAccount(ctx, account.VendorRef)
	s.rule(err == nil && a.State == fiatrail.AccountOpen && a.HolderName == h.Account.HolderName && a.AccountNumber != "", "an open account has bank details", a.State, err)
	again := h.Account
	again.RequestID += "-again"
	b, err := h.Provider.OpenVirtualAccount(ctx, again)
	s.rule(err == nil && b == a, "a customer never gets a second account", b.VendorRef, err)

	bad := h.Payout
	bad.Amount = ports.Money{}
	seen, err := h.Provider.InitiateWirePayout(ctx, bad)
	s.rule(errors.Is(err, ports.ErrInvalid) && seen.Outcome == ports.Unknown, "a payout without an amount is invalid", seen, err)
	changed := h.Payout
	changed.Amount = double(changed.Amount)
	s.payouts(payouts{
		id: h.Payout.PayoutID, requested: h.Payout.Amount, settle: h.Settle, fail: h.Fail,
		initiate: func() (ports.PayoutObservation, error) { return h.Provider.InitiateWirePayout(ctx, h.Payout) },
		altered:  func() (ports.PayoutObservation, error) { return h.Provider.InitiateWirePayout(ctx, changed) },
		query:    func(id string) (ports.PayoutObservation, error) { return h.Provider.QueryPayout(ctx, id) },
		list: func(c ports.Cursor) (ports.StatementPage, error) {
			return h.Provider.ListBalancesAndTransfers(ctx, c)
		},
	})
	s.webhooks(h.Event(), func(p ports.SignedPayload) (ports.Delivery, error) {
		e, err := h.Provider.VerifyWebhook(p)
		return e.Delivery, err
	})
}

type Custody struct {
	Provider custody.Provider
	Address  custody.AddressRequest
	Payout   custody.CryptoPayoutRequest
	Fail     Fail
	Settle   func(payoutID string) error
	Event    func() ports.SignedPayload
}

func (h Custody) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "custody"}
	other := h.Address
	other.CustomerRef += "-other"
	first := numbered(s, Address, h.Fail,
		func() (custody.DepositAddress, error) { return h.Provider.AllocateDepositAddress(ctx, h.Address) },
		func() (custody.DepositAddress, error) { return h.Provider.AllocateDepositAddress(ctx, other) })
	// The payout validator doubles as the address check.
	s.rule(custody.CryptoPayoutRequest{PayoutID: "check", Network: first.Network, Address: first.Address, Amount: h.Payout.Amount}.Valid() &&
		first.Network == h.Address.Network, "a deposit address is valid on its network", first)
	again := h.Address
	again.RequestID += "-again"
	same, err := h.Provider.AllocateDepositAddress(ctx, again)
	s.rule(err == nil && same.Address == first.Address, "a customer keeps one address per network", same, err)
	_, err = h.Provider.AllocateDepositAddress(ctx, custody.AddressRequest{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty address request is invalid", err)

	bad := h.Payout
	bad.Address = " " + bad.Address // A changed letter could still be a valid Solana address.
	seen, err := h.Provider.InitiateCryptoPayout(ctx, bad)
	s.rule(errors.Is(err, ports.ErrInvalid) && seen.Outcome == ports.Unknown, "a payout to a malformed address is invalid", seen, err)
	changed := h.Payout
	changed.Amount = double(changed.Amount)
	s.payouts(payouts{
		id: h.Payout.PayoutID, requested: h.Payout.Amount, settle: h.Settle, fail: h.Fail,
		initiate: func() (ports.PayoutObservation, error) { return h.Provider.InitiateCryptoPayout(ctx, h.Payout) },
		altered:  func() (ports.PayoutObservation, error) { return h.Provider.InitiateCryptoPayout(ctx, changed) },
		query:    func(id string) (ports.PayoutObservation, error) { return h.Provider.QueryPayout(ctx, id) },
		list: func(c ports.Cursor) (ports.StatementPage, error) {
			return h.Provider.ListBalancesAndTransfers(ctx, c)
		},
	})
	s.webhooks(h.Event(), func(p ports.SignedPayload) (ports.Delivery, error) {
		e, err := h.Provider.VerifyWebhook(p)
		return e.Delivery, err
	})
}

type Mail struct {
	Sender  mail.Sender
	Message mail.Message
	Fail    Fail
	// Delivered counts the messages the recipient has received.
	Delivered func() int
}

func (h Mail) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "mail"}
	other := h.Message
	other.Body = ports.NewSecret(h.Message.Body.Reveal() + "x")
	numbered(s, Send, h.Fail,
		func() (mail.Receipt, error) { return h.Sender.Send(ctx, h.Message) },
		func() (mail.Receipt, error) { return h.Sender.Send(ctx, other) })
	s.rule(h.Delivered() == 1, "one message number is delivered once", h.Delivered())
	_, err := h.Sender.Send(ctx, mail.Message{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty message is invalid", err)
}

type Documents struct {
	Store      docstore.Store
	Quarantine docstore.Quarantine
	// Upload is accepted. Oversized differs in DocumentID and size only.
	Upload, Oversized docstore.Upload
}

func (h Documents) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "docstore"}
	id := h.Upload.DocumentID
	_, err := h.Store.Stat(ctx, id)
	s.rule(errors.Is(err, docstore.ErrMissing), "an unknown document is missing", err)
	bad := h.Upload
	bad.SHA256 = h.Oversized.SHA256
	_, err = h.Store.Put(ctx, bad)
	s.rule(errors.Is(err, docstore.ErrDigest), "a wrong digest is rejected", err)
	_, err = h.Store.Put(ctx, h.Oversized)
	s.rule(errors.Is(err, docstore.ErrTooLarge), "an oversized document is rejected", err)
	_, err = h.Store.Put(ctx, docstore.Upload{})
	s.rule(errors.Is(err, docstore.ErrInvalid), "an empty upload is invalid", err)
	first, err := h.Store.Put(ctx, h.Upload)
	s.rule(err == nil && first.Status == docstore.Quarantined && first.SHA256 == h.Upload.SHA256 && first.KeyVersion == h.Upload.KeyVersion &&
		first.Size == int64(len(h.Upload.Ciphertext)), "a new document is quarantined", first, err)
	_, raw, err := h.Store.Open(ctx, id)
	s.rule(errors.Is(err, docstore.ErrQuarantined) && raw == nil, "a quarantined document stays closed", len(raw), err)
	_, raw, err = h.Quarantine.Inspect(ctx, id)
	s.rule(err == nil && slices.Equal(raw, h.Upload.Ciphertext), "the scanner reads the stored bytes", len(raw), err)
	_, err = h.Quarantine.Resolve(ctx, id, docstore.Quarantined)
	s.rule(errors.Is(err, docstore.ErrInvalid), "quarantine is not a scan result", err)
	o, err := h.Quarantine.Resolve(ctx, id, docstore.Clean)
	s.rule(err == nil && o.Status == docstore.Clean, "a scan result is recorded", o, err)
	_, err = h.Quarantine.Resolve(ctx, id, docstore.Rejected)
	s.rule(errors.Is(err, docstore.ErrConflict), "a scan result is final", err)
	o, raw, err = h.Store.Open(ctx, id)
	s.rule(err == nil && slices.Equal(raw, h.Upload.Ciphertext) && o.KeyVersion == h.Upload.KeyVersion, "a clean document opens unchanged", o, err)
	again, err := h.Store.Put(ctx, h.Upload)
	s.rule(err == nil && again == o, "a repeated upload returns the original with its status", again, err)
	bad = h.Upload
	bad.KeyVersion += "x"
	_, err = h.Store.Put(ctx, bad)
	s.rule(errors.Is(err, docstore.ErrConflict), "an upload with other content conflicts", err)
}
