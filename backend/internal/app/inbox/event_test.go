package inbox_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simcobo"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simkyc"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simva"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

var key = ports.WebhookKey{Version: "k1", Secret: ports.NewSecret(strings.Repeat("\x07", 32))}

func clock() time.Time { return time.Unix(1797987600, 0) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func dec(text string) amount.Decimal { return must(amount.Parse(text, amount.MaxScale)) }

type desk struct {
	*inbox.Memory
	service *inbox.Service[*inbox.MemoryTx]
}

func newDesk() desk {
	m := inbox.NewMemory()
	return desk{m, inbox.New(m, book)}
}

func book(_ context.Context, tx *inbox.MemoryTx, c inbox.Change) (string, error) {
	name, _, _ := strings.Cut(c.After().Subject, ":")
	tx.Post(fmt.Sprintf("%s %s %s %s", c.Disposition, name, c.After().Outcome, c.Detail["amount"]+c.Detail["settled"]))
	return c.After().Source.Reference, nil
}

// intake is what the webhook handler will do: verify the raw bytes, then hand
// the event to the inbox.
func intake[E any](t *testing.T, d desk, list []ports.SignedPayload, verify func(ports.SignedPayload) (E, error), convert func(ports.SignedPayload, E, error) (inbox.Event, error)) (failures []error) {
	t.Helper()
	for _, p := range list {
		seen, err := verify(p)
		e, err := convert(p, seen, err)
		if err == nil {
			_, err = d.service.Accept(t.Context(), e)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return failures
}

func newRail(t *testing.T) (*simva.Simulator, string) {
	t.Helper()
	s := must(simva.New(simva.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 10, Opening: dec("5000")}))
	a := must(s.OpenVirtualAccount(t.Context(), fiatrail.AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "INDIVIDUAL", HolderName: ports.NewSecret("Ada"), Currency: "USD", KYCRef: "K1"}))
	if err := s.Approve(a.VendorRef); err != nil {
		t.Fatal(err)
	}
	return s, a.VendorRef
}

func newVault() *simcobo.Simulator {
	return must(simcobo.New(simcobo.Config{Now: clock, Next: simkit.Sequence(2), Keys: []ports.WebhookKey{key}, PageSize: 10,
		Opening: map[string]simcobo.Stock{"TRC20": {Token: dec("5000"), Gas: dec("100")}}}))
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 998 was paid. Every event arrives twice and in reverse order, and later the
// bank returns 980. The completed payout keeps its outcome throughout.
func TestWirePayoutAndReturn(t *testing.T) {
	s, _ := newRail(t)
	d := newDesk()
	if got := intake(t, d, s.Drain(), s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED account PENDING ", "APPLIED account OPEN ")
	must(s.InitiateWirePayout(t.Context(), fiatrail.WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", Amount: ports.Money{Asset: "USD", Value: dec("998")},
		HolderName: ports.NewSecret("Ada"), BankName: "B", AccountNumber: ports.NewSecret("1"), RoutingNumber: "999999992"}))
	if err := s.Settle("P1", dec("0.8")); err != nil {
		t.Fatal(err)
	}
	if got := intake(t, d, s.Drain(simkit.Reordered, simkit.Repeated), s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects()[2:], "APPLIED payout SUCCEEDED 998")
	must(s.Return("P1", dec("998"), dec("18")))
	list := s.Drain()
	e := must(inbox.FromRail(list[0], must(s.VerifyWebhook(list[0])), nil))
	if e.Detail["kind"] != "PAYOUT_RETURN" || e.Detail["amount"] != "980" || e.Detail["deducted"] != "18" || e.Detail["payout_id"] != "P1" || e.Counterparty.Reveal() != "Ada" {
		t.Fatal(e.Detail)
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects()[3:], "APPLIED transfer BOOKED 980")
}

// 600 of 1000 arrives, then the network refuses the rest.
func TestCryptoPartialPayout(t *testing.T) {
	s := newVault()
	d := newDesk()
	must(s.InitiateCryptoPayout(t.Context(), custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: ports.Money{Asset: "USDT", Value: dec("1000")}}))
	if err := errors.Join(s.Pay("P1", dec("600"), dec("0.5")), s.Fail("P1", "NETWORK_REJECTED")); err != nil {
		t.Fatal(err)
	}
	list := s.Drain()
	last := must(inbox.FromCustody(list[2], must(s.VerifyWebhook(list[2])), nil))
	if last.Fact.Stage != inbox.Final || !maps.Equal(last.Detail, map[string]string{"payout_id": "P1", "outcome": "PARTIAL", "network": "TRC20", "asset": "USDT", "requested": "1000",
		"settled": "600", "failed": "400", "cost_asset": "TRX", "cost": "0.5", "external_ref": last.Detail["external_ref"], "reason": "NETWORK_REJECTED"}) || last.Detail["external_ref"] == "" {
		t.Fatal(last.Fact.Stage, last.Detail)
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED payout ACCEPTED 0", "APPLIED payout PARTIAL 600", "APPLIED payout PARTIAL 600")
}

// Two lines of one transaction are two deposits. A high-risk result reaches the
// inbox before the transfer it belongs to.
func TestDepositsAndScreening(t *testing.T) {
	s := newVault()
	d := newDesk()
	to := must(s.AllocateDepositAddress(t.Context(), custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "TRC20"}))
	coin := simcobo.Coin{Address: to.Address, From: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", TxID: "0xabc", Amount: dec("100"), Risk: ports.RiskHigh, Confirming: true}
	id := must(s.Deliver(coin))
	list := s.Drain(simkit.Reordered)
	if err := s.Confirm(id); err != nil {
		t.Fatal(err)
	}
	coin.Line, coin.Confirming, coin.Risk = 1, false, ports.RiskClear
	must(s.Deliver(coin))
	if got := intake(t, d, append(list, s.Drain()...), s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED screening HIGH 100", "APPLIED transfer CONFIRMING 100", "APPLIED transfer BOOKED 100", "APPLIED transfer BOOKED 100", "APPLIED screening CLEAR 100")
}

func TestHostileDeliveries(t *testing.T) {
	s, vendor := newRail(t)
	d := newDesk()
	s.Drain()
	send := func(faults ...simkit.Fault) []error {
		t.Helper()
		must(s.Deliver(simva.Wire{VendorRef: vendor, Rail: "USD_ABA", Originator: "Someone Else", Amount: dec("250")}))
		return intake(t, d, s.Drain(faults...), s.VerifyWebhook, inbox.FromRail)
	}
	for fault, want := range map[simkit.Fault]error{simkit.Forged: ports.ErrSignature, simkit.Expired: ports.ErrWindow} {
		if got := send(fault); len(got) != 1 || !errors.Is(got[0], want) || len(d.Effects()) != 0 {
			t.Fatal(got, d.Effects())
		}
	}
	if got := send(simkit.Altered); len(got) != 1 || !errors.Is(got[0], inbox.ErrConflict) {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED transfer BOOKED 250")
}

// A late decision about version 1 has another subject than version 2.
func TestDecisionsPerVersion(t *testing.T) {
	s := must(simkyc.New(simkyc.Config{Now: clock, Next: simkit.Sequence(3), Keys: []ports.WebhookKey{key}}))
	d := newDesk()
	in := kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Fields: map[string]ports.Secret{"lastName": ports.NewSecret("canary")}}
	first := must(s.SubmitApplication(t.Context(), in))
	in.RequestID, in.Version = "R2", 2
	second := must(s.SubmitApplication(t.Context(), in))
	if err := errors.Join(s.Decide(second.VendorRef, kyc.Approved, ""), s.Decide(first.VendorRef, kyc.Rejected, "LATE")); err != nil {
		t.Fatal(err)
	}
	list := s.Drain()
	subjects := map[string]string{}
	for _, p := range list {
		e := must(inbox.FromKYC(p, must(s.VerifyWebhook(p)), nil))
		subjects[e.Fact.Subject] = e.Fact.Outcome
		if strings.Contains(fmt.Sprint(e.Detail), "canary") || strings.Contains(string(e.Raw), "canary") {
			t.Fatal("applicant data left the submission")
		}
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromKYC); got != nil {
		t.Fatal(got)
	}
	if subjects["kyc:simkyc:A1:1"] != "REJECTED" || subjects["kyc:simkyc:A1:2"] != "APPROVED" || len(d.Effects()) != 4 {
		t.Fatal(subjects, d.Effects())
	}
}

// Bank account numbers appear in the raw evidence only.
func TestAccountDetailOmitsTheNumber(t *testing.T) {
	s, vendor := newRail(t)
	a := must(s.QueryAccount(t.Context(), vendor))
	list := s.Drain()
	e := must(inbox.FromRail(list[1], must(s.VerifyWebhook(list[1])), nil))
	if !bytes.Contains(e.Raw, []byte(a.AccountNumber.Reveal())) || strings.Contains(fmt.Sprint(e.Detail), a.AccountNumber.Reveal()) || strings.Contains(fmt.Sprint(e.Detail), "Ada") || e.Detail["customer_ref"] != "W1" {
		t.Fatal(e.Detail)
	}
}

func TestEmptyObservationSaysNothing(t *testing.T) {
	for _, e := range []inbox.Evidence{
		inbox.Decision("sim", kyc.Decision{}), inbox.Account("sim", fiatrail.VirtualAccount{}), inbox.Payout("sim", ports.UnknownPayout("P1")),
		inbox.Screening("sim", ports.Transfer{}), inbox.Transfer("sim", ports.Transfer{}),
	} {
		if e.Fact.Stage != inbox.None || inbox.Merge(inbox.Fact{}, e.Fact) != inbox.Stale {
			t.Error("an empty observation became a fact", e.Fact)
		}
	}
}

func observed(outcome ports.Outcome, requested, settled, failed, ref string) ports.PayoutObservation {
	return ports.PayoutObservation{PayoutID: "P1", Outcome: outcome, Network: "TRC20", Target: ports.Fingerprint("receiver"), Requested: ports.Money{Asset: "USDT", Value: dec(requested)},
		Settled: dec(settled), Failed: dec(failed), Cost: ports.Money{Asset: "TRX", Value: dec("1")}, ExternalRef: ref, At: clock()}
}

func moved(change func(*ports.Transfer)) inbox.Evidence {
	line := ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: "0xabc"},
		Kind: ports.Deposit, Status: ports.Booked, Amount: dec("100"), Counterparty: ports.NewSecret("from"), Destination: "to", Contract: "token", At: clock()}
	change(&line)
	if !line.Valid() {
		panic("invalid fixture")
	}
	return inbox.Transfer("sim", line)
}

func paid(o ports.PayoutObservation, change func(*ports.PayoutObservation)) inbox.Evidence {
	change(&o)
	if !o.Valid() {
		panic("invalid fixture")
	}
	return inbox.Payout("sim", o)
}

// Two reports about one subject contradict each other. Whichever comes first
// stays, and the handler hears of the other one.
func TestChangedContentIsDivergent(t *testing.T) {
	none := func(*ports.Transfer) {}
	same := func(*ports.PayoutObservation) {}
	full := observed(ports.Succeeded, "1000", "1000", "0", "txA")
	account := fiatrail.VirtualAccount{VendorRef: "V1", CustomerRef: "W1", Currency: "USD", State: fiatrail.AccountOpen, HolderName: ports.NewSecret("Ada"), AccountNumber: ports.NewSecret("1"), At: clock()}
	number, holder, owner := account, account, account
	number.AccountNumber, holder.HolderName, owner.CustomerRef = ports.NewSecret("2"), ports.NewSecret("Bob"), "W2"
	for name, pair := range map[string][2]inbox.Evidence{
		// The seven cases of the review.
		"deposit 100 or 1000": {moved(none), moved(func(x *ports.Transfer) { x.Amount = dec("1000") })},
		"deposit or return":   {moved(none), moved(func(x *ports.Transfer) { x.Kind = ports.PayoutReturn })},
		"token contract":      {moved(none), moved(func(x *ports.Transfer) { x.Contract = "counterfeit" })},
		"receiving address":   {moved(none), moved(func(x *ports.Transfer) { x.Destination = "elsewhere" })},
		"transaction number":  {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.ExternalRef = "txB" })},
		"payout network":      {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.Network = "ERC20" })},
		"requested after a final part": {paid(observed(ports.Partial, "1000", "600", "400", "txA"), same),
			paid(observed(ports.Partial, "601", "600", "1", "txA"), same)},
		"requested while the rest is open": {paid(observed(ports.Partial, "1000", "600", "0", "txA"), same), paid(observed(ports.Succeeded, "600", "600", "0", "txA"), same)},
		// The remaining parts of the content.
		"deducted":        {moved(none), moved(func(x *ports.Transfer) { x.Deducted = dec("1") })},
		"payer":           {moved(none), moved(func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("other") })},
		"returned payout": {moved(none), moved(func(x *ports.Transfer) { x.PayoutID = "P2" })},
		"unbooked amount": {moved(func(x *ports.Transfer) { x.Status = ports.Confirming }), moved(func(x *ports.Transfer) { x.Amount = dec("1000") })},
		"receiver":        {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.Target = ports.Fingerprint("other") })},
		"payout asset":    {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.Requested.Asset = "USD" })},
		"account number":  {inbox.Account("sim", account), inbox.Account("sim", number)},
		"account holder":  {inbox.Account("sim", account), inbox.Account("sim", holder)},
		"account owner":   {inbox.Account("sim", account), inbox.Account("sim", owner)},
		"second review":   {inbox.Decision("sim", kyc.Decision{VendorRef: "V1", ApplicationID: "A1", State: kyc.Approved}), inbox.Decision("sim", kyc.Decision{VendorRef: "V2", ApplicationID: "A1", State: kyc.Approved})},
		"screened amount": {
			inbox.Screening("sim", ports.Transfer{ID: ports.TransferID{Env: "e"}, Amount: dec("1"), Risk: ports.RiskClear}),
			inbox.Screening("sim", ports.Transfer{ID: ports.TransferID{Env: "e"}, Amount: dec("2"), Risk: ports.RiskClear})},
	} {
		for _, reverse := range []bool{false, true} {
			if reverse {
				slices.Reverse(pair[:])
			}
			m := inbox.NewMemory()
			var changes []inbox.Change
			for i, e := range pair {
				err := m.Within(t.Context(), func(ctx context.Context, tx *inbox.MemoryTx) error {
					_, err := inbox.Apply(ctx, tx, inbox.Source{Channel: inbox.Query, Reference: fmt.Sprint(i)}, e, func(_ context.Context, _ *inbox.MemoryTx, c inbox.Change) (string, error) {
						changes = append(changes, c)
						return "", nil
					})
					return err
				})
				if err != nil {
					t.Fatal(name, err)
				}
			}
			if pair[0].Fact.Subject != pair[1].Fact.Subject || len(changes) != 2 || changes[1].Disposition != inbox.Divergent {
				t.Error("silent contradiction", name, reverse, len(changes))
				continue
			}
			first, second := changes[0], changes[1]
			if first.Disposition != inbox.Applied || second.Before != first.After() || second.After().Content != pair[1].Fact.Content || second.After().Proof != pair[1].Fact.Proof || second.After().Source.Reference != "1" {
				t.Error("the handler needs both facts", name, reverse)
			}
			if got := known(t, m, pair[0].Fact.Subject); got != first.After() {
				t.Error("the contradiction replaced the known fact", name, reverse)
			}
		}
	}
}

func known(t *testing.T, m *inbox.Memory, subject string) (out inbox.Fact) {
	t.Helper()
	if err := m.Within(t.Context(), func(ctx context.Context, tx *inbox.MemoryTx) (err error) {
		out, err = tx.Fact(ctx, subject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// 600 arrives first and 1000 is the new total. Booking differences gives 1000 in
// every order. Booking totals would give 1600.
func TestHandlerBooksTheDifference(t *testing.T) {
	reports := []ports.PayoutObservation{observed(ports.Accepted, "1000", "0", "0", ""), observed(ports.Partial, "1000", "600", "0", "tx1"), observed(ports.Succeeded, "1000", "1000", "0", "tx2")}
	reports[2].Cost.Value = dec("1.5")
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}, {1, 1, 2, 2}} {
		m := inbox.NewMemory()
		var total, gas amount.Decimal
		for _, i := range order {
			err := m.Within(t.Context(), func(ctx context.Context, tx *inbox.MemoryTx) error {
				_, err := inbox.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, inbox.Payout("sim", reports[i]), func(_ context.Context, _ *inbox.MemoryTx, c inbox.Change) (string, error) {
					total = must(total.Add(must(c.After().Progress.Sub(c.Before.Progress))))
					gas = must(gas.Add(must(c.After().Cost.Value.Sub(c.Before.Cost.Value))))
					return "", nil
				})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if total != dec("1000") || gas != dec("1.5") {
			t.Error("wrong total", order, total, gas)
		}
	}
}

// Only the network fee was corrected. The payout itself stays as it is.
func TestCostAdjustment(t *testing.T) {
	m := inbox.NewMemory()
	var seen []inbox.Change
	report := func(cost string, at time.Duration) inbox.Result {
		t.Helper()
		o := observed(ports.Succeeded, "1000", "1000", "0", "tx1")
		o.Cost.Value, o.At = dec(cost), clock().Add(at)
		var out inbox.Result
		if err := m.Within(t.Context(), func(ctx context.Context, tx *inbox.MemoryTx) (err error) {
			out, err = inbox.Apply(ctx, tx, inbox.Source{Channel: inbox.Query}, inbox.Payout("sim", o), func(_ context.Context, _ *inbox.MemoryTx, c inbox.Change) (string, error) {
				seen = append(seen, c)
				return "J", nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	report("1", 0)
	if r := report("1.25", time.Second); r != (inbox.Result{Disposition: inbox.CostAdjusted, Reference: "J"}) || len(seen) != 2 {
		t.Fatal(r)
	}
	last := seen[1]
	if last.Before.Cost.Value != dec("1") || last.After().Cost != (ports.Money{Asset: "TRX", Value: dec("1.25")}) || last.Before.Progress != last.After().Progress {
		t.Fatal(last.Before.Cost, last.After().Cost)
	}
	// The first report arrives again. It must not take the correction back.
	if r := report("1", 0); r.Disposition != inbox.Stale || len(seen) != 2 || known(t, m, "payout:sim:P1").Cost.Value != dec("1.25") {
		t.Fatal(r)
	}
}

// The answer to the request, the webhook and the query report the same payout.
// All three merge under one subject and none needs an invented event number.
func TestThreeWaysToOneFact(t *testing.T) {
	s := newVault()
	d := newDesk()
	merge := func(channel inbox.Channel, o ports.PayoutObservation) (out inbox.Result) {
		t.Helper()
		if err := d.Within(t.Context(), func(ctx context.Context, tx *inbox.MemoryTx) (err error) {
			out, err = inbox.Apply(ctx, tx, inbox.Source{Channel: channel}, inbox.Payout(simcobo.Provider, o), book)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	in := custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: ports.Money{Asset: "USDT", Value: dec("1000")}}
	if r := merge(inbox.Response, must(s.InitiateCryptoPayout(t.Context(), in))); r.Disposition != inbox.Applied {
		t.Fatal(r)
	}
	if err := s.Settle("P1", dec("0.5")); err != nil {
		t.Fatal(err)
	}
	if r := merge(inbox.Query, must(s.QueryPayout(t.Context(), "P1"))); r.Disposition != inbox.Applied {
		t.Fatal(r)
	}
	if got := intake(t, d, s.Drain(), s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED payout ACCEPTED 0", "APPLIED payout SUCCEEDED 1000")
	if f := known(t, d.Memory, "payout:simcobo:P1"); f.Source != (inbox.Source{Channel: inbox.Query}) || f.Progress != dec("1000") {
		t.Fatal(f)
	}
}

// Two providers may use the same numbers. Changeable data is no part of a
// subject, because it would hide a contradiction behind a new one.
func TestSubjects(t *testing.T) {
	line := ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "a", Asset: "USD", Network: "USD_ABA", ExternalTxID: "t"}, Status: ports.Booked, Risk: ports.RiskHigh}
	for want, build := range map[string]func(provider string) inbox.Evidence{
		"kyc:sim:A1:2": func(p string) inbox.Evidence {
			return inbox.Decision(p, kyc.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2})
		},
		"account:sim:V1": func(p string) inbox.Evidence {
			return inbox.Account(p, fiatrail.VirtualAccount{VendorRef: "V1", CustomerRef: "W1"})
		},
		"payout:sim:P1":                  func(p string) inbox.Evidence { return inbox.Payout(p, ports.UnknownPayout("P1")) },
		"transfer:sim:" + line.ID.Key():  func(p string) inbox.Evidence { return inbox.Transfer(p, line) },
		"screening:sim:" + line.ID.Key(): func(p string) inbox.Evidence { return inbox.Screening(p, line) },
	} {
		if got := build("sim").Fact.Subject; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		if build("other").Fact.Subject == want || build("").Fact.Subject != "" {
			t.Error("the provider is missing from", want)
		}
	}
}

// A signed event with a damaged body is filed once for a person, bytes
// included. It is neither rejected nor tried again.
func TestUnreadableEvent(t *testing.T) {
	s, vendor := newRail(t)
	d := newDesk()
	s.Drain()
	must(s.Deliver(simva.Wire{VendorRef: vendor, Rail: "USD_ABA", Originator: "Ada", Amount: dec("250")}))
	list := s.Drain(simkit.Garbled)
	seen, err := s.VerifyWebhook(list[0])
	e, failure := inbox.FromRail(list[0], seen, err)
	if !errors.Is(err, ports.ErrMalformed) || failure != nil || e.Kind != ports.EventUnreadable || !bytes.Equal(e.Raw, list[0].RawBody) || e.Detail["error"] == "" {
		t.Fatal(err, failure, e.Kind)
	}
	r, err := d.service.Accept(t.Context(), e)
	if err != nil || r.State != inbox.Processed || r.Result != (inbox.Result{Disposition: inbox.Unreadable, Reference: e.Key.EventID}) || !bytes.Equal(r.Event.Raw, list[0].RawBody) {
		t.Fatal(r.State, r.Result, err)
	}
	if n, err := d.service.Resume(t.Context(), 10); n != 0 || err != nil {
		t.Fatal("tried again", n, err)
	}
	if got := intake(t, d, append(list, list...), s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "UNREADABLE unreadable  ")
	// The readable original has the same number and other bytes.
	if got := intake(t, d, s.Resend(), s.VerifyWebhook, inbox.FromRail); len(got) != 1 || !errors.Is(got[0], inbox.ErrConflict) {
		t.Fatal(got)
	}
	// If the review cannot be written, the event stays pending.
	m := inbox.NewMemory()
	down := errors.New("database down")
	service := inbox.New(m, func(context.Context, *inbox.MemoryTx, inbox.Change) (string, error) { return "", down })
	if r, err := service.Accept(t.Context(), e); !errors.Is(err, down) || r.State != inbox.Received {
		t.Fatal(r.State, err)
	}
	if keys := must(m.Pending(t.Context(), 1)); len(keys) != 1 {
		t.Fatal(keys)
	}
}
