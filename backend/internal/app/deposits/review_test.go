package deposits

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func (d *desk) Case(context.Context, int64) (Case, error) { return d.kase, d.call("") }

func (d *desk) Ruling(context.Context, int64) (Ruling, error) { return d.ruling, d.call("locked") }

func (d *desk) Record(context.Context, string) (Record, error) { return d.record, d.call("") }

func (d *desk) Return(_ context.Context, _ int64, by, reason string) error {
	return d.call("returned %s %s", by, reason)
}

func (d *desk) Propose(_ context.Context, _ int64, p Decision, facts []byte) error {
	d.ruling.Digest = facts
	return d.call("proposed %s %s", p.By, p.Choice)
}

func (d *desk) Approve(_ context.Context, _ int64, request, by string, term time.Duration) error {
	return d.call("approved %s %s %s", by, request, term)
}

func (d *desk) Adopt(_ context.Context, id int64, _ string, next Replacement) error {
	d.next, d.listing.Adopted = next, id
	return d.call("adopted %d", id)
}

func (d *desk) Close(_ context.Context, _ int64, was ports.Secret) error {
	d.was = was.Reveal()
	return d.call("closed")
}

func (d *desk) Postpone(_ context.Context, _ int64, wait time.Duration) error {
	return d.call("postponed %s", wait)
}

func (d *desk) Receiver(_ context.Context, id string) (Receiver, error) {
	out, ok := d.receiver[id]
	if err := d.call(""); err != nil || ok {
		return out, err
	}
	return Receiver{}, ErrNoReceiver
}

func (d *desk) Register(_ context.Context, r Receiver) error {
	d.receiver[r.ID] = r
	return d.call("registered %s", r.ID)
}

// contradicted is a case about a report that differs from the record in what change does.
func contradicted(status Status, change func(*ports.Transfer)) *desk {
	d := newDesk()
	known := changed(wire(), func(x *ports.Transfer) { x.Destination = "acct" })
	d.record = Record{Transfer: known, Deposit: "D1", Status: status}
	d.kase = Case{Account: pool, Kind: transferDivergent, Subject: "transfer:cobo:t1", Transfer: known.ID.Key(), Source: inbox.Source{Channel: inbox.Query, Reference: "7:1"},
		Evidence: evidence(transferDivergent, "cobo", changed(known, change), known.ID)}
	return d
}

func reviews(t *testing.T, d *desk) *Reviews[*desk] {
	t.Helper()
	s, err := NewReviews[*desk](d, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// broken runs a command again and again, and breaks one call after the other.
func broken(t *testing.T, build func() *desk, run func(*desk) error) {
	t.Helper()
	whole := build()
	if err := run(whole); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= whole.calls; n++ {
		d := build()
		d.breaks = n
		if err := run(d); !errors.Is(err, errDown) || slices.ContainsFunc(d.did, func(s string) bool { return strings.HasPrefix(s, "TOLD") }) {
			t.Fatal("call", n, err, d.did)
		}
	}
}

func TestNewReviews(t *testing.T) {
	for _, c := range []struct {
		store Store[*desk]
		term  time.Duration
	}{{nil, time.Hour}, {newDesk(), 0}} {
		if s, err := NewReviews[*desk](c.store, c.term); s != nil || !errors.Is(err, ErrUnconfigured) {
			t.Error(c.term, err)
		}
	}
}

// A report replaces the payer and, until the money is booked, the amount. It never
// replaces the place, and never a second time.
func TestReplacement(t *testing.T) {
	six, _ := amount.Parse("6", 6)
	more := func(x *ports.Transfer) { x.Amount = six }
	eve := func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Eve") }
	for name, c := range map[string]struct {
		at     *desk
		amount string
		payer  string
	}{
		"amount":               {contradicted(Observed, more), "6", ""},
		"payer":                {contradicted(KYTPending, eve), "0", "EVE"},
		"both":                 {contradicted(Confirming, func(x *ports.Transfer) { more(x); eve(x) }), "6", "EVE"},
		"payer on hold":        {contradicted(Hold, eve), "0", "EVE"},
		"amount on hold":       {contradicted(Hold, more), "", ""},
		"credited":             {contradicted(Available, eve), "", ""},
		"reversed":             {contradicted(Reversed, eve), "", ""},
		"other place":          {contradicted(Observed, func(x *ports.Transfer) { eve(x); x.Destination = "acct-2" }), "", ""},
		"other kind":           {contradicted(Observed, func(x *ports.Transfer) { x.Kind = ports.PayoutReturn }), "", ""},
		"other deduction":      {contradicted(Observed, func(x *ports.Transfer) { x.Deducted = six }), "", ""},
		"nothing else":         {contradicted(Observed, func(x *ports.Transfer) { x.Counterparty = ports.NewSecret(" ADA  example") }), "", ""},
		"less than is known":   {contradicted(Observed, func(x *ports.Transfer) { x.Counterparty, x.Destination = ports.Secret{}, "" }), "", ""},
		"no deposit":           {&desk{kase: contradicted(Observed, more).kase}, "", ""},
		"adopted once already": {func() *desk { d := contradicted(Observed, more); d.record.Adopted = true; return d }(), "", ""},
		"no movement":          {func() *desk { d := contradicted(Observed, more); d.kase.Transfer = ""; return d }(), "", ""},
		"not an amount": {func() *desk {
			d := contradicted(Observed, more)
			d.kase.Evidence = ports.NewSecret(strings.Replace(d.kase.Evidence.Reveal(), `"amount":"6"`, `"amount":"-6"`, 1))
			return d
		}(), "", ""},
	} {
		got, err := c.at.kase.replacement(c.at.record)
		if c.amount == "" {
			if !errors.Is(err, ErrRefused) {
				t.Error(name, "is not refused", got.Amount, err)
			}
			continue
		}
		if err != nil || got.Amount.String() != c.amount || got.Payer.Reveal() != c.payer || got.Was.Reveal() != `{"amount":"5","counterparty":"ada example"}` {
			t.Error(name, got.Amount, got.Payer.Reveal(), got.Was.Reveal(), err)
		}
	}
}

// Every case is about one movement. An answer about another one leads back to what was
// asked, and a line that nobody could read to nothing.
func TestCaseMovement(t *testing.T) {
	asked := coin().ID
	asked.LineIndex = 4
	for name, c := range map[string]struct {
		kase Case
		want ports.TransferID
		ok   bool
	}{
		"report":     {Case{Transfer: "t1", Evidence: evidence(fakeToken, "cobo", coin(), asked)}, changed(coin(), func(x *ports.Transfer) { x.ID.ExternalTxID = "aa" }).ID, true},
		"mismatch":   {Case{Transfer: "t1", Evidence: evidence(mismatchedAnswer, "cobo", coin(), asked)}, asked, true},
		"unreadable": {Case{Evidence: evidence(fakeToken, "cobo", coin(), asked)}, ports.TransferID{}, false},
		"no text":    {Case{Transfer: "t1", Evidence: ports.NewSecret("{")}, ports.TransferID{}, false},
	} {
		if got, ok := c.kase.movement(); ok != c.ok || got != c.want {
			t.Error(name, got, ok)
		}
	}
	if (Case{Kind: "PAYOUT_DISPUTE"}).choices() != nil || !slices.Equal(Case{Kind: screeningDiffers}.choices(), []string{keep, confirmRisk}) {
		t.Error("decided like something else")
	}
}

// Two people, one proposal, and the facts that it was made on. A repeated request
// changes nothing and says so.
func TestReviews(t *testing.T) {
	eve := func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Eve") }
	p := Decision{Request: "p1", By: "ops-1", Choice: adopt, Grounds: "their letter"}
	line := func() *desk {
		d := newDesk()
		d.kase, d.ruling = Case{Account: pool, Kind: badLine, Subject: "line:cobo:pool"}, Ruling{Status: CaseOpen}
		return d
	}
	open := func() *desk {
		d := contradicted(Confirming, eve)
		d.ruling = Ruling{Status: CaseOpen, Basis: "facts"}
		return d
	}
	proposed := func() *desk {
		d := open()
		d.ruling.Status, d.ruling.Now, d.ruling.Digest = CaseProposed, Round{Decision: p}, digest("facts")
		return d
	}
	approved := func() *desk {
		d := proposed()
		d.ruling.Status, d.ruling.Now.Approval, d.ruling.Now.ApprovedBy = CaseApproved, "a1", "ops-2"
		return d
	}
	returned := func() *desk {
		d := open()
		d.ruling.Before = []Round{{Decision: p, Approval: "a1", ApprovedBy: "ops-2", ReturnedBy: "ops-3", Reason: "not enough"}}
		return d
	}
	with := func(change func(*Decision)) Decision { d := p; change(&d); return d }
	named := with(func(d *Decision) { d.Choice, d.Movement = recheck, wire().ID })
	propose := func(d Decision) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Propose(t.Context(), 7, d) }
	}
	approve := func(proposal, request, by string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Approve(t.Context(), 7, proposal, request, by) }
	}
	reject := func(proposal, by, reason string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Reject(t.Context(), 7, proposal, by, reason) }
	}
	for name, c := range map[string]struct {
		at     func() *desk
		run    func(*Reviews[*desk]) (bool, error)
		did    string // Beside the lock.
		replay bool
		want   error
	}{
		"proposed":                {at: open, run: propose(p), did: "proposed ops-1 ADOPT"},
		"proposed again":          {at: approved, run: propose(p), replay: true},
		"proposed again, late":    {at: returned, run: propose(p), replay: true},
		"another after a return":  {at: returned, run: propose(with(func(d *Decision) { d.Request, d.Choice = "p2", keep })), did: "proposed ops-1 KEEP"},
		"number of another":       {at: proposed, run: propose(with(func(d *Decision) { d.Choice = keep })), want: ErrRequest},
		"number of an earlier":    {at: returned, run: propose(with(func(d *Decision) { d.By = "ops-2" })), want: ErrRequest},
		"second proposal":         {at: proposed, run: propose(with(func(d *Decision) { d.Request = "p2" })), want: ErrDecided},
		"wrong choice":            {at: open, run: propose(with(func(d *Decision) { d.Choice = recheck })), want: ErrRefused},
		"not possible":            {at: func() *desk { d := open(); d.record.Status = Available; return d }, run: propose(p), want: ErrRefused},
		"no number":               {at: open, run: propose(with(func(d *Decision) { d.Request = "" })), want: inbox.ErrInvalid},
		"named without need":      {at: open, run: propose(with(func(d *Decision) { d.Movement = wire().ID })), want: ErrRefused},
		"line named":              {at: line, run: propose(named), did: "proposed ops-1 RECHECK"},
		"line dismissed":          {at: line, run: propose(with(func(d *Decision) { d.Choice = dismiss })), did: "proposed ops-1 DISMISS"},
		"line without a name":     {at: line, run: propose(with(func(d *Decision) { d.Choice = recheck })), want: ErrRefused},
		"line half named":         {at: line, run: propose(with(func(d *Decision) { d.Choice, d.Movement = recheck, ports.TransferID{Env: "SIMULATED"} })), want: ErrRefused},
		"line of another account": {at: line, run: propose(with(func(d *Decision) { d.Choice, d.Movement = recheck, wire().ID; d.Movement.ProviderAccount = "other" })), want: ErrRefused},
		"line of another world":   {at: line, run: propose(with(func(d *Decision) { d.Choice, d.Movement = recheck, wire().ID; d.Movement.Env = "production" })), want: ErrRefused},

		"approved":             {at: proposed, run: approve("p1", "a1", "ops-2"), did: "approved ops-2 a1 1h0m0s"},
		"approved again":       {at: approved, run: approve("p1", "a1", "ops-2"), replay: true},
		"approved again, late": {at: returned, run: approve("p1", "a1", "ops-2"), replay: true},
		"approval of another":  {at: approved, run: approve("p1", "a1", "ops-3"), want: ErrRequest},
		"one person":           {at: proposed, run: approve("p1", "a1", "ops-1"), want: ErrSamePerson},
		"not that proposal":    {at: proposed, run: approve("p0", "a1", "ops-2"), want: ErrDecided},
		"nothing to approve":   {at: open, run: approve("p1", "a1", "ops-2"), want: ErrDecided},
		"facts have changed":   {at: func() *desk { d := proposed(); d.ruling.Basis = "news"; return d }, run: approve("p1", "a1", "ops-2"), want: ErrChanged},
		"nobody":               {at: proposed, run: approve("p1", "a1", ""), want: inbox.ErrInvalid},

		"rejected":          {at: proposed, run: reject("p1", "ops-1", "a mistake"), did: "returned ops-1 a mistake"},
		"rejected again":    {at: returned, run: reject("p1", "ops-3", "not enough"), replay: true},
		"rejected too late": {at: approved, run: reject("p1", "ops-2", "no"), want: ErrDecided},
		"reject another":    {at: proposed, run: reject("p2", "ops-2", "no"), want: ErrDecided},
	} {
		t.Run(name, func(t *testing.T) {
			d := c.at()
			replay, err := c.run(reviews(t, d))
			if got := strings.Join(slices.DeleteFunc(d.did, func(s string) bool { return s == "locked" }), "|"); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) || replay != c.replay || got != c.did {
				t.Fatalf("%v %v %q", err, replay, got)
			}
			if c.want == nil {
				broken(t, c.at, func(d *desk) error { _, err := c.run(reviews(t, d)); return err })
			}
		})
	}
	d := open()
	if _, err := reviews(t, d).Propose(t.Context(), 7, p); err != nil || !slices.Equal(d.ruling.Digest, digest("facts")) || !d.again {
		t.Fatal("bound to other facts", err)
	}
}

// A place has one spelling and two people, and its end copies everything but them.
func TestReceivers(t *testing.T) {
	hot := Receiver{ID: "r1", Account: pool, Network: "ERC20", Location: "0xAB", Asset: "USDT", Vault: "HOT", Pool: "wallet:vault", RequestedBy: "ops-1", ApprovedBy: "ops-2", Reference: "c1"}
	stored := hot
	stored.Location = "0xab"
	end := Receiver{ID: "r2", Ends: "r1", RequestedBy: "ops-3", ApprovedBy: "ops-4", Reference: "c2"}
	ended := stored
	ended.ID, ended.Ends, ended.RequestedBy, ended.ApprovedBy, ended.Reference = "r2", "r1", "ops-3", "ops-4", "c2"
	same := hot
	same.ApprovedBy = same.RequestedBy
	other := hot
	other.Pool = "wallet:cold"
	register := func(r Receiver) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.RegisterReceiver(t.Context(), r) }
	}
	finish := func(s *Reviews[*desk]) (bool, error) { return s.EndReceiver(t.Context(), end) }
	for name, c := range map[string]struct {
		known  []Receiver
		run    func(*Reviews[*desk]) (bool, error)
		id     string
		left   Receiver
		replay bool
		want   error
	}{
		"registered":     {run: register(hot), id: "r1", left: stored},
		"again":          {known: []Receiver{stored}, run: register(hot), id: "r1", left: stored, replay: true},
		"number is used": {known: []Receiver{stored}, run: register(other), id: "r1", left: stored, want: ErrRequest},
		"one person":     {run: register(same), id: "r1", want: ErrSamePerson},
		"ended":          {known: []Receiver{stored}, run: finish, id: "r2", left: ended},
		"ended again":    {known: []Receiver{stored, ended}, run: finish, id: "r2", left: ended, replay: true},
		"end of nothing": {run: finish, id: "r2", want: ErrNoReceiver},
	} {
		t.Run(name, func(t *testing.T) {
			build := func() *desk {
				d := newDesk()
				d.receiver = map[string]Receiver{}
				for _, r := range c.known {
					d.receiver[r.ID] = r
				}
				return d
			}
			d := build()
			replay, err := c.run(reviews(t, d))
			if !errors.Is(err, c.want) || (c.want == nil) != (err == nil) || replay != c.replay || d.receiver[c.id] != c.left {
				t.Fatal(replay, err, d.receiver)
			}
			if c.want == nil {
				broken(t, build, func(d *desk) error { _, err := c.run(reviews(t, d)); return err })
			}
		})
	}
}

// What two people have approved happens once, on the facts that they have seen, and
// everything of it or nothing.
func TestExecute(t *testing.T) {
	six, _ := amount.Parse("6", 6)
	eve := func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Eve") }
	// The report has facts of its own: it is final and its screening is clear.
	approve := func(d *desk, choice string) *desk {
		d.ruling = Ruling{Status: CaseApproved, Due: true, Basis: "facts", Digest: digest("facts"), Attempts: 1, Now: Round{Decision: Decision{Choice: choice}}, Final: &Confirmed{Policy: 0}}
		d.deposit = Deposit{ID: "D1", Status: Confirming, Asset: "USD", Account: "w1", Active: true, Payer: ports.NewSecret("Eve"), Holder: ports.NewSecret("eve")}
		transfer, screening := inbox.Subjects("cobo", wire().ID.Key())
		d.facts["case-7-"+transfer] = inbox.Fact{Subject: "case-7-" + transfer, Stage: inbox.Final}
		d.facts["case-7-"+screening] = inbox.Fact{Subject: "case-7-" + screening, Stage: inbox.Final, Outcome: string(ports.RiskClear)}
		return d
	}
	about := func(kind, choice string) func() *desk {
		return func() *desk {
			d := approve(newDesk(), choice)
			d.kase = Case{Account: pool, Kind: kind, Subject: "transfer:cobo:t1", Transfer: "t1", Evidence: evidence(kind, "cobo", wire(), wire().ID)}
			return d
		}
	}
	const guard, asks = "guard transfer/", "ask cobo SIMULATED 0s"
	start := []string{guard, "locked"}
	for name, c := range map[string]struct {
		at   func() *desk
		want []string
	}{
		"payer adopted": {func() *desk { return approve(contradicted(Confirming, eve), adopt) },
			[]string{"adopted 7", "closed", "KYT_PENDING 0/0/v0", "AVAILABLE PASSED MATCHED booked"}},
		"amount adopted": {func() *desk {
			return approve(contradicted(Confirming, func(x *ports.Transfer) { x.Amount = six }), adopt)
		}, []string{"adopted 7", "CONFIRMING REPORT_ADOPTED of 6", "closed", "KYT_PENDING 0/0/v0", "AVAILABLE PASSED MATCHED booked"}},
		"not final yet": {func() *desk {
			d := approve(contradicted(Confirming, eve), adopt)
			clear(d.facts)
			d.ruling.Final = nil
			return d
		}, []string{"adopted 7", "closed", asks}},
		"kept, still waiting":    {about(transferDivergent, keep), []string{"closed", asks}},
		"kept, nothing to do":    {func() *desk { d := about(screeningDiffers, keep)(); d.deposit.Status = Available; return d }, []string{"closed"}},
		"kept without a deposit": {func() *desk { d := about(screeningDiffers, keep)(); d.deposit = Deposit{}; return d }, []string{"closed"}},
		"risk confirmed": {func() *desk {
			d := about(screeningDiffers, confirmRisk)()
			d.deposit.Status, d.deposit.Reasons, d.deposit.RiskConfirmed = Hold, []string{riskOpen}, true
			_, screening := inbox.Subjects("cobo", wire().ID.Key())
			d.facts[screening] = inbox.Fact{Subject: screening, Stage: inbox.Final, Outcome: string(ports.RiskClear)}
			return d
		}, []string{"closed", "COMPLIANCE_HOLD FINDINGS_ADDED HIGH_RISK", "COMPLIANCE_HOLD FINDINGS_ADDED MATCHED", "COMPLIANCE_HOLD FINDINGS_ADDED KYT_CONFLICT+HIGH_RISK"}},
		"looked at again": {about(fakeToken, recheck), []string{"closed", asks}},
		"dismissed":       {about(fakeToken, dismiss), []string{"closed"}},
		"facts have changed": {func() *desk { d := about(transferDivergent, keep)(); d.ruling.Basis = "news"; return d },
			[]string{"returned wallet-funds FACTS_CHANGED", "TOLD CASE_RETURNED TRANSFER_DIVERGENT/transfer"}},
		"done already":  {func() *desk { d := about(fakeToken, recheck)(); d.ruling.Status = CaseClosed; return d }, nil},
		"only proposed": {func() *desk { d := about(fakeToken, recheck)(); d.ruling.Status = CaseProposed; return d }, nil},
		"not due":       {func() *desk { d := about(fakeToken, recheck)(); d.ruling.Due = false; return d }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := c.at()
			if err := serve(t, d).Execute(t.Context(), 7); err != nil || !d.again || !slices.Equal(d.did, append(slices.Clone(start), c.want...)) {
				t.Fatalf("%v\n got %q\nwant %q", err, d.did, c.want)
			}
			if name == "payer adopted" && (d.next.Payer.Reveal() != "EVE" || d.was != `{"amount":"5","counterparty":"ada example"}`) {
				t.Fatal("replaced", d.next.Payer.Reveal(), d.was)
			}
			broken(t, c.at, func(d *desk) error { return serve(t, d).Execute(t.Context(), 7) })
		})
	}
	// Somebody has named the line that nobody could read.
	d := approve(newDesk(), recheck)
	d.kase, d.ruling.Now.Movement = Case{Account: pool, Kind: badLine, Subject: "line:cobo:pool", Evidence: ports.NewSecret("?")}, wire().ID
	if err := serve(t, d).Execute(t.Context(), 7); err != nil || !slices.Equal(d.did, []string{"guard line:cobo", "locked", "closed", asks}) {
		t.Fatal(err, d.did)
	}
	// After an error it waits, longer each time, and after the time limit somebody hears of it.
	for _, late := range []bool{false, true} {
		d = about(fakeToken, recheck)()
		d.ruling.Overdue, d.breaks = late, 4 // The end of the case.
		want := []string{guard, "locked", guard, "locked", "postponed 2m0s"}
		if late {
			want = append(want, "TOLD CASE_OVERDUE FAKE_TOKEN/transfer")
		}
		if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, errDown) || !slices.Equal(d.did, want) || d.again {
			t.Fatal(err, d.did)
		}
	}
	// A decision that does not fit the record any more is an error as well.
	d = approve(contradicted(Available, eve), adopt)
	if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, ErrRefused) || !slices.Contains(d.did, "postponed 2m0s") || slices.Contains(d.did, "closed") {
		t.Fatal(err, d.did)
	}
}
