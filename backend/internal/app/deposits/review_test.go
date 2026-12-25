package deposits

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func (d *desk) Case(_ context.Context, id int64) (Case, error) {
	if d.sealed || id == d.lost {
		closed := d.kase
		closed.Evidence = ports.Secret{}
		return closed, ErrSealed
	}
	return d.kase, d.call("")
}

func (d *desk) Ruling(context.Context, int64) (Ruling, error) {
	at := d.ruling
	at.Environment = d.kase.Environment
	return at, d.call("locked")
}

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

func (d *desk) Recall(_ context.Context, _ int64, request, by, reason string) error {
	return d.call("recalled %s %s %s", by, request, reason)
}

func (d *desk) Enter(_ context.Context, r Registration) (bool, error) {
	_, known := d.entered[r.Request]
	if !known {
		d.entered[r.Request] = r
	}
	return !known, d.call("")
}

func (d *desk) Registration(_ context.Context, request, content string) (Registration, bool, error) {
	r, ok := d.entered[request]
	if err := d.call(""); err != nil {
		return r, false, err
	}
	if !ok {
		return r, false, ErrNoProposal
	}
	return r, r.Content == content, nil
}

func (d *desk) Decide(_ context.Context, request string, to CaseStatus, by, number, reason string) error {
	return d.call("%s %s %s %s %s", request, to, by, number, reason)
}

func (d *desk) Apply(_ context.Context, r Registration) error { return d.call("applied %s", r.Kind) }

func (d *desk) Receiver(_ context.Context, id string) (Receiver, error) {
	return d.receiver, d.call("")
}

func (d *desk) Unmatched(context.Context, string) ([]string, error) { return d.unmatched, d.call("") }

// contradicted is a case about a report that differs from the record in what change does.
func contradicted(status Status, change func(*ports.Transfer)) *desk {
	d := newDesk()
	known := changed(wire(), func(x *ports.Transfer) { x.Destination = "acct" })
	d.record = Record{Transfer: known, Deposit: "D1", Status: status, Final: true}
	d.kase = Case{Account: pool, Kind: transferDivergent, Subject: "transfer:cobo:t1", Transfer: known.ID.Key(), Source: inbox.Source{Channel: inbox.Query, Reference: "7:1"},
		Evidence: evidence(transferDivergent, "cobo", changed(known, change), known.ID)}
	return d
}

func reviews(t *testing.T, d *desk) *Reviews[*desk] {
	t.Helper()
	s, err := NewReviews[*desk](d, "SIMULATED", func(_ context.Context, i inbox.Incident) {
		d.did = append(d.did, "TOLD "+string(i.Kind)+" "+i.Subject+" "+string(i.Source.Channel)+" "+i.Source.Reference)
	}, time.Hour)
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
	alarm := func(context.Context, inbox.Incident) {}
	for n, c := range []struct {
		store Store[*desk]
		env   string
		alarm inbox.Alarm
		term  time.Duration
	}{{nil, "SIMULATED", alarm, time.Hour}, {newDesk(), "", alarm, time.Hour}, {newDesk(), "SIMULATED", nil, time.Hour}, {newDesk(), "SIMULATED", alarm, 0}} {
		if s, err := NewReviews[*desk](c.store, c.env, c.alarm, c.term); s != nil || !errors.Is(err, ErrUnconfigured) {
			t.Error(n, err)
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
	// What was withheld may be replaced as long as no customer has a deposit for it.
	d := contradicted("", func(x *ports.Transfer) { more(x); x.Deducted = six })
	d.record.Deposit = ""
	if got, err := d.kase.replacement(d.record); err != nil || got.Amount.String() != "6" || got.Deducted.String() != "6" || got.Was.Reveal() != `{"amount":"5","counterparty":"ada example","deducted":"0"}` {
		t.Error(got.Amount, got.Deducted, got.Was.Reveal(), err)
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
		d.ruling.Status, d.ruling.Now, d.ruling.Digest = CaseProposed, Round{Decision: p}, digest(d.ruling.facts())
		return d
	}
	approved := func() *desk {
		d := proposed()
		d.ruling.Status, d.ruling.Now.Approval, d.ruling.Now.ApprovedBy = CaseApproved, "a1", "ops-2"
		return d
	}
	failed := func() *desk { d := approved(); d.ruling.Attempts = 1; return d }
	recalled := func() *desk {
		d := failed()
		d.ruling.Now.Recall, d.ruling.Now.RecalledBy, d.ruling.Now.RecallReason = "c1", "ops-3", "hopeless"
		return d
	}
	taken := func() *desk {
		d := recalled()
		d.ruling.Before, d.ruling.Now, d.ruling.Status = []Round{d.ruling.Now}, Round{}, CaseOpen
		d.ruling.Before[0].ReturnedBy, d.ruling.Before[0].Reason = "ops-4", "hopeless"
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
	recall := func(proposal, request, by, reason string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Recall(t.Context(), 7, proposal, request, by, reason) }
	}
	takeBack := func(request, by string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.TakeBack(t.Context(), 7, request, by) }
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
		"called risky since": {at: func() *desk {
			d := proposed()
			d.ruling.Reports = []Reported{{Case: 7, Risk: ports.RiskHigh}}
			return d
		},
			run: approve("p1", "a1", "ops-2"), want: ErrChanged},
		"nobody": {at: proposed, run: approve("p1", "a1", ""), want: inbox.ErrInvalid},

		"rejected":          {at: proposed, run: reject("p1", "ops-1", "a mistake"), did: "returned ops-1 a mistake"},
		"rejected again":    {at: returned, run: reject("p1", "ops-3", "not enough"), replay: true},
		"rejected too late": {at: approved, run: reject("p1", "ops-2", "no"), want: ErrDecided},
		"reject another":    {at: proposed, run: reject("p2", "ops-2", "no"), want: ErrDecided},

		"kept before it is final": {at: func() *desk { d := open(); d.record.Final = false; return d }, run: propose(with(func(d *Decision) { d.Choice = keep })), want: ErrRefused},
		"other environment":       {at: func() *desk { d := open(); d.kase.Environment = "production"; return d }, run: propose(p), want: inbox.ErrInvalid},

		"recalled":                {at: failed, run: recall("p1", "c1", "ops-3", "hopeless"), did: "recalled ops-3 c1 hopeless"},
		"recalled again":          {at: recalled, run: recall("p1", "c1", "ops-3", "hopeless"), replay: true},
		"recalled again, late":    {at: taken, run: recall("p1", "c1", "ops-3", "hopeless"), replay: true},
		"recall of another":       {at: recalled, run: recall("p1", "c1", "ops-3", "no use"), want: ErrRequest},
		"second recall":           {at: recalled, run: recall("p1", "c2", "ops-3", "hopeless"), want: ErrDecided},
		"recall without a cause":  {at: approved, run: recall("p1", "c1", "ops-3", "hopeless"), want: ErrRefused},
		"recall, not approved":    {at: proposed, run: recall("p1", "c1", "ops-3", "hopeless"), want: ErrDecided},
		"recall, other proposal":  {at: failed, run: recall("p2", "c1", "ops-3", "hopeless"), want: ErrDecided},
		"taken back":              {at: recalled, run: takeBack("c1", "ops-4"), did: "returned ops-4 hopeless"},
		"taken back again":        {at: taken, run: takeBack("c1", "ops-4"), replay: true},
		"taken back by the same":  {at: recalled, run: takeBack("c1", "ops-3"), want: ErrSamePerson},
		"taken back, not asked":   {at: failed, run: takeBack("c1", "ops-4"), want: ErrDecided},
		"taken back, done by now": {at: func() *desk { d := recalled(); d.ruling.Status = CaseClosed; return d }, run: takeBack("c1", "ops-4"), want: ErrDecided},
	} {
		t.Run(name, func(t *testing.T) {
			d := c.at()
			// What is taken back never has to be read.
			d.sealed = strings.Contains(name, "reject") || strings.Contains(name, "recall") || strings.Contains(name, "taken back")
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
	if _, err := reviews(t, d).Propose(t.Context(), 7, p); err != nil || !slices.Equal(d.ruling.Digest, digest("facts[]")) || !d.again {
		t.Fatal("bound to other facts", err)
	}
	d.ruling.Reports = []Reported{{Risk: ports.RiskClear}, {Case: 7, Final: true, Risk: ports.RiskHigh}}
	if c, at, err := reviews(t, d).Look(t.Context(), 7); err != nil || c.Evidence != d.kase.Evidence || !slices.Equal(at.Reports, d.ruling.Reports) {
		t.Fatal("somebody decides without the reports", at.Reports, err)
	}
	d.sealed, d.did = true, nil
	if _, _, err := reviews(t, d).Look(t.Context(), 7); !errors.Is(err, ErrSealed) {
		t.Fatal(err)
	}
	if _, err := reviews(t, d).Propose(t.Context(), 7, with(func(d *Decision) { d.Request = "p9" })); !errors.Is(err, ErrSealed) {
		t.Fatal("proposed without the evidence", err)
	}
	d = proposed()
	d.sealed = true
	if _, err := reviews(t, d).Approve(t.Context(), 7, "p1", "a1", "ops-2"); !errors.Is(err, ErrSealed) || !slices.Equal(d.did, []string{"locked"}) {
		t.Fatal("approved without the evidence", err)
	}
}

// One person proposes what we have, in the words of the table, and another one admits it.
func TestRegistry(t *testing.T) {
	five, _ := amount.Parse("5", 6)
	hot := Receiver{Account: pool, Network: "ERC20", Location: "0xAB", Asset: "USDT", Vault: "HOT", Pool: "wallet:vault", Reference: "c1"}
	bank := Receiver{Account: pool, Location: "va-1", Asset: "USD", Vault: "BANK", Pool: "wallet:bank", Reference: "c1"}
	account := func(s *Reviews[*desk]) (bool, error) { return s.ProposeAccount(t.Context(), "r1", "ops-1", "c1", pool) }
	for name, c := range map[string]struct {
		run           func(*Reviews[*desk]) (bool, error)
		kind, content string
	}{
		"account": {account, "channel_accounts", `{"environment":"SIMULATED","provider":"cobo","provider_account":"pool","reference":"c1"}`},
		"place": {func(s *Reviews[*desk]) (bool, error) { return s.ProposeReceiver(t.Context(), "r1", "ops-1", hot) }, "channel_own_receivers",
			`{"asset":"USDT","environment":"SIMULATED","location":"0xab","network":"ERC20","pool_key":"wallet:vault","provider":"cobo","provider_account":"pool","receiver_id":"r1","reference":"c1","vault":"HOT"}`},
		"bank account": {func(s *Reviews[*desk]) (bool, error) { return s.ProposeReceiver(t.Context(), "r1", "ops-1", bank) }, "channel_own_receivers",
			`{"asset":"USD","environment":"SIMULATED","location":"va-1","pool_key":"wallet:bank","provider":"cobo","provider_account":"pool","receiver_id":"r1","reference":"c1","vault":"BANK"}`},
		"end": {func(s *Reviews[*desk]) (bool, error) { return s.ProposeEnd(t.Context(), "r1", "ops-1", "r0", "c2") }, "channel_own_receivers",
			`{"asset":"USDT","ended_receiver_id":"r0","environment":"SIMULATED","location":"0xab","network":"ERC20","pool_key":"wallet:vault","provider":"cobo","provider_account":"pool","receiver_id":"r1","reference":"c2","vault":"HOT"}`},
		"policy": {func(s *Reviews[*desk]) (bool, error) {
			return s.ProposePolicy(t.Context(), "r1", "ops-1", DepositPolicy{Network: "ERC20", Version: 2, Finality: "PROVIDER_AND_COUNT", Confirmations: 12, Minimum: five, RecheckHours: 24})
		}, "wallet_deposit_policies", `{"confirmations":12,"finality":"PROVIDER_AND_COUNT","minimum":5,"network":"ERC20","recheck_hours":24,"version":2}`},
	} {
		t.Run(name, func(t *testing.T) {
			known := Registration{Request: "r1", By: "ops-1", Kind: c.kind, Content: c.content, Status: CaseProposed}
			build := func(entered ...Registration) func() *desk {
				return func() *desk {
					d := newDesk()
					d.receiver, d.entered = hot, map[string]Registration{}
					for _, r := range entered {
						d.entered[r.Request] = r
					}
					return d
				}
			}
			d := build()()
			if replay, err := c.run(reviews(t, d)); replay || err != nil || d.entered["r1"] != known {
				t.Fatal(replay, err, d.entered)
			}
			broken(t, build(), func(d *desk) error { _, err := c.run(reviews(t, d)); return err })
			// The same number means the same thing, however far that has come.
			done := known
			done.Status, done.DecidedBy, done.Decision = CaseApproved, "ops-2", "a1"
			if replay, err := c.run(reviews(t, build(done)())); !replay || err != nil {
				t.Fatal("again", err)
			}
			broken(t, build(done), func(d *desk) error { _, err := c.run(reviews(t, d)); return err })
			for _, change := range []func(*Registration){func(r *Registration) { r.By = "ops-2" }, func(r *Registration) { r.Kind = "other" }, func(r *Registration) { r.Content = "{}" }} {
				other := known
				change(&other)
				if replay, err := c.run(reviews(t, build(other)())); replay || !errors.Is(err, ErrRequest) {
					t.Fatal("the number of another", replay, err)
				}
			}
		})
	}
	d := newDesk()
	d.entered = map[string]Registration{}
	s := reviews(t, d)
	far := pool
	far.Environment = "production"
	for _, err := range []error{
		func() error { _, err := s.ProposeAccount(t.Context(), "r1", "ops-1", "c1", far); return err }(),
		func() error { _, err := s.ProposeAccount(t.Context(), "", "ops-1", "c1", pool); return err }(),
		func() error { _, err := s.ProposeAccount(t.Context(), "r1", "", "c1", pool); return err }(),
		func() error { _, err := s.Admit(t.Context(), "", "a1", "ops-2"); return err }(),
		func() error { _, err := s.Admit(t.Context(), "r1", "", "ops-2"); return err }(),
		func() error { _, err := s.Decline(t.Context(), "r1", "a1", "", "no"); return err }(),
	} {
		if !errors.Is(err, inbox.ErrInvalid) || d.calls != 0 {
			t.Fatal(err, d.calls)
		}
	}
}

// What no table could ever take is refused before a second person has to look at it.
func TestRegistryRefused(t *testing.T) {
	one, _ := amount.Parse("1", 6)
	fine, _ := amount.Parse("0.0000001", 18)
	place := Receiver{Account: pool, Network: "TRC20", Location: "T1", Asset: "USDT", Vault: "HOT", Pool: "wallet:vault", Reference: "c1"}
	bank := Receiver{Account: pool, Location: "main-1", Asset: "USD", Vault: "BANK", Pool: "wallet:bank", Reference: "c1"}
	policy := DepositPolicy{Network: "TRC20", Version: 1, Finality: "PROVIDER", Minimum: one, RecheckHours: 1}
	counted := policy
	counted.Finality, counted.Confirmations, counted.RecheckHours, counted.Minimum = "PROVIDER_AND_COUNT", math.MaxInt32, 8760, amount.Decimal{}
	try := func(run func(*Reviews[*desk]) (bool, error)) error {
		d := newDesk()
		d.entered, d.receiver = map[string]Registration{}, place
		_, err := run(reviews(t, d))
		if err != nil && len(d.entered) != 0 {
			t.Error("written down", d.entered)
		}
		return err
	}
	receiver := func(r Receiver) error {
		return try(func(s *Reviews[*desk]) (bool, error) { return s.ProposeReceiver(t.Context(), "r1", "ops-1", r) })
	}
	rule := func(p DepositPolicy) error {
		return try(func(s *Reviews[*desk]) (bool, error) { return s.ProposePolicy(t.Context(), "r1", "ops-1", p) })
	}
	account := func(reference string, at Account) error {
		return try(func(s *Reviews[*desk]) (bool, error) {
			return s.ProposeAccount(t.Context(), "r1", "ops-1", reference, at)
		})
	}
	change := func(r Receiver, do func(*Receiver)) error { do(&r); return receiver(r) }
	vary := func(p DepositPolicy, do func(*DepositPolicy)) error { do(&p); return rule(p) }
	coin := func(asset, vault string) func(*Receiver) {
		return func(r *Receiver) { r.Asset, r.Vault = asset, vault }
	}
	for _, err := range []error{receiver(place), receiver(bank), change(place, coin("TRX", "GAS")), change(place, coin("USDT", "COLD")), rule(policy), rule(counted), account("c1", pool)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, err := range map[string]error{
		"asset of another chain": change(place, coin("ETH", "HOT")),
		"dollars on a chain":     change(place, coin("USD", "HOT")),
		"bank on a chain":        change(place, coin("USDT", "BANK")),
		"unknown vault":          change(place, coin("USDT", "WARM")),
		"unknown network":        change(place, func(r *Receiver) { r.Network = "BTC" }),
		"wire network":           change(bank, func(r *Receiver) { r.Network = "USD_ABA" }),
		"token at a bank":        change(bank, coin("USDT", "BANK")),
		"hot bank":               change(bank, coin("USD", "HOT")),
		"spaces":                 change(bank, func(r *Receiver) { r.Location = "main 1" }),
		"no place":               change(place, func(r *Receiver) { r.Location = "" }),
		"no pool":                change(place, func(r *Receiver) { r.Pool = "" }),
		"no letter":              change(place, func(r *Receiver) { r.Reference = "" }),
		"no provider":            change(place, func(r *Receiver) { r.Provider = "" }),
		"no number":              change(place, func(r *Receiver) { r.Number = "" }),
		"end without a letter":   try(func(s *Reviews[*desk]) (bool, error) { return s.ProposeEnd(t.Context(), "r1", "ops-1", "r0", "") }),
		"network of a wire":      vary(policy, func(p *DepositPolicy) { p.Network = "USD_ABA" }),
		"no version":             vary(policy, func(p *DepositPolicy) { p.Version = 0 }),
		"unknown rule":           vary(policy, func(p *DepositPolicy) { p.Finality = "SOON" }),
		"count without the rule": vary(policy, func(p *DepositPolicy) { p.Confirmations = 1 }),
		"rule without a count":   vary(counted, func(p *DepositPolicy) { p.Confirmations = 0 }),
		"too many":               vary(counted, func(p *DepositPolicy) { p.Confirmations++ }),
		"not looked at again":    vary(policy, func(p *DepositPolicy) { p.RecheckHours = 0 }),
		"looked at for ever":     vary(policy, func(p *DepositPolicy) { p.RecheckHours = 8761 }),
		"too fine":               vary(policy, func(p *DepositPolicy) { p.Minimum = fine }),
		"account without a name": account("c1", Account{"cobo", "SIMULATED", "the pool"}),
		"nobody's account":       account("c1", Account{"", "SIMULATED", "pool"}),
		"account, no letter":     account("", pool),
	} {
		if !errors.Is(err, inbox.ErrInvalid) {
			t.Error(name, err)
		}
	}
}

// A proposal is decided once, by somebody else, and money that waits at a new place of
// ours is no longer waiting for nobody.
func TestRegistryDecisions(t *testing.T) {
	proposal := Registration{Request: "r1", By: "ops-1", Kind: receivers, Content: "{}", Status: CaseProposed}
	with := func(change func(*Registration)) Registration { r := proposal; change(&r); return r }
	approved := with(func(r *Registration) { r.Status, r.DecidedBy, r.Decision = CaseApproved, "ops-2", "a1" })
	declined := with(func(r *Registration) {
		r.Status, r.DecidedBy, r.Decision, r.Reason = ProposalReturned, "ops-2", "a1", "no"
	})
	admit := func(request, by string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Admit(t.Context(), "r1", request, by) }
	}
	decline := func(by, reason string) func(*Reviews[*desk]) (bool, error) {
		return func(s *Reviews[*desk]) (bool, error) { return s.Decline(t.Context(), "r1", "a1", by, reason) }
	}
	const subject = "transfer:cobo:t1"
	found := []string{"r1 APPROVED ops-2 a1", "applied channel_own_receivers", "case OWN_PLACE_UNMATCHED transfer"}
	for name, c := range map[string]struct {
		known     Registration
		unmatched []string
		filed     bool
		run       func(*Reviews[*desk]) (bool, error)
		did       []string
		replay    bool
		want      error
	}{
		"admitted":               {known: proposal, run: admit("a1", "ops-2"), did: found[:2]},
		"money waits there":      {known: proposal, unmatched: []string{"t1"}, run: admit("a1", "ops-2"), did: append(slices.Clone(found), "TOLD CASE_OPENED OWN_PLACE_UNMATCHED/"+subject+" OPERATOR a1")},
		"and is known":           {known: proposal, unmatched: []string{"t1"}, filed: true, run: admit("a1", "ops-2"), did: found},
		"an account":             {known: with(func(r *Registration) { r.Kind = accounts }), unmatched: []string{"t1"}, run: admit("a1", "ops-2"), did: []string{found[0], "applied channel_accounts"}},
		"admitted again":         {known: approved, run: admit("a1", "ops-2"), replay: true},
		"number of another":      {known: approved, run: admit("a1", "ops-3"), want: ErrRequest},
		"too late":               {known: approved, run: admit("a2", "ops-2"), want: ErrDecided},
		"one person":             {known: proposal, run: admit("a1", "ops-1"), want: ErrSamePerson},
		"nothing there":          {run: admit("a1", "ops-2"), want: ErrNoProposal},
		"declined":               {known: proposal, run: decline("ops-1", "a mistake"), did: []string{"r1 RETURNED ops-1 a1 a mistake"}},
		"declined again":         {known: declined, run: decline("ops-2", "no"), replay: true},
		"declined for no reason": {known: declined, run: decline("ops-2", "a mistake"), want: ErrRequest},
		"declined, not granted":  {known: declined, run: admit("a1", "ops-2"), want: ErrRequest},
	} {
		t.Run(name, func(t *testing.T) {
			build := func() *desk {
				d := newDesk()
				d.filed, d.unmatched, d.record, d.entered = c.filed, c.unmatched, Record{Transfer: wire()}, map[string]Registration{}
				d.receiver = Receiver{Account: pool}
				if c.known.Request != "" {
					d.entered["r1"] = c.known
				}
				return d
			}
			d := build()
			replay, err := c.run(reviews(t, d))
			if !errors.Is(err, c.want) || (c.want == nil) != (err == nil) || replay != c.replay || !slices.Equal(d.did, c.did) {
				t.Fatalf("%v %v %q", replay, err, d.did)
			}
			for _, filed := range d.cases {
				if filed.Account != pool || filed.Transfer != "t1" || filed.Subject != subject || filed.Source != (inbox.Source{Channel: inbox.Operator, Reference: "a1"}) {
					t.Fatal("filed", filed.Account, filed.Transfer, filed.Subject, filed.Source)
				}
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
		d.ruling = Ruling{Status: CaseApproved, Due: true, Kind: "SOME", Subject: "case", Basis: "facts", Digest: digest("facts[]"), Attempts: 1, Now: Round{Decision: Decision{Choice: choice}}, Final: &Confirmed{Policy: 0}}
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
		"amount without a deposit": {func() *desk {
			d := approve(contradicted(Confirming, func(x *ports.Transfer) { x.Amount = six }), adopt)
			d.record.Deposit, d.record.Status, d.deposit = "", "", Deposit{}
			return d
		}, []string{"adopted 7", "closed"}},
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
		"kept, and called risky": {func() *desk {
			d := about(transferDivergent, keep)()
			d.deposit.Status, d.deposit.RiskReported = Hold, true
			d.deposit.Reasons, d.deposit.Risk, d.deposit.Name = []string{reportsOpen}, Passed, Matched
			_, screening := inbox.Subjects("cobo", wire().ID.Key())
			d.facts[screening] = inbox.Fact{Subject: screening, Stage: inbox.Final, Outcome: string(ports.RiskClear)}
			return d
		}, []string{"closed", "COMPLIANCE_HOLD FINDINGS_ADDED TRANSFER_CONFLICT+HIGH_RISK"}},
		"looked at again":            {about(fakeToken, recheck), []string{"closed", asks + " once for [7]"}},
		"looked at again, our books": {func() *desk { d := about(rebooked, recheck)(); d.listing.Listed = true; return d }, []string{"closed", asks + " for [7]"}},
		"dismissed":                  {about(fakeToken, dismiss), []string{"closed"}},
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
	if err := serve(t, d).Execute(t.Context(), 7); err != nil || !slices.Equal(d.did, []string{"guard line:cobo", "locked", "closed", asks + " once for [7]"}) {
		t.Fatal(err, d.did)
	}
	// After an error it waits, longer each time, and after the time limit somebody hears of
	// it. What does not open waits as well.
	for name, c := range map[string]struct {
		overdue, sealed bool
		want            []string
	}{
		"failed":     {want: []string{guard, "locked", "locked", "postponed 2m0s"}},
		"overdue":    {overdue: true, want: []string{guard, "locked", "locked", "postponed 2m0s", "TOLD CASE_OVERDUE SOME/case"}},
		"unreadable": {overdue: true, sealed: true, want: []string{"locked", "postponed 2m0s", "TOLD CASE_UNREADABLE SOME/case", "TOLD CASE_OVERDUE SOME/case"}},
	} {
		d, want := about(fakeToken, recheck)(), errDown
		d.ruling.Overdue, d.sealed, d.breaks = c.overdue, c.sealed, 4 // The end of the case.
		if c.sealed {
			d.breaks, want = 0, ErrSealed
		}
		if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, want) || !slices.Equal(d.did, c.want) || d.again {
			t.Fatal(name, err, d.did)
		}
	}
	// Somebody else has finished it in the meantime, or not even that can be found out.
	for _, both := range []bool{false, true} {
		d := about(fakeToken, recheck)()
		d.sealed, d.ruling.Status = true, CaseClosed
		if both {
			d.breaks = 1
		}
		if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, ErrSealed) || errors.Is(err, errDown) != both || !slices.Equal(d.did, []string{"locked"}[:min(len(d.did), 1)]) {
			t.Fatal(err, d.did)
		}
	}
	d = about(fakeToken, recheck)()
	d.kase.Environment = "production"
	if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, inbox.ErrInvalid) || !slices.Equal(d.did, []string{"locked"}) {
		t.Fatal("a case of another environment has failed here", err, d.did)
	}
	// A decision that does not fit the record any more is an error as well.
	d = approve(contradicted(Available, eve), adopt)
	if err := serve(t, d).Execute(t.Context(), 7); !errors.Is(err, ErrRefused) || !slices.Contains(d.did, "postponed 2m0s") || slices.Contains(d.did, "closed") {
		t.Fatal(err, d.did)
	}
}
