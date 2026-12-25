package inbox_test

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxmem"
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
	*inboxmem.Store
	service asker
}

func newDesk() desk {
	m := inboxmem.New()
	s, l := service(m, book), listens(nothing)
	l.Environment = ports.Simulated
	s.Service = must(inbox.New(m, s.merger, l))
	return desk{m, s}
}

func book(_ context.Context, tx memTx, c inbox.Change) (string, error) {
	name, _, _ := strings.Cut(c.After.Subject, ":")
	tx.Post(fmt.Sprintf("%s %s %s %s", c.Disposition, name, c.After.Outcome, c.Detail["amount"]+c.Detail["settled"]))
	return c.Source.Reference, nil
}

// intake is what the webhook handler will do: verify the raw bytes, then hand
// the event to the inbox. The provider confirms everything when it is asked.
func intake[E any](t *testing.T, d desk, list []ports.SignedPayload, verify func(ports.SignedPayload) (E, error), convert func(ports.SignedPayload, E, error) (inbox.Event, error)) (failures []error) {
	t.Helper()
	for _, p := range list {
		seen, err := verify(p)
		e, err := convert(p, seen, err)
		if err == nil {
			_, err = d.service.tell(t.Context(), e)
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
	in := kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: "L1", Fields: map[string]ports.Secret{"lastName": ports.NewSecret("canary")}, Hold: func(context.Context, string) error { return nil }}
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
		if e.Detail["level"] != "L1" {
			t.Fatal("nobody can tell for which level it was", e.Detail)
		}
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
		if got := must(sealer(1).Merge(inbox.Fact{}, e)); e.Fact.Stage != inbox.None || got.Disposition != inbox.Stale || !got.After.Equal(inbox.Fact{}) {
			t.Error("an empty observation became a fact", e.Fact)
		}
	}
}

func observed(outcome ports.Outcome, requested, settled, failed, ref string) ports.PayoutObservation {
	return ports.PayoutObservation{PayoutID: "P1", Outcome: outcome, Network: "TRC20", Target: ports.NewSecret("receiver"), Requested: ports.Money{Asset: "USDT", Value: dec(requested)},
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
	account := fiatrail.VirtualAccount{VendorRef: "V1", CustomerRef: "W1", Currency: "USD", State: fiatrail.AccountOpen, HolderName: ports.NewSecret("Ada"), AccountNumber: ports.NewSecret("1"),
		BankName: "B", RoutingNumber: "999999992", SwiftCode: "ZZZZUS00", Reference: "ref", At: clock()}
	number, holder, owner := account, account, account
	bank, routing, swift, reference := account, account, account, account
	bank.BankName, routing.RoutingNumber, swift.SwiftCode, reference.Reference = "C", "999999993", "YYYYUS00", "other"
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
		"deducted":          {moved(none), moved(func(x *ports.Transfer) { x.Deducted = dec("1") })},
		"payer":             {moved(none), moved(func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("other") })},
		"returned payout":   {moved(func(x *ports.Transfer) { x.PayoutID = "P1" }), moved(func(x *ports.Transfer) { x.PayoutID = "P2" })},
		"unbooked amount":   {moved(func(x *ports.Transfer) { x.Status = ports.Confirming }), moved(func(x *ports.Transfer) { x.Amount = dec("1000") })},
		"receiver":          {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.Target = ports.NewSecret("other") })},
		"payout asset":      {paid(full, same), paid(full, func(o *ports.PayoutObservation) { o.Requested.Asset = "USD" })},
		"account number":    {inbox.Account("sim", account), inbox.Account("sim", number)},
		"account holder":    {inbox.Account("sim", account), inbox.Account("sim", holder)},
		"account owner":     {inbox.Account("sim", account), inbox.Account("sim", owner)},
		"account bank":      {inbox.Account("sim", account), inbox.Account("sim", bank)},
		"account routing":   {inbox.Account("sim", account), inbox.Account("sim", routing)},
		"account SWIFT":     {inbox.Account("sim", account), inbox.Account("sim", swift)},
		"account reference": {inbox.Account("sim", account), inbox.Account("sim", reference)},
		"second review":     {inbox.Decision("sim", kyc.Decision{VendorRef: "V1", ApplicationID: "A1", State: kyc.Approved}), inbox.Decision("sim", kyc.Decision{VendorRef: "V2", ApplicationID: "A1", State: kyc.Approved})},
		"screened amount": {
			inbox.Screening("sim", ports.Transfer{ID: ports.TransferID{Env: "e"}, Amount: dec("1"), Risk: ports.RiskClear}),
			inbox.Screening("sim", ports.Transfer{ID: ports.TransferID{Env: "e"}, Amount: dec("2"), Risk: ports.RiskClear})},
	} {
		for _, reverse := range []bool{false, true} {
			if reverse {
				slices.Reverse(pair[:])
			}
			r := record(t)
			r.apply(pair[0])
			first := r.known(pair[0].Fact.Subject)
			if out := r.apply(pair[1]); pair[0].Fact.Subject != pair[1].Fact.Subject || out.Disposition != inbox.Divergent || len(r.changes) != 2 {
				t.Error("silent contradiction", name, reverse, out.Disposition)
				continue
			}
			change := r.changes[1]
			if !change.Before.Equal(first) || change.After.Equal(first) || len(change.Differs) != 1 || change.Content == nil {
				t.Error("the handler needs both facts and the difference", name, reverse, change.Differs)
			}
			if !r.known(pair[0].Fact.Subject).Equal(first) {
				t.Error("the contradiction replaced the known fact", name, reverse)
			}
		}
	}
}

func known(t *testing.T, m *inboxmem.Store, subject string) (out inbox.Fact) {
	t.Helper()
	if err := m.Within(t.Context(), func(ctx context.Context, tx memTx) (err error) {
		out, err = tx.Fact(ctx, subject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// Fields that one report leaves out are filled in by the other. Banks also
// change letter case and blanks in names. Neither is a contradiction.
func TestMissingIsNotDifferent(t *testing.T) {
	full := observed(ports.Succeeded, "1000", "1000", "0", "txA")
	account := fiatrail.VirtualAccount{VendorRef: "V1", CustomerRef: "W1", Currency: "USD", State: fiatrail.AccountOpen, HolderName: ports.NewSecret("Ada Lovelace"), BankName: "First Bank",
		AccountNumber: ports.NewSecret("1"), RoutingNumber: "999999992", Reference: "ref", At: clock()}
	pending, renamed := account, account
	pending.State, pending.HolderName, pending.BankName, pending.AccountNumber, pending.RoutingNumber, pending.Reference = fiatrail.AccountPending, ports.Secret{}, "", ports.Secret{}, "", ""
	renamed.HolderName, renamed.BankName = ports.NewSecret(" ADA  lovelace"), "FIRST BANK"
	wire := func(payer string) inbox.Evidence {
		return moved(func(x *ports.Transfer) {
			x.ID.Asset, x.ID.Network, x.Contract, x.Counterparty = "USD", "USD_ABA", "", ports.NewSecret(payer)
		})
	}
	chain := func(from string) inbox.Evidence {
		return moved(func(x *ports.Transfer) { x.ID.Network, x.Counterparty = "ERC20", ports.NewSecret(from) })
	}
	tron := func(text string) inbox.Evidence {
		return moved(func(x *ports.Transfer) {
			x.ID.Network, x.Counterparty, x.Destination, x.Contract = "TRC20", ports.NewSecret(text), text, text
		})
	}
	for name, c := range map[string]struct {
		poor, rich inbox.Evidence
		want       inbox.Disposition
	}{
		"returned payout":    {moved(func(*ports.Transfer) {}), moved(func(x *ports.Transfer) { x.PayoutID = "P1" }), inbox.Completed},
		"payer":              {wire(""), wire("Ada"), inbox.Completed},
		"destination":        {moved(func(x *ports.Transfer) { x.Destination = "" }), moved(func(*ports.Transfer) {}), inbox.Completed},
		"transaction number": {paid(full, func(o *ports.PayoutObservation) { o.ExternalRef = "" }), paid(full, func(*ports.PayoutObservation) {}), inbox.Completed},
		"bank details":       {inbox.Account("sim", pending), inbox.Account("sim", account), inbox.Applied},
		"payer spelling":     {wire("Ada Lovelace"), wire("ADA  LOVELACE "), inbox.Unchanged},
		"TRON payer":         {tron("TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"), tron("41a614f803b6fd780986a42c78ec9c7f77e6ded13c"), inbox.Unchanged},
		"confirmations":      {moved(func(*ports.Transfer) {}), moved(func(x *ports.Transfer) { x.Confirmations = 9 }), inbox.Unchanged},
		"account spelling":   {inbox.Account("sim", account), inbox.Account("sim", renamed), inbox.Unchanged},
		"address checksum":   {chain("0xAbC"), chain("0xabc"), inbox.Unchanged},
	} {
		r := record(t)
		r.apply(c.poor)
		if out := r.apply(c.rich); out.Disposition != c.want {
			t.Error("poor first", name, out.Disposition, r.changes[len(r.changes)-1].Differs)
		}
		// The poorer report comes again. It neither removes anything nor alarms.
		told, before := len(r.changes), r.known(c.rich.Fact.Subject)
		if out := r.apply(c.poor); out.Disposition == inbox.Divergent || len(r.changes) != told || !r.known(c.rich.Fact.Subject).Equal(before) {
			t.Error("poor again", name, out.Disposition)
		}
		for part, value := range c.rich.Content {
			if _, kept := before.Content[part]; !kept && value != (ports.Secret{}) {
				t.Error("not filled in", name, part)
			}
		}
	}
	// An empty value is as good as none.
	blank := wire("")
	blank.Content["payout_id"] = ports.Secret{}
	if got := must(sealer(1).Merge(inbox.Fact{}, blank)); len(got.After.Content) != len(blank.Content)-1 {
		t.Fatal(got.After.Content)
	}
	// Once filled in, the value is as firm as any other.
	r := record(t)
	r.apply(wire(""))
	r.apply(wire("Ada"))
	if out := r.apply(wire("Bob")); out.Disposition != inbox.Divergent || !slices.Equal(r.changes[len(r.changes)-1].Differs, []string{"counterparty"}) {
		t.Fatal(out)
	}
	// Outside ERC20 letter case belongs to the address.
	upper := moved(func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("FROM") })
	r.apply(moved(func(*ports.Transfer) {}))
	if out := r.apply(upper); out.Disposition != inbox.Divergent {
		t.Fatal(out)
	}
}

// A webhook without the receiver is booked and marked. Only a report that names
// the registered receiver removes the mark.
func TestUnverifiedReceiver(t *testing.T) {
	full := observed(ports.Succeeded, "1000", "1000", "0", "txA")
	named := paid(full, func(*ports.PayoutObservation) {})
	silent := paid(full, func(o *ports.PayoutObservation) { o.Target = ports.Secret{} })
	other := paid(full, func(o *ports.PayoutObservation) { o.Target = ports.NewSecret("other") })
	intent := must(inbox.Intent("sim", "P1", full.Network, full.Requested, full.Target, clock()))
	registered := func() *recorder {
		r := record(t)
		if out, err := r.try(inbox.Request, intent); err != nil || out != (inbox.Result{Disposition: inbox.Applied, Reference: "J"}) {
			t.Fatal(out, err)
		}
		return r
	}
	const subject = "payout:sim:P1"

	r := registered()
	if out := must(r.try(inbox.Response, silent)); out.Disposition != inbox.Applied || !out.Unverified || !r.changes[1].After.Unverified || r.known(subject).Progress != dec("1000") {
		t.Fatal("not booked, or booked as checked", out)
	}
	if out := must(r.try(inbox.Response, silent)); out.Disposition != inbox.Unchanged || !out.Unverified {
		t.Fatal("repetition is no check", out)
	}
	if out := r.apply(named); out.Disposition != inbox.Completed || out.Unverified || r.known(subject).Unverified || !r.changes[2].Before.Unverified || r.changes[2].After.Progress != dec("1000") || r.known(subject).Source.Channel != inbox.Query {
		t.Fatal("the query did not check", out)
	}
	if out := r.apply(silent); out.Disposition != inbox.Unchanged || out.Unverified || len(r.changes) != 3 {
		t.Fatal("a silent report undid the check", out)
	}
	if out := r.apply(paid(full, func(o *ports.PayoutObservation) { o.Network = "ERC20" })); out.Disposition != inbox.Divergent || out.Unverified || r.known(subject).Unverified {
		t.Fatal("a contradiction undid the check", out)
	}

	r = registered()
	r.apply(silent)
	if out := r.apply(other); out.Disposition != inbox.Divergent || !out.Unverified || r.changes[2].Differs[0] != "target" || !r.known(subject).Unverified {
		t.Fatal("another receiver passed", out)
	}
	r = registered()
	if out := r.apply(named); out.Disposition != inbox.Applied || out.Unverified {
		t.Fatal(out)
	}
	// The next state needs a check of its own.
	r = registered()
	r.apply(paid(observed(ports.Accepted, "1000", "0", "0", ""), func(*ports.PayoutObservation) {}))
	if out := r.apply(silent); out.Disposition != inbox.Applied || !out.Unverified {
		t.Fatal(out)
	}
	// A state that was never checked, followed by a new one that is.
	r = registered()
	r.apply(paid(observed(ports.Accepted, "1000", "0", "0", ""), func(o *ports.PayoutObservation) { o.Target = ports.Secret{} }))
	if f := r.known(subject); f.Outcome != "ACCEPTED" || !f.Unverified {
		t.Fatal(f.Outcome, f.Unverified)
	}
	if out := r.apply(named); out.Disposition != inbox.Applied || out.Unverified || r.known(subject).Unverified || r.changes[2].After.Unverified {
		t.Fatal("the mark of the old state survived", out)
	}
	// Nothing was registered, so what the provider names proves nothing.
	r = record(t)
	r.apply(silent)
	if out := r.apply(named); out.Disposition != inbox.Completed || !out.Unverified {
		t.Fatal("checked against nothing", out)
	}
	if out := r.apply(intent); out.Disposition != inbox.Completed || !out.Unverified || !r.known(subject).Registered || r.known(subject).Outcome != "SUCCEEDED" {
		t.Fatal(out)
	}
	if out := r.apply(named); out.Disposition != inbox.Completed || out.Unverified {
		t.Fatal(out)
	}
	// The first report already contradicts what the platform asked for.
	r = registered()
	if out := r.apply(paid(full, func(o *ports.PayoutObservation) { o.Requested.Value, o.Settled = dec("900"), dec("900") })); out.Disposition != inbox.Divergent || r.known(subject).Stage != inbox.Planned {
		t.Fatal(out)
	}
}

// An intent with a gap could not be compared later, so it is refused. A mark
// without a sealed receiver vouches for nobody either.
func TestIncompleteIntent(t *testing.T) {
	full := observed(ports.Succeeded, "1000", "1000", "0", "txA")
	money, now, zero := full.Requested, clock(), full.Requested
	zero.Value = amount.Decimal{}
	for name, build := range map[string]func() (inbox.Evidence, error){
		"provider":  func() (inbox.Evidence, error) { return inbox.Intent("", "P1", "TRC20", money, full.Target, now) },
		"payout_id": func() (inbox.Evidence, error) { return inbox.Intent("sim", "", "TRC20", money, full.Target, now) },
		"network":   func() (inbox.Evidence, error) { return inbox.Intent("sim", "P1", "", money, full.Target, now) },
		"amount": func() (inbox.Evidence, error) {
			return inbox.Intent("sim", "P1", "TRC20", ports.Money{}, full.Target, now)
		},
		"zero":   func() (inbox.Evidence, error) { return inbox.Intent("sim", "P1", "TRC20", zero, full.Target, now) },
		"target": func() (inbox.Evidence, error) { return inbox.Intent("sim", "P1", "TRC20", money, ports.Secret{}, now) },
		"address": func() (inbox.Evidence, error) {
			return inbox.Intent("sim", "P1", "TRC20", money, custody.CryptoPayoutRequest{Network: "TRC20"}.Target(), now)
		},
		"time": func() (inbox.Evidence, error) {
			return inbox.Intent("sim", "P1", "TRC20", money, full.Target, time.Time{})
		},
	} {
		if e, err := build(); !errors.Is(err, inbox.ErrInvalid) || e.Fact.Subject != "" || e.Content != nil {
			t.Error("accepted without", name)
		}
	}
	// Somebody builds the evidence by hand.
	r := record(t)
	bare := must(inbox.Intent("sim", "P1", "TRC20", money, full.Target, now))
	bare.Content["target"] = ports.Secret{}
	if out, err := r.try(inbox.Request, bare); !errors.Is(err, inbox.ErrInvalid) || out != (inbox.Result{}) || r.known("payout:sim:P1").Stage != inbox.None {
		t.Fatal(out, err)
	}
	// A stored fact carries the mark, but no receiver. The provider names one.
	marked := inbox.Fact{Subject: "payout:sim:P1", Stage: inbox.Planned, Outcome: "REQUESTED", Registered: true, At: now}
	if err := r.Within(t.Context(), func(ctx context.Context, tx memTx) error { return tx.SetFact(ctx, marked) }); err != nil {
		t.Fatal(err)
	}
	named := paid(full, func(*ports.PayoutObservation) {})
	for range 2 {
		if out := r.apply(named); !out.Unverified || r.known("payout:sim:P1").Registered {
			t.Fatal("the provider vouched for itself", out)
		}
	}
}

// Two transfers of one payout are in the same block. The clock stands still, and
// the three webhooks arrive in every order.
func TestPartsInOneMoment(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		s, m := newVault(), inboxmem.New()
		in := custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: ports.Money{Asset: "USDT", Value: dec("1000")}}
		must(s.InitiateCryptoPayout(t.Context(), in))
		if err := errors.Join(s.Pay("P1", dec("600"), dec("7")), s.Pay("P1", dec("400"), dec("6"))); err != nil {
			t.Fatal(err)
		}
		var moved, booked amount.Decimal
		sv := service(m, func(_ context.Context, _ memTx, c inbox.Change) (string, error) {
			if c.Disposition == inbox.Divergent || c.CostConflict != nil {
				t.Error("invented a contradiction", order, c.Differs)
			}
			moved, booked = must(moved.Add(must(c.After.Progress.Sub(c.Before.Progress)))), must(booked.Add(must(c.After.Cost.Value.Sub(c.Before.Cost.Value))))
			return "", nil
		})
		must(sv.learn(t.Context(), inbox.Source{Channel: inbox.Request}, must(inbox.Intent(simcobo.Provider, "P1", in.Network, in.Amount, in.Target(), clock()))))
		list := s.Drain()
		if len(list) != 3 {
			t.Fatal(len(list))
		}
		for _, i := range order {
			e := must(inbox.FromCustody(list[i], must(s.VerifyWebhook(list[i])), nil))
			if !e.Fact.At.Equal(clock()) {
				t.Fatal("the clock moved")
			}
			must(sv.tell(t.Context(), e))
		}
		f := known(t, m, "payout:simcobo:P1")
		if f.Stage != inbox.Final || f.Outcome != "SUCCEEDED" || f.Progress != dec("1000") || f.Cost != (ports.Money{Asset: "TRX", Value: dec("13")}) || f.Unverified || moved != dec("1000") || booked != dec("13") {
			t.Error(order, f.Outcome, f.Progress, f.Cost.Value, "booked", moved, booked)
		}
	}
}

// The answer to the request, the webhook and the query report the same payout.
// All three merge under one subject and none needs an invented event number.
func TestThreeWaysToOneFact(t *testing.T) {
	s := newVault()
	d := newDesk()
	merge := func(channel inbox.Channel, e inbox.Evidence) inbox.Result {
		return must(d.service.learn(t.Context(), inbox.Source{Channel: channel}, e))
	}
	in := custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: ports.Money{Asset: "USDT", Value: dec("1000")}}
	if r := merge(inbox.Request, must(inbox.Intent(simcobo.Provider, in.PayoutID, in.Network, in.Amount, in.Target(), clock()))); r.Disposition != inbox.Applied {
		t.Fatal(r)
	}
	if r := merge(inbox.Response, inbox.Payout(simcobo.Provider, must(s.InitiateCryptoPayout(t.Context(), in)))); r.Disposition != inbox.Applied || r.Unverified {
		t.Fatal(r)
	}
	if err := s.Settle("P1", dec("0.5")); err != nil {
		t.Fatal(err)
	}
	if r := merge(inbox.Query, inbox.Payout(simcobo.Provider, must(s.QueryPayout(t.Context(), "P1")))); r.Disposition != inbox.Applied || r.Unverified {
		t.Fatal(r)
	}
	if got := intake(t, d, s.Drain(), s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED payout REQUESTED ", "APPLIED payout ACCEPTED 0", "APPLIED payout SUCCEEDED 1000")
	if f := known(t, d.Store, "payout:simcobo:P1"); f.Source != (inbox.Source{Channel: inbox.Query}) || f.Progress != dec("1000") {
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
	if transfer, screening := inbox.Subjects("sim", "T1"); transfer != "transfer:sim:T1" || screening != "screening:sim:T1" {
		t.Error("other names", transfer, screening)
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
	// The provider sends the complete body under the same number. It is booked,
	// and the damaged bytes stay on file.
	resent := s.Resend()
	original := must(inbox.FromRail(resent[0], must(s.VerifyWebhook(resent[0])), nil))
	if original.Key.EventID != e.Detail["event_id"] || original.Key == e.Key {
		t.Fatal(original.Key, e.Detail["event_id"])
	}
	for _, replay := range []bool{false, true} {
		want := inbox.Applied
		if replay {
			want = inbox.Triggered // Nobody asks once more.
		}
		if r, err := d.service.tell(t.Context(), original); err != nil || r.Replay != replay || r.Result.Disposition != want || !bytes.Equal(r.Event.Raw, resent[0].RawBody) {
			t.Fatal(r.Result, err)
		}
	}
	equal(t, d.Effects(), "UNREADABLE unreadable  ", "APPLIED transfer BOOKED 250")
	if r, err := d.service.Accept(t.Context(), e); err != nil || !r.Replay || !bytes.Equal(r.Event.Raw, list[0].RawBody) {
		t.Fatal("the damaged evidence is gone", err)
	}
	// Other damage under the same number is evidence of its own.
	cut := bytes.Clone(list[0].RawBody)
	cut[len(cut)-1]++
	again := seen.Delivery
	again.Digest = sha256.Sum256(cut)
	second := must(inbox.FromRail(ports.SignedPayload{RawBody: cut}, fiatrail.WebhookEvent{Delivery: again}, ports.ErrMalformed))
	if r, err := d.service.Accept(t.Context(), second); err != nil || r.Replay || r.Result.Disposition != inbox.Unreadable {
		t.Fatal(r.Result, err)
	}
	// If the review cannot be written, the event stays pending.
	m := inboxmem.New()
	down := errors.New("database down")
	stuck := service(m, func(context.Context, memTx, inbox.Change) (string, error) { return "", down })
	if r, err := stuck.Accept(t.Context(), e); !errors.Is(err, down) || r.State != inbox.Received {
		t.Fatal(r.State, err)
	}
	if keys := must(m.Pending(t.Context(), 1)); len(keys) != 1 {
		t.Fatal(keys)
	}
}

// A provider may write anything into its reason. Only known codes are shown.
func TestReasonsAreCodes(t *testing.T) {
	read := map[string]func(string) inbox.Evidence{
		"decision": func(reason string) inbox.Evidence {
			return inbox.Decision("sim", kyc.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 1, State: kyc.Rejected, Reason: reason})
		},
		"account": func(reason string) inbox.Evidence {
			return inbox.Account("sim", fiatrail.VirtualAccount{VendorRef: "V1", State: fiatrail.AccountRejected, Reason: reason})
		},
		"payout": func(reason string) inbox.Evidence {
			o := observed(ports.FailedUnpaid, "1000", "0", "1000", "")
			o.Reason = reason
			return inbox.Payout("sim", o)
		},
	}
	for name, evidence := range read {
		for text, want := range map[string]string{"": "", "BANK_REJECTED": "BANK_REJECTED", "NETWORK_REJECTED": "NETWORK_REJECTED", "INSUFFICIENT_FUNDS": "INSUFFICIENT_FUNDS",
			"DOCUMENT_UNREADABLE": "DOCUMENT_UNREADABLE", "COMPLIANCE": "COMPLIANCE", "DATA_MISMATCH": "DATA_MISMATCH", "DOCUMENT_EXPIRED": "DOCUMENT_EXPIRED",
			"DOCUMENT_INCOMPLETE": "DOCUMENT_INCOMPLETE", "SELFIE_MISMATCH": "SELFIE_MISMATCH", "ADDRESS_PROOF_INVALID": "ADDRESS_PROOF_INVALID", "holder Ada Example does not match": "OTHER", "EXAMPLE": "OTHER", "000123456789": "OTHER", "BANK_REJECTED 000123456789": "OTHER"} {
			if got := evidence(text).Detail["reason"]; got != want {
				t.Errorf("%s: %q became %q", name, text, got)
			}
		}
	}
}
