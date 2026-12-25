package deposits

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var errDown = errors.New("the database is down")

// desk is one transaction in memory. It writes down what it is told to do. The call
// with the number of breaks fails.
type desk struct {
	facts         map[string]inbox.Fact
	listing       Listing
	place         Place
	policy        Policy
	deposit       Deposit
	filed         bool // The report has a case already.
	did           []string
	cases         []Case
	again         bool
	calls, breaks int
	// What the tests of the decisions need.
	kase      Case
	ruling    Ruling
	record    Record
	next      Replacement
	was       string
	sealed    bool // The evidence does not open.
	waiting   []Case
	entered   map[string]Registration
	receiver  Receiver
	unmatched []string
}

func (d *desk) call(format string, args ...any) error {
	if d.calls++; d.calls == d.breaks {
		return errDown
	}
	if format != "" {
		d.did = append(d.did, strings.TrimSpace(fmt.Sprintf(format, args...)))
	}
	return nil
}

func (d *desk) Within(ctx context.Context, again bool, do func(context.Context, *desk) error) error {
	d.again = again
	return do(ctx, d)
}

func (d *desk) Fact(_ context.Context, subject string) (inbox.Fact, error) {
	return d.facts[subject], d.call("")
}

func (d *desk) SetFact(_ context.Context, f inbox.Fact) error {
	d.facts[f.Subject] = f
	return d.call("")
}

func (d *desk) Guard(_ context.Context, name string) error { return d.call("guard %.9s", name) }

func (d *desk) Trigger(context.Context, inbox.Lookup, int) (bool, error) {
	return false, errors.New("this is no message")
}

func (d *desk) Listing(context.Context, string, ports.TransferID) (Listing, error) {
	return d.listing, d.call("")
}

func (d *desk) Place(_ context.Context, _ string, _ ports.TransferID, destination string) (Place, error) {
	return d.place, d.call("place %s", destination)
}

func (d *desk) Policy(context.Context, string) (Policy, error) { return d.policy, d.call("") }

func (d *desk) List(_ context.Context, provider, receiver string, from inbox.Source, t ports.Transfer) error {
	return d.call("list %s %s@%s %s %s", t.Kind, provider, receiver, from.Channel, from.Reference)
}

func (d *desk) Complete(_ context.Context, provider string, _ ports.Transfer) error {
	return d.call("complete %s", provider)
}

func (d *desk) Open(_ context.Context, _, account string, _ inbox.Source) error {
	d.deposit.ID, d.deposit.Status, d.deposit.Account = "D1", Observed, account
	return d.call("open %s", account)
}

func (d *desk) Deposit(context.Context, string) (Deposit, error) { return d.deposit, d.call("") }

func (d *desk) Step(_ context.Context, _ Deposit, s Step, _ inbox.Source) error {
	return d.call("%s", shown(s))
}

func shown(s Step) string {
	out := []string{string(s.To)}
	for _, part := range []string{s.Reason, s.Receiver, s.Risk, s.Name, strings.Join(s.Reasons, "+")} {
		if part != "" {
			out = append(out, part)
		}
	}
	if s.Confirmed != nil {
		out = append(out, fmt.Sprintf("%d/%d/v%d", s.Confirmed.Confirmations, s.Confirmed.Required, s.Confirmed.Policy))
	}
	if s.Amount.Sign() > 0 {
		out = append(out, "of "+s.Amount.String())
	}
	if s.Booked {
		out = append(out, "booked")
	}
	return strings.Join(out, " ")
}

func (d *desk) File(_ context.Context, c Case) (int64, bool, error) {
	kind, _, _ := strings.Cut(c.Subject, ":")
	d.cases = append(d.cases, c)
	return 7, !d.filed, d.call("case %s %s", c.Kind, kind)
}

func (d *desk) Ask(_ context.Context, about inbox.Lookup, wait time.Duration, cases ...int64) error {
	if about.Kind != ports.EventTransfer || about.Transfer.Key() != about.Reference {
		return errors.New("a wrong question")
	}
	once := ""
	if !about.Recorded {
		once = " once"
	}
	if cases != nil {
		once += fmt.Sprint(" for ", cases)
	}
	return d.call("ask %s %s %s%s", about.Provider, about.Environment, wait, once)
}

func (d *desk) Settle(_ context.Context, _ inbox.Question, end End) error {
	more := ""
	if end.Missed {
		more = " missed"
	}
	if end.Returned != nil {
		more += fmt.Sprint(" returned ", end.Returned)
	}
	return d.call("settle %s %s%s", end.Result, end.Wait, more)
}

func (d *desk) Waiting(context.Context, time.Duration, int) ([]Case, error) {
	return d.waiting, d.call("")
}

func newDesk() *desk {
	return &desk{facts: map[string]inbox.Fact{}, listing: Listing{Registered: true}, policy: Policy{Version: 2, Required: 3}, place: Place{Account: "w1"}, deposit: Deposit{Asset: "USDT", Active: true}}
}

const tether = "0xdac17f958d2ee523a2206206994597c13d831ec7"

var (
	pace = inbox.Retry{Limit: 2, First: time.Minute, Max: time.Hour, Lease: time.Minute}
	pool = Account{"cobo", "SIMULATED", "pool"}
)

func newSealer(t *testing.T) *inbox.Sealer {
	t.Helper()
	sealer, err := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret(strings.Repeat("ab", 32))})
	if err != nil {
		t.Fatal(err)
	}
	return sealer
}

// serve adds the alarms to what the desk has done. They have to come after all of it.
func serve(t *testing.T, d *desk) *Service[*desk] {
	t.Helper()
	s, err := New[*desk](d, "SIMULATED", newSealer(t), func(_ context.Context, i inbox.Incident) {
		about, _, _ := strings.Cut(i.Subject, ":")
		if i.Kind == Unclaimed {
			about = "it"
		}
		d.did = append(d.did, "TOLD "+string(i.Kind)+" "+about)
	}, pace, map[string]string{"ERC20": tether})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func coin() ports.Transfer {
	five, _ := amount.Parse("5", 6)
	return ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "pool", Asset: "USDT", Network: "ERC20", ExternalTxID: "AA"}, Kind: ports.Deposit, Status: ports.Booked, Amount: five,
		Destination: "0xAB", Contract: "0x" + strings.ToUpper(tether[2:]), Risk: ports.RiskClear, Confirmations: 3, At: time.Unix(1, 0)}
}

func wire() ports.Transfer {
	t := coin()
	t.ID.Asset, t.ID.Network, t.Contract, t.Confirmations, t.Counterparty = "USD", "USD_ABA", "", 0, ports.NewSecret("ada example")
	return t
}

func changed(t ports.Transfer, change func(*ports.Transfer)) ports.Transfer {
	change(&t)
	return t
}

func TestNew(t *testing.T) {
	alarm := func(context.Context, inbox.Incident) {}
	for name, build := range map[string]func() (*Service[*desk], error){
		"store": func() (*Service[*desk], error) { return New[*desk](nil, "SIMULATED", newSealer(t), alarm, pace, nil) },
		"pace": func() (*Service[*desk], error) {
			return New[*desk](newDesk(), "SIMULATED", newSealer(t), alarm, inbox.Retry{}, nil)
		},
		"environment": func() (*Service[*desk], error) { return New[*desk](newDesk(), "", newSealer(t), alarm, pace, nil) },
		"network": func() (*Service[*desk], error) {
			return New[*desk](newDesk(), "SIMULATED", newSealer(t), alarm, pace, map[string]string{"BTC": "x"})
		},
		"contract": func() (*Service[*desk], error) {
			return New[*desk](newDesk(), "SIMULATED", newSealer(t), alarm, pace, map[string]string{"SOL": ""})
		},
	} {
		if s, err := build(); s != nil || !errors.Is(err, ErrUnconfigured) {
			t.Error(name, err)
		}
	}
	if s, err := New[*desk](newDesk(), "SIMULATED", nil, alarm, pace, nil); s != nil || !errors.Is(err, inbox.ErrUnconfigured) {
		t.Error("no key for the facts", err)
	}
}

// Where the money goes that a statement lists, and what is written down about it.
func TestLine(t *testing.T) {
	const listed, looked, asks = "list DEPOSIT cobo@ STATEMENT p1", "place 0xAB", "ask cobo SIMULATED 1m0s"
	native := changed(coin(), func(x *ports.Transfer) { x.ID.Asset, x.Contract = "ETH", "" })
	few := func(x *ports.Transfer) { x.Confirmations = 2 }
	shut := changed(coin(), func(x *ports.Transfer) { x.ID.Network = "SOL" })
	hot := func(d *desk) { d.place = Place{Ours: true, Receiver: "hot"} }
	reversed := func(d *desk) {
		d.listing, d.deposit = Listing{Registered: true, Listed: true, Destination: true}, Deposit{ID: "D1", Status: Reversed}
	}
	fake := []string{"case FAKE_TOKEN transfer", "TOLD CASE_OPENED FAKE_TOKEN/transfer"}
	for name, c := range map[string]struct {
		x    ports.Transfer
		on   func(*desk)
		want []string // After the guard.
	}{
		"credited":              {x: coin(), want: []string{looked, listed, "open w1", "KYT_PENDING 3/3/v2", "AVAILABLE PASSED booked"}},
		"native":                {x: native, want: []string{looked, listed, "case NATIVE_TO_CUSTOMER transfer", "TOLD CASE_OPENED NATIVE_TO_CUSTOMER/transfer"}},
		"native at our place":   {x: native, on: hot, want: []string{looked, "list DEPOSIT cobo@hot STATEMENT p1", "TOLD PLATFORM_UNCLAIMED it"}},
		"native on its way":     {x: changed(native, few), want: []string{looked, asks}},
		"ours":                  {x: coin(), on: hot, want: []string{looked, "list DEPOSIT cobo@hot STATEMENT p1", "TOLD PLATFORM_UNCLAIMED it"}},
		"ours on its way":       {x: changed(coin(), few), on: hot, want: []string{looked, asks}},
		"ours without a pool":   {x: coin(), on: func(d *desk) { d.place = Place{Ours: true} }, want: []string{looked, "case UNREGISTERED_ASSET transfer", "TOLD CASE_OPENED UNREGISTERED_ASSET/transfer"}},
		"no contract":           {x: changed(coin(), func(x *ports.Transfer) { x.Contract = "" }), want: fake},
		"other contract":        {x: changed(coin(), func(x *ports.Transfer) { x.Contract = "0xbad" }), want: fake},
		"other label":           {x: changed(coin(), func(x *ports.Transfer) { x.ID.Asset = "TRX" }), want: fake},
		"known fake":            {x: changed(coin(), func(x *ports.Transfer) { x.Contract = "0xbad" }), on: func(d *desk) { d.filed = true }, want: fake[:1]},
		"chain is shut":         {x: shut, want: []string{asks, "TOLD TOKEN_CONTRACT_MISSING SOL"}},
		"asked already":         {x: shut, on: func(d *desk) { d.listing.Asked = true }, want: []string{"TOLD TOKEN_CONTRACT_MISSING SOL"}},
		"no policy":             {x: coin(), on: func(d *desk) { d.policy = Policy{} }, want: []string{looked, listed, "open w1", "CONFIRMING", asks, "TOLD DEPOSIT_POLICY_MISSING ERC20"}},
		"too few":               {x: changed(coin(), few), want: []string{looked, listed, "open w1", "CONFIRMING", asks}},
		"not final":             {x: changed(coin(), func(x *ports.Transfer) { x.Status, x.Confirmations = ports.Confirming, 9 }), want: []string{looked, listed, "open w1", "CONFIRMING", asks}},
		"not screened":          {x: changed(coin(), func(x *ports.Transfer) { x.Risk = ports.Unscreened }), want: []string{looked, listed, "open w1", "KYT_PENDING 3/3/v2", asks}},
		"payout":                {x: changed(coin(), func(x *ports.Transfer) { x.Kind, x.PayoutID, x.Confirmations = ports.Payout, "P1", 0 }), want: []string{"list PAYOUT cobo@ STATEMENT p1"}},
		"payout of nobody":      {x: changed(coin(), func(x *ports.Transfer) { x.Kind = ports.Payout }), want: []string{"list PAYOUT cobo@ STATEMENT p1", "TOLD PLATFORM_UNCLAIMED it"}},
		"cost":                  {x: changed(coin(), func(x *ports.Transfer) { x.Kind = ports.ChannelCost }), want: []string{"list CHANNEL_COST cobo@ STATEMENT p1"}},
		"payout under way":      {x: changed(coin(), func(x *ports.Transfer) { x.Kind, x.Status = ports.Payout, ports.Confirming }), want: []string{asks}},
		"stranger's address":    {x: changed(coin(), func(x *ports.Transfer) { x.Status = ports.Confirming }), on: func(d *desk) { d.place = Place{} }, want: []string{looked, listed, "open", "CONFIRMING", asks}},
		"other spelling":        {x: wire(), on: func(d *desk) { d.listing.Other = "t0" }, want: []string{"case SECOND_SPELLING transfer", "TOLD CASE_OPENED SECOND_SPELLING/transfer"}},
		"listed before":         {x: coin(), on: func(d *desk) { d.listing.Listed, d.listing.Destination = true, true }},
		"payer comes later":     {x: wire(), on: func(d *desk) { d.listing.Listed, d.listing.Destination = true, true }, want: []string{"complete cobo"}},
		"place comes later":     {x: coin(), on: func(d *desk) { d.listing.Listed, d.listing.Payer = true, true }, want: []string{"complete cobo", looked}},
		"our place comes later": {x: coin(), on: func(d *desk) { hot(d); d.listing.Listed, d.listing.Payer = true, true }, want: []string{"complete cobo", looked, "case OWN_PLACE_UNMATCHED transfer", "TOLD CASE_OPENED OWN_PLACE_UNMATCHED/transfer"}},
		"still without either":  {x: changed(coin(), func(x *ports.Transfer) { x.Destination = "" }), on: func(d *desk) { d.listing.Listed = true }},
		"booked after all":      {x: coin(), on: reversed, want: []string{"case REBOOKED transfer", "TOLD CASE_OPENED REBOOKED/transfer"}},
		"reversed, not final":   {x: changed(coin(), func(x *ports.Transfer) { x.Status = ports.Confirming }), on: reversed},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(breaks int) (*desk, error) {
				d := newDesk()
				d.breaks = breaks
				if c.on != nil {
					c.on(d)
				}
				return d, serve(t, d).Line(t.Context(), pool, "p1", c.x)
			}
			d, err := run(0)
			if want := append([]string{"guard transfer/"}, c.want...); err != nil || !d.again || !slices.Equal(d.did, want) {
				t.Fatalf("%v\n got %q\nwant %q", err, d.did, want)
			}
			// Whatever breaks, nobody hears of something that was not stored.
			for n := 1; n <= d.calls; n++ {
				broken, err := run(n)
				if !errors.Is(err, errDown) || slices.ContainsFunc(broken.did, func(s string) bool { return strings.HasPrefix(s, "TOLD") }) {
					t.Fatal("call", n, err, broken.did)
				}
			}
		})
	}
}

// Only a line that says something impossible is passed over. The rest has to come
// again, or money would be lost without a trace.
func TestLineRefused(t *testing.T) {
	bad := changed(coin(), func(x *ports.Transfer) { x.At = time.Time{} })
	d := newDesk()
	if err := serve(t, d).Line(t.Context(), pool, "p1", bad); err != nil || !slices.Equal(d.did, []string{"guard line:cobo", "case BAD_LINE line", "TOLD CASE_OPENED BAD_LINE/line"}) {
		t.Fatal(err, d.did)
	}
	if c := d.cases[0]; c.Subject != "line:cobo:pool" || c.Account != pool || c.Transfer != "" || c.Source != (inbox.Source{Channel: inbox.Statement, Reference: "p1"}) ||
		!strings.Contains(c.Evidence.Reveal(), `"at":"0001-01-01`) || !strings.Contains(c.Evidence.Reveal(), `"status":"BOOKED"`) || !strings.Contains(c.Evidence.Reveal(), `"risk":"CLEAR"`) {
		t.Fatal("filed", c.Subject, c.Evidence.Reveal())
	}
	d = newDesk()
	d.breaks = 1
	if err := serve(t, d).Refuse(t.Context(), pool, "p1", ports.NewSecret("?")); !errors.Is(err, errDown) || d.cases != nil {
		t.Fatal("filed without the guard", err)
	}
	for _, at := range []Account{{"cobo", "SIMULATED", "other"}, {"cobo", "production", "pool"}} {
		d = newDesk()
		if err := serve(t, d).Line(t.Context(), at, "p1", coin()); !errors.Is(err, inbox.ErrInvalid) || d.did != nil {
			t.Fatal("a line of another account", err, d.did)
		}
	}
	// Whatever says that it is from another environment is not even filed.
	d = newDesk()
	far := Account{"cobo", "production", "pool"}
	there := changed(coin(), func(x *ports.Transfer) { x.ID.Env, x.ID.ExternalTxID = "production", "0x"+strings.Repeat("ab", 32) })
	if err := errors.Join(serve(t, d).Line(t.Context(), far, "p1", there), serve(t, d).Refuse(t.Context(), far, "p1", ports.NewSecret("?")),
		serve(t, d).Answer(t.Context(), inbox.Question{Lookup: inbox.Lookup{Environment: "production"}}, there, nil)); strings.Count(fmt.Sprint(err), inbox.ErrInvalid.Error()) != 3 || d.did != nil {
		t.Fatal("something of another environment", err, d.did)
	}
	// However long a line is, it can be stored, and another one is another case.
	long := func(end string) string {
		d = newDesk()
		x := changed(wire(), func(x *ports.Transfer) {
			x.Counterparty, x.Status, x.Destination, x.ID.ExternalTxID = ports.NewSecret(strings.Repeat("\x01", 9000)+end), ports.TransferStatus(strings.Repeat("\x01", 9000)), strings.Repeat("<", 9000), strings.Repeat("&", 9000)
			x.Contract, x.PayoutID, x.Risk = strings.Repeat("<", 9000), strings.Repeat("<", 9000), ports.Risk(strings.Repeat("<", 9000))
		})
		if err := errors.Join(serve(t, d).Line(t.Context(), pool, "p1", x), serve(t, d).Refuse(t.Context(), pool, "p1", ports.NewSecret(strings.Repeat("?", 1<<20)+end))); err != nil {
			t.Fatal(err)
		}
		if a, b := len(d.cases[0].Evidence.Reveal()), len(d.cases[1].Evidence.Reveal()); a > 60_000 || b > 60_500 || a < 4000 {
			t.Fatal("evidence of", a, b)
		}
		return d.cases[0].Evidence.Reveal() + d.cases[1].Evidence.Reveal()
	}
	if one, two := long("a"), long("b"); one == two || one != long("a") {
		t.Fatal("two lines are one")
	}
	d = newDesk()
	d.listing.Registered = false
	if err := serve(t, d).Line(t.Context(), pool, "p1", coin()); !errors.Is(err, ErrUnregistered) || len(d.did) != 1 {
		t.Fatal("money in an account of nobody", err, d.did)
	}
}

// Two reports that contradict each other never lead to a credit, whatever the later one
// says about the risk. The first one stays as it is.
func TestContradiction(t *testing.T) {
	d := newDesk()
	s := serve(t, d)
	tell := func(x ports.Transfer, want ...string) {
		t.Helper()
		d.did = nil
		if err := s.Line(t.Context(), pool, "p2", x); err != nil || !slices.Equal(d.did[1:], want) {
			t.Fatalf("%v\n got %q\nwant %q", err, d.did, want)
		}
	}
	first := changed(coin(), func(x *ports.Transfer) { x.Confirmations = 1 })
	tell(first, "place 0xAB", "list DEPOSIT cobo@ STATEMENT p2", "open w1", "CONFIRMING", "ask cobo SIMULATED 1m0s")
	d.listing = Listing{Registered: true, Listed: true, Destination: true, Asked: true}
	d.deposit.Status = Confirming
	six, _ := amount.Parse("6", 6)
	tell(changed(coin(), func(x *ports.Transfer) { x.Amount, x.Risk = six, ports.RiskHigh }), "case TRANSFER_DIVERGENT transfer", "TOLD CASE_OPENED TRANSFER_DIVERGENT/transfer", "TOLD HIGH_RISK_REPORTED "+first.ID.Key())
	d.filed = true // The same report once more is no news.
	tell(changed(coin(), func(x *ports.Transfer) { x.Amount, x.Risk = six, ports.RiskHigh }), "case TRANSFER_DIVERGENT transfer")
	d.filed, d.cases = false, d.cases[:1]
	if text := d.cases[0].Evidence.Reveal(); !strings.Contains(text, `"amount":"6"`) || strings.Contains(text, "HIGH") || strings.Contains(text, "status") || d.cases[0].Transfer != first.ID.Key() {
		t.Fatal("evidence", text)
	}
	transfer, screening := inbox.Subjects("cobo", first.ID.Key())
	// What the contradicting report says about itself is kept under its case only.
	if d.facts[transfer].Stage != inbox.Open || d.facts["case-7-"+transfer].Stage != inbox.Final || d.facts["case-7-"+screening].Outcome != "HIGH" || d.facts[screening].Outcome != "CLEAR" || d.cases[0].Final == nil {
		t.Fatal("facts", d.facts)
	}
	d.deposit.ReportsDiffer = true
	tell(changed(first, func(x *ports.Transfer) { x.Risk = ports.RiskHigh }), "case SCREENING_DIVERGENT screening", "TOLD CASE_OPENED SCREENING_DIVERGENT/screening")
	if text := d.cases[1].Evidence.Reveal(); !strings.Contains(text, `"risk":"HIGH"`) {
		t.Fatal("evidence", text)
	}
	d.deposit.RisksDiffer = true
	tell(coin(), "KYT_PENDING 3/3/v2", "COMPLIANCE_HOLD KYT_CONFLICT KYT_CONFLICT+TRANSFER_CONFLICT booked")
	// Until it is final, money of our own has no amount yet. Afterwards two people decide.
	d = newDesk()
	s = serve(t, d)
	d.place = Place{Ours: true, Receiver: "hot"}
	tell(first, "place 0xAB", "ask cobo SIMULATED 1m0s")
	if len(d.facts) != 0 {
		t.Fatal("fixed before it was final", d.facts)
	}
	d.listing.Asked = true
	other := changed(coin(), func(x *ports.Transfer) { x.Amount = six })
	tell(other, "place 0xAB", "list DEPOSIT cobo@hot STATEMENT p2", "TOLD PLATFORM_UNCLAIMED it")
	d.listing = Listing{Registered: true, Listed: true, Destination: true, Payer: true}
	tell(coin(), "case TRANSFER_DIVERGENT transfer", "TOLD CASE_OPENED TRANSFER_DIVERGENT/transfer")
}

// An answer counts only for the movement that was asked about, and the question comes
// last. It goes on while the books wait for more.
func TestAnswer(t *testing.T) {
	credited := []string{"guard transfer/", "place 0xAB", "list DEPOSIT cobo@ QUERY 7:2", "open w1", "KYT_PENDING 3/3/v2", "AVAILABLE PASSED booked"}
	waiting := []string{"guard transfer/", "place 0xAB", "list DEPOSIT cobo@ QUERY 7:2", "open w1", "CONFIRMING", "ask cobo SIMULATED 1m0s"}
	mismatch := []string{"guard transfer/", "case MISMATCHED_ANSWER transfer"}
	down := errors.New("timeout")
	for name, c := range map[string]struct {
		x        ports.Transfer
		failure  error
		recorded bool
		misses   int32
		cases    []int64
		want     []string
		err      error
	}{
		"settled":                              {x: coin(), cases: []int64{9}, want: append(slices.Clone(credited), "settle FINAL 0s missed")},
		"waiting":                              {x: changed(coin(), func(x *ports.Transfer) { x.Status = ports.Confirming }), misses: 5, want: append(slices.Clone(waiting), "settle  2m0s missed")},
		"missing once":                         {failure: ports.ErrNotFound, cases: []int64{9}, want: []string{"settle  2m0s missed"}},
		"missing":                              {failure: fmt.Errorf("no: %w", ports.ErrNotFound), misses: 1, want: []string{"settle NOT_FOUND 0s missed"}},
		"missing, on our books":                {failure: ports.ErrNotFound, recorded: true, misses: 1, want: []string{"settle  2m0s missed"}},
		"missing after a review":               {failure: ports.ErrNotFound, misses: 1, cases: []int64{8, 9}, want: []string{"case FAKE_TOKEN transfer", "case FAKE_TOKEN transfer", "settle NOT_FOUND 0s missed returned [8 9]", "TOLD CASE_RETURNED FAKE_TOKEN/transfer", "TOLD CASE_RETURNED FAKE_TOKEN/transfer"}},
		"missing after a review, on our books": {failure: ports.ErrNotFound, recorded: true, misses: 1, cases: []int64{9}, want: []string{"case FAKE_TOKEN transfer", "settle  2m0s missed returned [9]", "TOLD CASE_RETURNED FAKE_TOKEN/transfer"}},
		"unreachable":                          {failure: down, misses: 1, cases: []int64{9}, want: []string{"settle  2m0s"}, err: down},
		"another":                              {x: changed(coin(), func(x *ports.Transfer) { x.ID.LineIndex = 1 }), want: append(slices.Clone(mismatch), "settle MISMATCH 0s missed", "TOLD CASE_OPENED MISMATCHED_ANSWER/transfer")},
		"another after a review":               {x: changed(coin(), func(x *ports.Transfer) { x.ID.LineIndex = 1 }), cases: []int64{9}, want: append(slices.Clone(mismatch), "case FAKE_TOKEN transfer", "settle MISMATCH 0s missed returned [9]", "TOLD CASE_OPENED MISMATCHED_ANSWER/transfer", "TOLD CASE_RETURNED FAKE_TOKEN/transfer")},
		"impossible":                           {x: changed(coin(), func(x *ports.Transfer) { x.At = time.Time{} }), misses: 1, want: []string{"guard transfer/", "case BAD_LINE transfer", "settle EXHAUSTED 0s missed", "TOLD CASE_OPENED BAD_LINE/transfer"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := inbox.Question{ID: 7, Owner: "w1", Attempt: 2, Misses: c.misses, Cases: c.cases, Lookup: inbox.Lookup{Provider: "cobo", Environment: "SIMULATED", Kind: ports.EventTransfer, Reference: coin().ID.Key(), Transfer: coin().ID, Recorded: c.recorded}}
			run := func(breaks int) (*desk, error) {
				d := newDesk()
				d.breaks, d.kase = breaks, Case{Account: pool, Kind: fakeToken, Subject: "transfer:cobo:t1", Transfer: q.Reference}
				return d, serve(t, d).Answer(t.Context(), q, c.x, c.failure)
			}
			d, err := run(0)
			if !errors.Is(err, c.err) || (err == nil) != (c.err == nil) || d.again || !slices.Equal(d.did, c.want) {
				t.Fatalf("%v\n got %q\nwant %q", err, d.did, c.want)
			}
			for _, filed := range d.cases {
				if filed.Kind != fakeToken && (filed.Transfer != q.Reference || filed.Account != pool || filed.Source != (inbox.Source{Channel: inbox.Query, Reference: "7:2"})) {
					t.Fatal("filed", filed.Subject, filed.Source)
				}
			}
			for n := 1; n <= d.calls; n++ {
				if broken, err := run(n); !errors.Is(err, errDown) || slices.ContainsFunc(broken.did, func(s string) bool { return strings.HasPrefix(s, "TOLD") || strings.HasPrefix(s, "settle") }) {
					t.Fatal("call", n, err, broken.did)
				}
			}
		})
	}
	// It was final before. The books wait, and somebody hears of it each time.
	d := newDesk()
	s := serve(t, d)
	first := changed(coin(), func(x *ports.Transfer) { x.Risk = ports.Unscreened })
	if err := s.Line(t.Context(), pool, "p1", first); err != nil {
		t.Fatal(err)
	}
	d.did, d.listing, d.deposit.Status = nil, Listing{Registered: true, Listed: true, Destination: true, Payer: true, Asked: true}, KYTPending
	back := changed(coin(), func(x *ports.Transfer) { x.Confirmations = 1 })
	if err := s.Line(t.Context(), pool, "p2", back); err != nil || !slices.Equal(d.did, []string{"guard transfer/"}) {
		t.Fatal("an old page", err, d.did)
	}
	d.did = nil
	q := inbox.Question{ID: 7, Owner: "w1", Attempt: 1, Lookup: inbox.Lookup{Provider: "cobo", Environment: "SIMULATED", Kind: ports.EventTransfer, Reference: back.ID.Key(), Transfer: back.ID, Recorded: true}}
	if err := s.Answer(t.Context(), q, back, nil); err != nil || !slices.Equal(d.did, []string{"guard transfer/", "settle  1m0s missed", "TOLD FINAL_NO_MORE " + back.ID.Key()}) {
		t.Fatal(err, d.did)
	}
	// Another report says nothing about the end of the first one.
	d.did = nil
	six, _ := amount.Parse("6", 6)
	if err := s.Answer(t.Context(), q, changed(back, func(x *ports.Transfer) { x.Amount = six }), nil); err != nil || !slices.Equal(d.did, []string{"guard transfer/", "case TRANSFER_DIVERGENT transfer", "settle  1m0s missed", "TOLD CASE_OPENED TRANSFER_DIVERGENT/transfer"}) {
		t.Fatal(err, d.did)
	}
}

// Somebody hears of every case that waits for people.
func TestRemind(t *testing.T) {
	d := newDesk()
	d.waiting = []Case{{Kind: fakeToken, Subject: "transfer:1"}, {Kind: badLine, Subject: "line:1"}}
	if err := serve(t, d).Remind(t.Context(), time.Hour, 5); err != nil || !slices.Equal(d.did, []string{"TOLD CASE_WAITING FAKE_TOKEN/transfer", "TOLD CASE_WAITING BAD_LINE/line"}) {
		t.Fatal(err, d.did)
	}
	d = newDesk()
	d.breaks, d.waiting = 1, []Case{{}}
	if err := serve(t, d).Remind(t.Context(), time.Hour, 5); !errors.Is(err, errDown) || d.did != nil {
		t.Fatal(err, d.did)
	}
}

// Messages lead to a question only about what is ours, and to one about the movement.
func TestRules(t *testing.T) {
	if rules, err := Rules[*desk](0); rules != nil || !errors.Is(err, ErrUnconfigured) {
		t.Fatal("a limit out of nowhere", err)
	}
	rules, err := Rules[*desk](5)
	if err != nil || len(rules) != 2 || rules[ports.EventTransfer].Room != 5 || rules[ports.EventScreening].Room != 5 {
		t.Fatal(rules, err)
	}
	event := inbox.Event{Key: inbox.Key{Provider: "cobo", EventID: "e1"}, Evidence: inbox.Transfer("cobo", wire())}
	if got := rules[ports.EventScreening].Lock(event); got != wire().ID.Lock() {
		t.Fatal("another lock", got)
	}
	for name, c := range map[string]struct {
		listing Listing
		place   Place
		want    inbox.Standing
		looks   int
	}{
		"not registered": {Listing{Listed: true}, Place{Account: "w1"}, inbox.Stranger, 1},
		"listed":         {Listing{Registered: true, Listed: true}, Place{}, inbox.Recorded, 1},
		"done":           {Listing{Registered: true, Listed: true, Done: true}, Place{}, inbox.Expected, 1},
		"done and asked": {Listing{Registered: true, Listed: true, Done: true, Asked: true}, Place{}, inbox.Recorded, 1},
		"asked about":    {Listing{Registered: true, Asked: true}, Place{}, inbox.Recorded, 1},
		"of a customer":  {Listing{Registered: true}, Place{Account: "w1"}, inbox.Expected, 2},
		"at our place":   {Listing{Registered: true}, Place{Ours: true}, inbox.Expected, 2},
		"at nobody's":    {Listing{Registered: true}, Place{}, inbox.Stranger, 2},
	} {
		for breaks := range c.looks + 1 {
			d := &desk{listing: c.listing, place: c.place, breaks: breaks}
			got, err := rules[ports.EventTransfer].Knows(t.Context(), d, event)
			if want := c.want; breaks == 0 && (got != want || err != nil || d.calls != c.looks) || breaks > 0 && (got != inbox.Stranger || !errors.Is(err, errDown)) {
				t.Error(name, breaks, got, err)
			}
		}
	}
}
