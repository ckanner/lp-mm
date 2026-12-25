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
	"sync"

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
	Query   = "query"
	Trace   = "transfer"
	Send    = "send"
)

// Racers is the number of callers that send one payout at the same moment.
const Racers = 8

// Fail loses the answer to the next call. The request itself takes effect only
// if executed is true. The implementation must not reveal which one happened.
type Fail func(call string, executed bool)

// Webhooks returns deliveries that the provider itself has signed. A harness
// for a real adapter replays recorded ones under a fixed clock.
type Webhooks struct {
	Event   func() ports.SignedPayload // The newest event the provider has raised.
	Expired func() ports.SignedPayload // Older than the accepted window.
	// Ageless says that the provider signs no time. Then there is no window, and
	// Expired is missing.
	Ageless bool
	Garbled func() ports.SignedPayload // The body cannot be read.
}

// Script plays the provider's side of the payouts the suite sends.
type Script struct {
	CostAsset string                                            // What the channel charges its cost in.
	Settle    func(payoutID string) error                       // Pay all that is open, at a cost above zero.
	Part      func(payoutID string, value amount.Decimal) error // Pay this much, at a cost above zero.
	Refuse    func(payoutID string) error                       // End the open part with proof that it stays unpaid.
	Return    func(payoutID string) error                       // Send a completed payout back.
	Deposit   func(to string) error                             // Credit the opened account or deposit address, under another name for it if the chain has one.
}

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

func canceled(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

// numbered checks a call that owns a stable request number.
func numbered[T comparable](ctx context.Context, s suite, name string, fail Fail, call, altered func(context.Context) (T, error)) T {
	s.Helper()
	var none T
	got, err := call(canceled(ctx))
	s.rule(errors.Is(err, ports.ErrUnknown) && got == none, name+" canceled is unknown", got, err)
	for _, executed := range []bool{false, true} {
		fail(name, executed)
		got, err = call(ctx)
		s.rule(errors.Is(err, ports.ErrUnknown) && got == none, name+" with a lost answer is unknown", got, err)
	}
	first, err := call(ctx)
	s.rule(err == nil && first != none, name+" returns a result", first, err)
	second, err := call(ctx)
	s.rule(err == nil && second == first, name+" repeated returns the original", second, err)
	other, err := altered(ctx)
	s.rule(errors.Is(err, ports.ErrConflict) && other == none, name+" with other content conflicts", other, err)
	return first
}

// webhooks checks that authentication covers the raw bytes and everything
// around them, and that nothing is returned from a rejected payload.
func webhooks[E comparable](s suite, h Webhooks, verify func(ports.SignedPayload) (E, error), delivery func(*E) *ports.Delivery) {
	s.Helper()
	var none E
	event := h.Event()
	first, err := verify(event)
	d := *delivery(&first)
	s.rule(err == nil && d.EventID != "" && d.Provider == event.Provider && d.Digest == sha256.Sum256(event.RawBody),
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
		s.rule(errors.Is(err, ports.ErrSignature), "a changed "+name+" is rejected", got, err)
		s.rule(got == none, "a rejected event is empty", name, got)
	}
	s.rule(h.Ageless == (h.Expired == nil), "the harness says whether the signature has a time")
	if h.Expired != nil {
		got, err := verify(h.Expired())
		s.rule(errors.Is(err, ports.ErrWindow) && got == none, "an event outside the time window is rejected", got, err)
	}
	event = h.Garbled()
	got, err := verify(event)
	d = *delivery(&got)
	*delivery(&none) = d
	s.rule(errors.Is(err, ports.ErrMalformed) && got == none && d.EventID != "" && d.Provider == event.Provider && d.Digest == sha256.Sum256(event.RawBody),
		"a genuine event that cannot be read keeps its delivery and nothing else", got, err)
}

type channel struct {
	Script
	id, network, account string
	requested            ports.Money
	target               ports.Secret
	fail                 Fail
	send                 func(ctx context.Context, id string) (ports.PayoutObservation, error)
	malformed            func(context.Context) (ports.PayoutObservation, error)
	// altered repeats the number with one thing changed, by the name of it.
	altered map[string]func(context.Context) (ports.PayoutObservation, error)
	query   func(ctx context.Context, id string) (ports.PayoutObservation, error)
	list    func(context.Context, ports.Cursor) (ports.StatementPage, error)
	trace   func(context.Context, ports.TransferID) (ports.Transfer, error)
	// newest reads the newest webhook.
	newest func() (ports.EventKind, ports.PayoutObservation, ports.Transfer, error)
}

// payouts checks the rules that protect real money: an open question is never a
// failure, a failure is never a success, and one payout_id pays once however
// often it is sent.
func (s suite) payouts(ctx context.Context, c channel) {
	s.Helper()
	_, start := s.statement(ctx, c.list, "")
	unknown := func(o ports.PayoutObservation, err error) bool {
		return errors.Is(err, ports.ErrUnknown) && o == ports.UnknownPayout(c.id)
	}
	same := func(o ports.PayoutObservation, id string) bool {
		return o.Valid() && o.PayoutID == id && o.Requested == c.requested && o.Target == c.target && o.Network == c.network
	}

	seen, err := c.query(ctx, c.id)
	s.rule(unknown(seen, err), "an empty query is unknown", seen, err)
	seen, err = c.send(canceled(ctx), c.id)
	s.rule(unknown(seen, err), "a canceled payout is unknown", seen, err)
	seen, err = c.query(canceled(ctx), c.id)
	s.rule(unknown(seen, err), "a canceled query is unknown", seen, err)
	c.fail(Payout, false)
	seen, err = c.send(ctx, c.id)
	s.rule(unknown(seen, err), "a lost request is unknown", seen, err)
	seen, err = c.query(ctx, c.id)
	s.rule(unknown(seen, err), "a lost request stays unknown when queried", seen, err)
	c.fail(Payout, true)
	seen, err = c.send(ctx, c.id)
	s.rule(unknown(seen, err), "a lost answer is unknown", seen, err)
	// The first call did arrive, so this error must not read as "nothing sent".
	seen, err = c.malformed(ctx)
	s.rule((errors.Is(err, ports.ErrConflict) || errors.Is(err, ports.ErrInvalid)) && seen == ports.UnknownPayout(c.id), "a malformed retry has no outcome", seen, err)
	c.fail(Query, true)
	seen, err = c.query(ctx, c.id)
	s.rule(unknown(seen, err), "a lost query is unknown", seen, err)
	seen, err = c.query(ctx, c.id)
	s.rule(err == nil && same(seen, c.id) && seen.Outcome != ports.FailedUnpaid, "a query finds the payout behind a lost answer", seen, err)
	seen, err = c.send(ctx, c.id)
	s.rule(err == nil && same(seen, c.id), "a repeated payout returns the original", seen, err)
	for name, send := range c.altered {
		seen, err = send(ctx)
		s.rule(errors.Is(err, ports.ErrConflict) && seen == ports.UnknownPayout(c.id), "a payout with another "+name+" conflicts", seen, err)
	}

	// read runs one script step and queries the payout.
	read := func(id string, script func() error) ports.PayoutObservation {
		err := script()
		s.rule(err == nil, "the harness plays its script", id, err)
		o, err := c.query(ctx, id)
		s.rule(err == nil && same(o, id), "a query describes the payout that was sent", o, err)
		return o
	}
	// told requires the webhook to say what the query says. It may leave the
	// receiver out, but it may not name another one. The time counts to the full
	// precision: if one of the two is rounded, a later total cost reads as older.
	told := func(want ports.PayoutObservation) {
		kind, got, _, err := c.newest()
		if got.Target == (ports.Secret{}) {
			want.Target = got.Target
		}
		s.rule(err == nil && kind == ports.EventPayout && got == want, "a webhook reports what the query reports", kind, got, want, err)
	}
	// step sends if asked, runs one script step and reads the result twice.
	step := func(id string, send bool, script func() error) ports.PayoutObservation {
		if send {
			o, err := c.send(ctx, id)
			s.rule(err == nil && same(o, id), "a payout is accepted", o, err)
			told(o)
		}
		o := read(id, script)
		told(o)
		return o
	}
	var announced []ports.Transfer
	hear := func() {
		kind, _, line, err := c.newest()
		s.rule(err == nil && kind == ports.EventTransfer, "a movement is announced", kind, err)
		announced = append(announced, line)
	}
	costs := make(map[string]amount.Decimal)
	cost := func(o ports.PayoutObservation) {
		s.rule(o.Cost.Asset == c.CostAsset && o.Cost.Value.Sign() > 0, "the channel cost keeps its own asset", o.Cost)
		costs[o.PayoutID] = o.Cost.Value
	}
	done := step(c.id, false, func() error { return c.Settle(c.id) })
	s.rule(done.Outcome == ports.Succeeded && done.Final(), "a query reports the final success", done)
	cost(done)
	seen, err = c.send(ctx, c.id)
	s.rule(err == nil && seen == done, "a repeated payout reports the final success", seen, err)

	scale, _ := ports.Scale(c.requested.Asset)
	two, _ := amount.Parse("2", 0)
	half, _ := c.requested.Value.Div(two, scale, amount.Floor)
	part := c.id + "-part"
	seen = step(part, true, func() error { return c.Part(part, half) })
	s.rule(seen.Outcome == ports.Partial && !seen.Final() && seen.Settled == half, "a partial payment leaves the rest open", seen)
	seen = step(part, false, func() error { return c.Refuse(part) })
	s.rule(seen.Outcome == ports.Partial && seen.Final() && seen.Settled == half, "a refused rest keeps the paid part", seen)
	cost(seen)
	refused := c.id + "-refused"
	seen = step(refused, true, func() error { return c.Refuse(refused) })
	s.rule(seen.Outcome == ports.FailedUnpaid && seen.Final(), "an authoritative refusal is a failure", seen)

	race := c.id + "-race"
	var wait sync.WaitGroup
	results, failures := make([]ports.PayoutObservation, Racers), make([]error, Racers)
	for i := range Racers {
		wait.Go(func() { results[i], failures[i] = c.send(ctx, race) })
	}
	wait.Wait()
	for i, o := range results {
		s.rule(failures[i] == nil && same(o, race), "simultaneous payouts describe one original", o, failures[i])
	}
	cost(step(race, false, func() error { return c.Settle(race) }))

	seen = read(c.id, func() error { return c.Return(c.id) })
	hear()
	s.rule(seen == done, "a return does not rewrite the payout", seen)
	err = c.Deposit(c.account)
	s.rule(err == nil, "the harness credits a deposit", err)
	hear()

	lines, end := s.statement(ctx, c.list, start.Next)
	paid, charged, kinds := make(map[string]amount.Decimal), make(map[string]amount.Decimal), make(map[ports.TransferKind]int)
	moved := make(map[string]amount.Decimal)
	for _, line := range lines {
		kinds[line.Kind]++
		value := line.Amount
		switch line.Kind {
		case ports.Payout:
			paid[line.PayoutID], _ = paid[line.PayoutID].Add(value)
			value = value.Neg()
		case ports.ChannelCost:
			s.rule(line.ID.Asset == c.CostAsset, "a cost line keeps its own asset", line)
			charged[line.PayoutID], _ = charged[line.PayoutID].Add(value)
			value = value.Neg()
		}
		moved[line.ID.Asset], _ = moved[line.ID.Asset].Add(value)
	}
	s.rule(maps.Equal(paid, map[string]amount.Decimal{c.id: c.requested.Value, part: half, race: c.requested.Value}),
		"the statement shows every payout exactly once and no other", paid)
	s.rule(maps.Equal(charged, costs), "the statement shows every channel cost", charged, costs)
	s.rule(kinds[ports.PayoutReturn] == 1, "the statement shows the return", kinds)
	s.rule(kinds[ports.Deposit] == 1, "the statement shows the deposit", kinds)
	for _, line := range announced {
		s.rule(slices.ContainsFunc(lines, func(listed ports.Transfer) bool {
			listed.Risk, listed.Confirmations = line.Risk, line.Confirmations // Both go on without the announcement.
			return listed == line
		}), "a movement is announced as it is listed", line)
	}
	for _, line := range lines {
		s.rule(line.Kind != ports.Deposit || line.Destination == c.account, "a deposit names the account as it was handed out", line)
		got, err := c.trace(ctx, line.ID)
		got.Risk, got.Confirmations = line.Risk, line.Confirmations
		s.rule(err == nil && got == line, "a movement is found by its number as it is listed", got, line, err)
	}
	lost := func(ctx context.Context, id ports.TransferID, name string) {
		got, err := c.trace(ctx, id)
		s.rule(errors.Is(err, ports.ErrUnknown) && got == (ports.Transfer{}), name, got, err)
	}
	for _, line := range lines[:min(len(lines), 1)] {
		lost(canceled(ctx), line.ID, "a canceled search for a movement is unknown")
		c.fail(Trace, true)
		lost(ctx, line.ID, "a lost search for a movement is unknown")
		line.ID.LineIndex += 1 << 20
		lost(ctx, line.ID, "a movement that is not found is unknown")
	}
	for asset, opening := range posted(start) {
		want, _ := opening.Add(moved[asset])
		got := posted(end)[asset]
		s.rule(got == want, "balances move by the listed lines", asset, got, want)
	}
}

func posted(page ports.StatementPage) map[string]amount.Decimal {
	out := make(map[string]amount.Decimal)
	for _, b := range page.Balances {
		out[b.Asset], _ = out[b.Asset].Add(b.Posted)
	}
	return out
}

// statement walks one cut to its end and returns its last page.
func (s suite) statement(ctx context.Context, list func(context.Context, ports.Cursor) (ports.StatementPage, error), from ports.Cursor) ([]ports.Transfer, ports.StatementPage) {
	s.Helper()
	var all []ports.Transfer
	seen := make(map[ports.TransferID]bool)
	first, err := list(ctx, from)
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
		page, err = list(ctx, page.Next)
	}
	s.rule(!page.More, "the statement ends")
	s.rule(page.Next != "", "the last page says where to continue", page)
	for _, b := range page.Balances {
		held, err := b.Frozen.Add(b.InTransit)
		s.rule(err == nil && b.Posted.Cmp(held) >= 0, "posted funds include frozen and in-transit funds", b)
	}
	return all, page
}

type KYC struct {
	Webhooks
	Provider   kyc.Provider
	Submission kyc.Submission
	Fail       Fail
	Decide     func(vendorRef string) error // Approve the review.
}

// held submits again and again, and is stopped each time one request later. So
// it finds everything that a crash may leave behind.
func (h KYC) held(ctx context.Context, s suite) {
	s.Helper()
	in, stop := h.Submission, errors.New("somebody else has it")
	in.ApplicationID += "-held"
	in.RequestID, in.Version = in.ApplicationID+":1", 1
	at := kyc.Review{RequestID: in.RequestID, Level: in.Level}
	found, err := h.Provider.FindReview(ctx, at)
	s.rule(errors.Is(err, ports.ErrNotFound) && found == (kyc.VendorReceipt{}), "a request that was never sent is not found", found, err)
	numbered := at
	numbered.VendorRef = "never-issued"
	found, err = h.Provider.FindReview(ctx, numbered)
	s.rule(errors.Is(err, kyc.ErrHidden) && found == (kyc.VendorReceipt{}), "a request with a number is not simply missing", found, err)
	known := in
	known.VendorRef = "never-issued"
	got, err := h.Provider.SubmitApplication(ctx, known)
	s.rule(errors.Is(err, kyc.ErrHidden) && got == (kyc.VendorReceipt{}), "a number that the provider has lost opens nothing new", got, err)
	_, err = h.Provider.FindReview(ctx, at)
	s.rule(errors.Is(err, ports.ErrNotFound), "a refused submission leaves nothing behind", err)
	refs := map[string]bool{}
	calls, allowed := 0, 0
	for ; ; allowed++ {
		calls = 0
		in.Hold = func(_ context.Context, ref string) error {
			if ref != "" {
				refs[ref] = true
			}
			if calls++; calls > allowed {
				return stop
			}
			return nil
		}
		got, err = h.Provider.SubmitApplication(ctx, in)
		if err == nil || !errors.Is(err, stop) || allowed == mostRequests {
			break
		}
		s.rule(calls == allowed+1 && got == (kyc.VendorReceipt{}), "nothing leaves after a refused hold", calls, got)
		found, err = h.Provider.FindReview(ctx, at)
		s.rule(errors.Is(err, ports.ErrNotFound) || err == nil && !found.Filed, "a stopped submission is not in review", found, err)
	}
	s.rule(calls <= allowed, "a refused submission stops", calls)
	s.rule(err == nil && got.Filed && got.RequestID == in.RequestID, "a stopped submission can be finished", got, err)
	delete(refs, got.VendorRef)
	s.rule(len(refs) == 0, "a request has one number at the provider", refs)
	found, err = h.Provider.FindReview(ctx, at)
	s.rule(err == nil && found == got, "the request number finds the review", found, err)
}

// level asks about a review that is approved, for a request that wanted another one.
func (h KYC) level(ctx context.Context, s suite, at kyc.Review) {
	s.Helper()
	at.Level += " and more"
	in := h.Submission
	in.Level = at.Level
	d, err := h.Provider.QueryStatus(ctx, at)
	s.rule(errors.Is(err, kyc.ErrLevel) && d.State == kyc.Unknown, "an approval at another level is no answer", d, err)
	found, err := h.Provider.FindReview(ctx, at)
	s.rule(errors.Is(err, kyc.ErrLevel) && found == (kyc.VendorReceipt{}), "a review at another level is not the one", found, err)
	got, err := h.Provider.SubmitApplication(ctx, in)
	s.rule(errors.Is(err, kyc.ErrLevel) && got == (kyc.VendorReceipt{}), "a review at another level is not continued", got, err)
}

// mostRequests is more than any submission needs.
const mostRequests = 40

func (h KYC) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "kyc"}
	s.rule(h.Provider.Ready(ctx) == nil, "the account can be used")
	h.held(ctx, s)
	other := h.Submission
	other.Version++
	receipt := numbered(ctx, s, Submit, h.Fail,
		func(ctx context.Context) (kyc.VendorReceipt, error) {
			return h.Provider.SubmitApplication(ctx, h.Submission)
		},
		func(ctx context.Context) (kyc.VendorReceipt, error) { return h.Provider.SubmitApplication(ctx, other) })
	_, err := h.Provider.SubmitApplication(ctx, kyc.Submission{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty submission is invalid", err)
	at := kyc.Review{RequestID: receipt.RequestID, VendorRef: receipt.VendorRef, Level: h.Submission.Level}
	none := at
	none.VendorRef += "-none"
	d, err := h.Provider.QueryStatus(ctx, none)
	s.rule(errors.Is(err, ports.ErrUnknown) && d.State == kyc.Unknown, "an empty query is unknown", d, err)
	d, err = h.Provider.QueryStatus(canceled(ctx), at)
	s.rule(errors.Is(err, ports.ErrUnknown) && d.State == kyc.Unknown, "a canceled query is unknown", d, err)
	h.Fail(Query, true)
	d, err = h.Provider.QueryStatus(ctx, at)
	s.rule(errors.Is(err, ports.ErrUnknown) && d.State == kyc.Unknown, "a lost query is unknown", d, err)
	d, err = h.Provider.QueryStatus(ctx, at)
	s.rule(err == nil && d.ApplicationID == h.Submission.ApplicationID && d.Version == h.Submission.Version, "a decision names the application version", d, err)
	s.rule(d.Level == h.Submission.Level, "a decision names its level", d)
	err = h.Decide(receipt.VendorRef)
	s.rule(err == nil, "the harness decides the review", err)
	d, err = h.Provider.QueryStatus(ctx, at)
	s.rule(err == nil && d.State == kyc.Approved, "an approval is reported", d, err)
	h.level(ctx, s, at)
	e, err := h.Provider.VerifyWebhook(h.Event())
	s.rule(err == nil && e.Kind == ports.EventDecision && e.Decision == d, "a webhook reports the decision a query reports", e, err)
	webhooks(s, h.Webhooks, h.Provider.VerifyWebhook, func(e *kyc.WebhookEvent) *ports.Delivery { return &e.Delivery })
}

type Rail struct {
	Webhooks
	Script
	Provider fiatrail.Provider
	Account  fiatrail.AccountRequest
	Payout   fiatrail.WirePayoutRequest
	// OtherBank is a second routing number or SWIFT code, whichever Payout uses.
	OtherBank string
	Fail      Fail
	Approve   func(vendorRef string) error
}

func double(m ports.Money) ports.Money {
	m.Value, _ = m.Value.Add(m.Value)
	return m
}

func (h Rail) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "fiatrail"}
	other := h.Account
	other.HolderName = ports.NewSecret(other.HolderName.Reveal() + " Other")
	open := func(ctx context.Context) (fiatrail.VirtualAccount, error) {
		return h.Provider.OpenVirtualAccount(ctx, h.Account)
	}
	// After a lost answer the request number is all the caller has.
	for _, executed := range []bool{false, true} {
		h.Fail(Open, executed)
		_, err := open(ctx)
		s.rule(errors.Is(err, ports.ErrUnknown), "open with a lost answer is unknown", err)
		a, err := h.Provider.FindAccount(ctx, h.Account.RequestID)
		if executed {
			s.rule(err == nil && a.VendorRef != "" && a.CustomerRef == h.Account.CustomerRef && a.State != fiatrail.AccountRejected, "the request number finds the account behind a lost answer", a.State, err)
		} else {
			s.rule(errors.Is(err, ports.ErrUnknown) && a == (fiatrail.VirtualAccount{}), "an unknown request number is no rejection", a.State, err)
		}
	}
	account := numbered(ctx, s, Open, h.Fail, open,
		func(ctx context.Context) (fiatrail.VirtualAccount, error) {
			return h.Provider.OpenVirtualAccount(ctx, other)
		})
	_, err := h.Provider.OpenVirtualAccount(ctx, fiatrail.AccountRequest{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty account request is invalid", err)
	a, err := h.Provider.QueryAccount(ctx, account.VendorRef+"-none")
	s.rule(errors.Is(err, ports.ErrUnknown) && a.State == fiatrail.AccountUnknown, "an empty account query is unknown", a.State, err)
	err = h.Approve(account.VendorRef)
	s.rule(err == nil, "the harness approves the account", err)
	a, err = h.Provider.QueryAccount(ctx, account.VendorRef)
	s.rule(err == nil && a.State == fiatrail.AccountOpen && a.HolderName == h.Account.HolderName && a.AccountNumber != (ports.Secret{}), "an open account has bank details", a.State, err)
	e, err := h.Provider.VerifyWebhook(h.Event())
	s.rule(err == nil && e.Kind == ports.EventAccount && e.Account == a, "a webhook reports the account a query reports", e.Kind, e.Account.State, err)
	again := h.Account
	again.RequestID += "-again"
	b, err := h.Provider.OpenVirtualAccount(ctx, again)
	s.rule(err == nil && b == a, "a customer never gets a second account", b.VendorRef, err)

	bad := h.Payout
	bad.Amount = ports.Money{}
	seen, err := h.Provider.InitiateWirePayout(ctx, bad)
	s.rule(errors.Is(err, ports.ErrInvalid) && seen.Outcome == ports.Unknown, "a payout without an amount is invalid", seen, err)
	type change = func(*fiatrail.WirePayoutRequest)
	send := func(edit change) func(context.Context) (ports.PayoutObservation, error) {
		in := h.Payout
		edit(&in)
		return func(ctx context.Context) (ports.PayoutObservation, error) {
			return h.Provider.InitiateWirePayout(ctx, in)
		}
	}
	changes := map[string]change{
		"amount": func(in *fiatrail.WirePayoutRequest) { in.Amount = double(in.Amount) },
		"holder": func(in *fiatrail.WirePayoutRequest) {
			in.HolderName = ports.NewSecret(in.HolderName.Reveal() + " Other")
		},
		"bank": func(in *fiatrail.WirePayoutRequest) { in.BankName += " Other" },
		"account": func(in *fiatrail.WirePayoutRequest) {
			in.AccountNumber = ports.NewSecret(in.AccountNumber.Reveal() + "0")
		},
	}
	if h.Payout.Rail == "USD_ABA" {
		changes["routing number"] = func(in *fiatrail.WirePayoutRequest) { in.RoutingNumber = h.OtherBank }
	} else {
		changes["SWIFT code"] = func(in *fiatrail.WirePayoutRequest) { in.SwiftCode = h.OtherBank }
	}
	altered := make(map[string]func(context.Context) (ports.PayoutObservation, error))
	for name, edit := range changes {
		altered[name] = send(edit)
	}
	s.payouts(ctx, channel{
		Script: h.Script, id: h.Payout.PayoutID, network: h.Payout.Rail, account: account.VendorRef, requested: h.Payout.Amount, target: h.Payout.Target(), fail: h.Fail,
		send: func(ctx context.Context, id string) (ports.PayoutObservation, error) {
			return send(func(in *fiatrail.WirePayoutRequest) { in.PayoutID = id })(ctx)
		},
		malformed: send(func(in *fiatrail.WirePayoutRequest) { in.AccountNumber = ports.Secret{} }), altered: altered,
		query: h.Provider.QueryPayout, list: h.Provider.ListBalancesAndTransfers, trace: h.Provider.QueryTransfer,
		newest: func() (ports.EventKind, ports.PayoutObservation, ports.Transfer, error) {
			e, err := h.Provider.VerifyWebhook(h.Event())
			return e.Kind, e.Payout, e.Transfer, err
		},
	})
	webhooks(s, h.Webhooks, h.Provider.VerifyWebhook, func(e *fiatrail.WebhookEvent) *ports.Delivery { return &e.Delivery })
}

type Custody struct {
	Webhooks
	Script
	Provider custody.Provider
	Address  custody.AddressRequest
	Payout   custody.CryptoPayoutRequest
	// Other is a second valid receiver on the network of Payout.
	Other string
	Fail  Fail
	// ValidAddress is address.ValidWallet for USDT on a live network. A
	// simulator passes its own check, because its addresses must fail that one.
	ValidAddress func(network, address string) bool
}

func (h Custody) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "custody"}
	other := h.Address
	other.CustomerRef += "-other"
	first := numbered(ctx, s, Address, h.Fail,
		func(ctx context.Context) (custody.DepositAddress, error) {
			return h.Provider.AllocateDepositAddress(ctx, h.Address)
		},
		func(ctx context.Context) (custody.DepositAddress, error) {
			return h.Provider.AllocateDepositAddress(ctx, other)
		})
	s.rule(first.Network == h.Address.Network && h.ValidAddress(first.Network, first.Address), "a deposit address is valid on its network", first)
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
	send := func(edit func(*custody.CryptoPayoutRequest)) func(context.Context) (ports.PayoutObservation, error) {
		in := h.Payout
		edit(&in)
		return func(ctx context.Context) (ports.PayoutObservation, error) {
			return h.Provider.InitiateCryptoPayout(ctx, in)
		}
	}
	s.payouts(ctx, channel{
		Script: h.Script, id: h.Payout.PayoutID, network: h.Payout.Network, account: first.Address, requested: h.Payout.Amount, target: h.Payout.Target(), fail: h.Fail,
		send: func(ctx context.Context, id string) (ports.PayoutObservation, error) {
			return send(func(in *custody.CryptoPayoutRequest) { in.PayoutID = id })(ctx)
		},
		malformed: send(func(in *custody.CryptoPayoutRequest) { in.Address = bad.Address }),
		altered: map[string]func(context.Context) (ports.PayoutObservation, error){
			"amount":  send(func(in *custody.CryptoPayoutRequest) { in.Amount = double(in.Amount) }),
			"address": send(func(in *custody.CryptoPayoutRequest) { in.Address = h.Other }),
		},
		query: h.Provider.QueryPayout, list: h.Provider.ListBalancesAndTransfers, trace: h.Provider.QueryTransfer,
		newest: func() (ports.EventKind, ports.PayoutObservation, ports.Transfer, error) {
			e, err := h.Provider.VerifyWebhook(h.Event())
			return e.Kind, e.Payout, e.Transfer, err
		},
	})
	webhooks(s, h.Webhooks, h.Provider.VerifyWebhook, func(e *custody.WebhookEvent) *ports.Delivery { return &e.Delivery })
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
	numbered(ctx, s, Send, h.Fail,
		func(ctx context.Context) (mail.Receipt, error) { return h.Sender.Send(ctx, h.Message) },
		func(ctx context.Context) (mail.Receipt, error) { return h.Sender.Send(ctx, other) })
	s.rule(h.Delivered() == 1, "one message number is delivered once", h.Delivered())
	_, err := h.Sender.Send(ctx, mail.Message{})
	s.rule(errors.Is(err, ports.ErrInvalid), "an empty message is invalid", err)
}

// Documents needs an empty store, whose objects hold at most Largest bytes.
type Documents struct {
	Keeper  docstore.Keeper
	Largest int
}

func (h Documents) Run(ctx context.Context, r Reporter) {
	r.Helper()
	s := suite{r, "docstore"}
	const here, there = docstore.Quarantine, docstore.Clean
	holds := func(area docstore.Area, name string, want []byte) bool {
		got, err := h.Keeper.Get(ctx, area, name)
		if want == nil {
			return errors.Is(err, docstore.ErrMissing) && got == nil
		}
		return err == nil && slices.Equal(got, want)
	}
	s.rule(holds(here, "D1", nil), "an unknown object is missing")
	s.rule(h.Keeper.Delete(ctx, here, "D1") == nil, "nothing is left to delete")
	entries, err := h.Keeper.List(ctx, here, "")
	s.rule(err == nil && len(entries) == 0, "an empty store lists nothing", entries, err)
	for name, err := range map[string]error{
		"empty": h.Keeper.Put(ctx, here, "D1", nil), "oversized": h.Keeper.Put(ctx, here, "D1", make([]byte, h.Largest+1)),
		"name": h.Keeper.Put(ctx, here, "../D1", []byte("a")), "area": h.Keeper.Put(ctx, "other", "D1", []byte("a")), "deletion": h.Keeper.Delete(ctx, here, "a/b"),
	} {
		s.rule(errors.Is(err, ports.ErrInvalid), "an invalid request is refused", name, err)
	}
	_, unnamed := h.Keeper.Get(ctx, here, "")
	_, unlisted := h.Keeper.List(ctx, "other", "")
	s.rule(errors.Is(unnamed, ports.ErrInvalid) && errors.Is(unlisted, ports.ErrInvalid), "nothing outside is read", unnamed, unlisted)
	largest := make([]byte, h.Largest)
	for name, sealed := range map[string][]byte{"D2": {0, 255, '\n'}, "D1": largest, "D-3": []byte("c")} {
		err := h.Keeper.Put(ctx, here, name, sealed)
		s.rule(err == nil && holds(here, name, sealed), "an object is kept as it is", name, err)
	}
	s.rule(holds(there, "D1", nil), "the areas are apart")
	s.rule(h.Keeper.Put(ctx, here, "D1", []byte("next")) == nil && holds(here, "D1", []byte("next")), "an object is replaced")
	var names []string
	for after := ""; len(names) < 9; after = names[len(names)-1] {
		entries, err = h.Keeper.List(ctx, here, after)
		if err != nil || len(entries) == 0 {
			break
		}
		for _, e := range entries {
			s.rule(!e.At.IsZero(), "an object has a time", e.Name)
			names = append(names, e.Name)
		}
	}
	s.rule(err == nil && slices.Equal(names, []string{"D-3", "D1", "D2"}), "every object is listed once and in order", names, err)
	s.rule(h.Keeper.Put(ctx, there, "D1", []byte("new")) == nil && h.Keeper.Delete(ctx, here, "D1") == nil && holds(here, "D1", nil) && holds(there, "D1", []byte("new")),
		"only the named object is deleted")
}
