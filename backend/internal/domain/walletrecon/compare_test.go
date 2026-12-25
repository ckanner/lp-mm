package walletrecon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	noon   = time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	usd    = Pool{"SIMULATED", "simva", "va-1", "", "USD", ""}
	eth    = Pool{"SIMULATED", "simcobo", "org-1", "ERC20", "ETH", Hot}
	erc    = Pool{"SIMULATED", "simcobo", "org-1", "ERC20", "USDT", Hot}
	trc    = Pool{"SIMULATED", "simcobo", "org-1", "TRC20", "USDT", Hot}
	limits = Limits{Version: 3, Statement: 10 * time.Minute, Window: 2 * time.Hour, Pending: map[Reason]time.Duration{
		KYTPending: time.Hour, ConfirmingLag: time.Hour, PayoutListed: time.Hour, CostListed: time.Hour, ReturnListed: time.Hour, BookedAhead: time.Hour, PlatformUnclaimed: time.Hour}}
	round = Round{Environment: "SIMULATED", CutAt: noon, Limits: limits}
)

func num(text string) amount.Decimal {
	d, err := amount.ParseSigned(text, amount.MaxScale)
	if err != nil {
		panic(err)
	}
	return d
}

func said(d *amount.Decimal) string {
	if d == nil {
		return "-"
	}
	return d.String()
}

// scene is one round of input, written the way the cases are told.
type scene struct {
	Input
	next int64
}

// pool adds a pool of a configured channel whose books and outside say this much.
func (s *scene) pool(p Pool, book, outside string) *Outside {
	if c := (Channel{p.Environment, p.Provider, p.Account, p.Network, p.Vault}); !slices.Contains(s.Channels, c) {
		s.Channels = append(s.Channels, c)
	}
	s.Books = append(s.Books, Book{Pool: p, Balance: num(book), Used: true})
	s.Outside = append(s.Outside, Outside{Pool: p, Posted: num(outside), Cut: 5, Completed: 5, Snapshot: 50, AsOf: noon.Add(-time.Minute), First: true})
	return &s.Outside[len(s.Outside)-1]
}

// line was listed in the current cut a minute ago.
func (s *scene) line(p Pool, kind Kind, value, subject string) *Line {
	s.next++
	s.Lines = append(s.Lines, Line{Pool: p, ID: s.next, Kind: kind, Amount: num(value), Cut: 5, At: noon.Add(-2 * time.Minute), Subject: subject})
	return &s.Lines[len(s.Lines)-1]
}

func (s *scene) booked(p Pool, kind Kind, subject, value string) *Document {
	s.Documents = append(s.Documents, Document{Pool: p, Kind: kind, Subject: subject, Booked: num(value), At: noon.Add(-time.Minute)})
	return &s.Documents[len(s.Documents)-1]
}

// told is the input with a registered opening for whatever the scene has in the books
// without a document. Most cases are not about it.
func (s *scene) told(t *testing.T) Input {
	t.Helper()
	in := s.Input
	in.Books, in.Outside = slices.Clone(in.Books), slices.Clone(in.Outside)
	var m maths
	for i, b := range in.Books {
		b.Opening = b.Balance
		for _, d := range in.Documents {
			if d.Pool == b.Pool {
				b.Opening = m.sub(b.Opening, d.Booked)
			}
		}
		in.Books[i] = b
		for j := range in.Outside {
			if in.Outside[j].Pool == b.Pool {
				in.Outside[j].Opening = m.add(in.Outside[j].Opening, b.Opening)
			}
		}
	}
	if m.err != nil {
		t.Fatal(m.err)
	}
	return in
}

func (s *scene) run(t *testing.T, r Round, check Check) Outcome {
	t.Helper()
	return s.compare(t, r, check, s.told(t))
}

func (s *scene) compare(t *testing.T, r Round, check Check, in Input) Outcome {
	t.Helper()
	out, err := Compare(r, check, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range out.Items {
		if i.Level == PoolLevel && i.State == Matched && i.Difference.Sign() != 0 || (i.Difference == nil) != (i.State == Missing) {
			t.Error("impossible item", i)
		}
		if i.Difference != nil && num(i.Outside.String()) != num(i.Book.String()) && i.Difference.Sign() == 0 {
			t.Error("lost difference", i)
		}
	}
	return out
}

func (o Outcome) want(t *testing.T, result Result, counts Counts) {
	t.Helper()
	if o.Result != result || o.Counts != counts {
		t.Error(o.Result, o.Counts, "want", result, counts)
		for _, i := range o.Items {
			t.Log(i.Level, i.Pool, i.Kind, i.Subject, i.Transfer, said(i.Book), said(i.Outside), said(i.Difference), i.State, i.Reason)
		}
	}
}

// find returns the only item with this reason.
func (o Outcome) find(t *testing.T, reason Reason) Item {
	t.Helper()
	var all []Item
	for _, i := range o.Items {
		if i.Reason == reason {
			all = append(all, i)
		}
	}
	if len(all) != 1 {
		t.Fatal(reason, len(all), o.Items)
	}
	return all[0]
}

func (i Item) says(t *testing.T, state State, book, outside, difference string) {
	t.Helper()
	if i.State != state || said(i.Book) != book || said(i.Outside) != outside || said(i.Difference) != difference {
		t.Error(i.Reason, i.State, said(i.Book), said(i.Outside), said(i.Difference), "want", state, book, outside, difference)
	}
}

// custody has the coin pool that comes with a chain.
func custody(coin Pool) *scene {
	s := &scene{}
	s.pool(coin, "0", "0")
	return s
}

func TestChannelReconNetworks(t *testing.T) {
	s := custody(eth)
	s.pool(Pool{"SIMULATED", "simcobo", "org-1", "TRC20", "TRX", Hot}, "7", "7")
	s.pool(erc, "500", "600")
	s.pool(trc, "500", "400")
	out := s.run(t, round, Custody)
	out.want(t, Unequal, Counts{Compared: 4, Differences: 2})
	for i, d := range []string{"0", "100", "0", "-100"} {
		if said(out.Items[i].Difference) != d {
			t.Error(i, out.Items[i])
		}
	}
}

func TestChannelReconAccounts(t *testing.T) {
	s := &scene{}
	other := usd
	other.Account = "va-2"
	s.pool(usd, "500", "600")
	s.pool(other, "500", "400")
	s.run(t, round, Bank).want(t, Unequal, Counts{Compared: 2, Differences: 2})
	s, other = &scene{}, usd
	other.Provider = "bank"
	s.pool(usd, "1", "2")
	s.pool(other, "2", "1")
	s.run(t, round, Bank).want(t, Unequal, Counts{Compared: 2, Differences: 2})
}

func TestChannelReconVaults(t *testing.T) {
	s := custody(eth)
	coldCoin, cold := eth, erc
	coldCoin.Vault, cold.Vault = Cold, Cold
	s.pool(coldCoin, "0", "0")
	s.pool(erc, "10", "20")
	s.pool(cold, "20", "10")
	s.run(t, round, Custody).want(t, Unequal, Counts{Compared: 4, Differences: 2})
}

func TestChannelReconGas(t *testing.T) {
	s := &scene{}
	s.pool(erc, "10", "10")
	s.run(t, round, Custody).want(t, Incomplete, Counts{Compared: 1, Missing: 1}) // The coin is asked for as well.
	for coin, gap := range map[Pool]string{eth: "0.000000000000000001", {"SIMULATED", "simcobo", "org-1", "TRC20", "TRX", Hot}: "0.000001", {"SIMULATED", "simcobo", "org-1", "SOL", "SOL", Cold}: "0.000000001"} {
		s := &scene{}
		token := coin
		token.Currency = "USDT"
		s.pool(token, "10", "10")
		s.pool(coin, "0", gap)
		out := s.run(t, round, Custody)
		out.want(t, Unequal, Counts{Compared: 2, Differences: 1})
		out.find(t, BalanceGap).says(t, Different, "0", gap, gap)
	}
}

// What is held or on its way is part of the posted balance.
func TestChannelReconInTransit(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "100", "100")
	transit, held := num("30"), num("20")
	o.InTransit, o.Held = &transit, &held
	out := s.run(t, round, Bank)
	out.want(t, Equal, Counts{Compared: 1})
	if i := out.Items[0]; said(i.Held) != "20" || said(i.InTransit) != "30" || i.Snapshot != 50 || i.Cut != 5 || !i.AsOf.Equal(o.AsOf) {
		t.Error(i)
	}
}

func TestBalanceUnreported(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "100", "100")
	silent := s.run(t, round, Bank)
	if i := silent.Items[0]; i.Held != nil || i.InTransit != nil {
		t.Error("zero reported", i)
	}
	none := amount.Decimal{}
	o.Held = &none
	if zero := s.run(t, round, Bank); zero.Digest(1) == silent.Digest(1) {
		t.Error("zero is not silence")
	}
}

func TestChannelReconCent(t *testing.T) {
	for outside, gap := range map[string]string{"100.01": "0.01", "99.99": "-0.01"} {
		s := &scene{}
		s.pool(usd, "100", outside)
		out := s.run(t, round, Bank)
		out.want(t, Unequal, Counts{Compared: 1, Differences: 1})
		out.find(t, BalanceGap).says(t, Different, "100", outside, gap)
	}
}

func TestChannelReconScale(t *testing.T) {
	s := &scene{}
	s.pool(erc, "0", "0")
	s.pool(eth, "12345678901234567.123456789012345678", "12345678901234567.123456789012345679")
	out := s.run(t, round, Custody)
	out.want(t, Unequal, Counts{Compared: 2, Differences: 1})
	if d := out.find(t, BalanceGap).Difference.String(); d != "0.000000000000000001" {
		t.Error(d)
	}
}

func TestChannelReconOffsetLines(t *testing.T) {
	s := &scene{}
	s.pool(usd, "300", "300")
	s.line(usd, Deposit, "200", "dep-1")
	s.line(usd, Deposit, "100", "dep-2")
	s.booked(usd, Deposit, "dep-1", "100")
	s.booked(usd, Deposit, "dep-2", "200")
	out := s.run(t, round, Bank)
	if out.want(t, Unequal, Counts{Compared: 1, Differences: 2}); len(out.Items) != 3 {
		t.Fatal(out.Items)
	}
	if i := out.Items[0]; i.State != Different || i.Difference.Sign() != 0 || i.Reason != "" {
		t.Error("the pool looks fine", i)
	}
	out.Items[1].says(t, Different, "100", "200", "100")
	out.Items[2].says(t, Different, "200", "100", "-100")
}

func TestChannelReconCostSplit(t *testing.T) {
	s := &scene{}
	s.pool(usd, "1.2", "1.2")
	s.line(usd, Payout, "998", "wd-1")
	s.line(usd, ChannelCost, "0.8", "wd-1")
	s.booked(usd, Payout, "wd-1", "-998.8")
	out := s.run(t, round, Bank)
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 2})
	out.find(t, CostListed).says(t, Unbooked, "0", "-0.8", "-0.8")
	out.find(t, BookedAhead).says(t, Unbooked, "-998.8", "-998", "0.8")
}

func waitingDeposit() (*scene, *Outside, *Line, *Document) {
	s := &scene{}
	o := s.pool(usd, "0", "100")
	l := s.line(usd, Deposit, "100", "dep-1")
	d := s.booked(usd, Deposit, "dep-1", "0")
	d.Pending = KYTPending
	return s, o, l, d
}

func TestChannelReconPending(t *testing.T) {
	s, _, l, d := waitingDeposit()
	out := s.run(t, round, Bank)
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
	i := out.find(t, KYTPending)
	if i.says(t, Unbooked, "0", "100", "100"); i.Transfer != l.ID || i.Subject != "dep-1" || i.Kind != Deposit {
		t.Error(i)
	}
	if out.Items[0].State != Unbooked {
		t.Error(out.Items[0])
	}
	d.Pending = ConfirmingLag
	s.run(t, round, Bank).find(t, ConfirmingLag).says(t, Unbooked, "0", "100", "100")
	d.Pending = "" // Nobody says what it waits for.
	s.run(t, round, Bank).find(t, Divergent).says(t, Different, "0", "100", "100")
	d.Pending, d.Dispute = KYTPending, Overpaid
	s.run(t, round, Bank).find(t, Overpaid).says(t, Different, "0", "100", "100")
}

func TestChannelReconPendingLate(t *testing.T) {
	s, _, l, _ := waitingDeposit()
	for at, state := range map[time.Time]State{noon.Add(-time.Hour): Unbooked, noon.Add(-time.Hour - 1): Different, noon.Add(skew): Unbooked, noon.Add(skew + 1): Different} {
		l.At = at
		s.run(t, round, Bank).find(t, KYTPending).says(t, state, "0", "100", "100")
	}
	l.At = noon
	free := round
	free.Limits.Pending = nil // Without a number there is no patience.
	s.run(t, free, Bank).want(t, Unequal, Counts{Compared: 1, Differences: 1})
	// The oldest of several lines counts.
	s, _, _, _ = waitingDeposit()
	s.Outside[0].Posted = num("300")
	s.line(usd, Deposit, "100", "dep-1").At = noon.Add(-2 * time.Hour)
	s.line(usd, Deposit, "100", "dep-1")
	if i := s.run(t, round, Bank).find(t, KYTPending); i.State != Different || i.Transfer != 0 {
		t.Error(i)
	}
}

func TestChannelReconPendingAndGap(t *testing.T) {
	s, o, _, _ := waitingDeposit()
	o.Posted = num("100.01")
	out := s.run(t, round, Bank)
	out.want(t, Unequal, Counts{Compared: 1, Differences: 1, Unbooked: 1})
	out.find(t, BalanceGap).says(t, Different, "0", "100.01", "100.01")
}

func TestChannelReconAhead(t *testing.T) {
	s := &scene{}
	s.pool(usd, "-100", "0")
	d := s.booked(usd, Payout, "wd-1", "-100")
	l := s.line(usd, Payout, "100", "wd-1")
	l.Cut = 0 // Known by its number, but no statement has listed it.
	out := s.run(t, round, Bank)
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
	out.find(t, BookedAhead).says(t, Unbooked, "-100", "0", "100")
	l.Cut = 6 // Listed by a cut that is still being read.
	s.run(t, round, Bank).want(t, Waiting, Counts{Compared: 1, Unbooked: 1})
	d.At = noon.Add(-2 * time.Hour)
	s.run(t, round, Bank).want(t, Unequal, Counts{Compared: 1, Differences: 1})
	d.At, d.Booked, s.Books[0].Balance = noon, num("100"), num("100") // The wrong way round.
	s.run(t, round, Bank).find(t, Divergent)
}

func TestChannelReconListed(t *testing.T) {
	s := &scene{}
	s.pool(usd, "-400", "-1005")
	s.line(usd, Payout, "600", "wd-1")
	s.line(usd, Payout, "400", "wd-1")
	s.line(usd, ChannelCost, "25", "wd-1")
	s.line(usd, PayoutReturn, "20", "bounce-1")
	s.booked(usd, Payout, "wd-1", "-400")
	out := s.run(t, round, Bank)
	out.want(t, Waiting, Counts{Compared: 1, Unbooked: 3})
	out.find(t, PayoutListed).says(t, Unbooked, "-400", "-1000", "-600")
	out.find(t, CostListed).says(t, Unbooked, "0", "-25", "-25")
	out.find(t, ReturnListed).says(t, Unbooked, "0", "20", "20")
	s.booked(usd, PayoutReturn, "bounce-1", "18") // A return is booked as a whole.
	s.Books[0].Balance = num("-382")
	s.run(t, round, Bank).find(t, Divergent).says(t, Different, "18", "20", "2")
}

func TestChannelReconUnknownPayout(t *testing.T) {
	for reason, change := range map[Reason]func(*Line){
		UnknownPayout:     func(l *Line) { l.Kind, l.Payout = Payout, "po-9" },
		Unattributed:      func(l *Line) { l.Kind = Deposit },
		GasUnattributed:   func(l *Line) { l.Kind = ChannelCost },
		VaultMove:         func(l *Line) { l.Kind, l.Place = Payout, Internal },
		PlatformUnclaimed: func(l *Line) { l.Kind, l.Place = Deposit, Platform },
	} {
		s := &scene{}
		o := s.pool(usd, "0", "0")
		l := s.line(usd, Deposit, "7", "")
		change(l)
		o.Posted = num("7")
		if l.Kind.inward() < 0 {
			o.Posted = num("-7")
		}
		out, state, counts := s.run(t, round, Bank), Different, Counts{Compared: 1, Differences: 1}
		if reason == PlatformUnclaimed {
			state, counts = Unbooked, Counts{Compared: 1, Unbooked: 1}
		}
		if i := out.find(t, reason); i.State != state || i.Transfer != l.ID || i.Subject != "" {
			t.Error(i)
		}
		if out.Counts != counts {
			t.Error(reason, out.Counts)
		}
	}
	for want, l := range map[Reason]Line{
		UnknownPayout: {Kind: ChannelCost, Payout: "po-9"},
		Unattributed:  {Kind: PayoutReturn, Place: Platform},
	} {
		if got := unowned(l); got != want {
			t.Error(got, want)
		}
	}
	if unowned(Line{Kind: Payout}) != UnknownPayout {
		t.Error("payout without a number")
	}
	// Two lines without a document are never one.
	s := &scene{}
	s.pool(usd, "0", "0")
	s.line(usd, Deposit, "7", "")
	s.line(usd, Payout, "7", "")
	s.run(t, round, Bank).want(t, Unequal, Counts{Compared: 1, Differences: 2})
}

func TestChannelReconPoolGone(t *testing.T) {
	s := custody(eth)
	o := s.pool(erc, "10", "10")
	o.AsOf = noon.Add(-11 * time.Minute) // Later answers no longer mention it.
	out := s.run(t, round, Custody)
	out.want(t, Incomplete, Counts{Compared: 1, Missing: 1})
	out.find(t, Stale).says(t, Missing, "10", "-", "-")
	s.Outside = s.Outside[:1]
	s.run(t, round, Custody).find(t, NotListed).says(t, Missing, "10", "-", "-")
}

func TestChannelReconStale(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "10", "10")
	for age, result := range map[time.Duration]Result{10 * time.Minute: Equal, 10*time.Minute + 1: Incomplete, -skew: Equal, -skew - 1: Incomplete} {
		o.AsOf = noon.Add(-age)
		if out := s.run(t, round, Bank); out.Result != result {
			t.Error(age, out.Result)
		}
	}
	o.AsOf = noon
	free := round
	free.Limits.Statement = 0
	s.run(t, free, Bank).find(t, Stale)
}

func TestChannelReconBookedUnconfigured(t *testing.T) {
	for _, b := range []Book{{Pool: usd, Balance: num("1"), Used: true}, {Pool: usd, Used: true}, {Pool: usd, Balance: num("1")}} {
		s := &scene{Input: Input{Books: []Book{b}}}
		out := s.run(t, round, Bank)
		out.want(t, Incomplete, Counts{Missing: 1})
		out.find(t, NotListed)
	}
	// Neither do outside money or a line go unnoticed without settings.
	s := &scene{}
	s.pool(usd, "0", "5")
	s.Channels, s.Books = nil, nil
	s.run(t, round, Bank).find(t, BalanceGap).says(t, Different, "0", "5", "5")
	s = &scene{}
	s.line(usd, Deposit, "5", "")
	s.run(t, round, Bank).find(t, NotListed)
	s = &scene{}
	s.booked(usd, Deposit, "dep-1", "5")
	s.run(t, round, Bank).find(t, NotListed)
}

func TestChannelReconUnconfigured(t *testing.T) {
	for _, in := range []Input{{}, {Books: []Book{{Pool: usd}, {Pool: erc}}}} {
		for _, check := range []Check{Bank, Custody} {
			out := (&scene{Input: in}).run(t, round, check)
			out.want(t, NotConfigured, Counts{})
			if len(out.Items) != 0 || out.Check != check || !out.CutAt.Equal(noon) {
				t.Error(out)
			}
		}
	}
	s := &scene{Input: Input{Channels: []Channel{{"SIMULATED", "simva", "va-1", "", ""}}}}
	s.run(t, round, Bank).want(t, Incomplete, Counts{Missing: 1})
	s.run(t, round, Custody).want(t, NotConfigured, Counts{})
}

func TestChannelReconUnknownVault(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "10", "10")
	odd := erc
	odd.Vault = "WARM"
	s.Outside = append(s.Outside, Outside{Pool: odd, Posted: num("3"), Cut: 5, Completed: 5, AsOf: noon, First: true})
	out := s.run(t, round, Custody)
	out.want(t, Incomplete, Counts{Compared: 2, Missing: 1})
	if i := out.find(t, Unmapped); i.Vault != "WARM" {
		t.Error(i)
	}
	odd = usd
	odd.Vault = Hot
	s = &scene{Input: Input{Outside: []Outside{{Pool: odd, Cut: 5, Completed: 5, AsOf: noon, First: true}}}}
	s.run(t, round, Bank).find(t, Unmapped)
}

func TestChannelReconOpening(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "100", "1100")
	o.Opening = num("1000")
	s.run(t, round, Bank).find(t, Opening).says(t, Different, "100", "1100", "1000")
	o.Posted = num("1100.01")
	s.run(t, round, Bank).find(t, BalanceGap)
	// Once two people have registered it, nothing is left to explain.
	o.Posted = num("1000")
	s.Books[0].Balance, s.Books[0].Opening = num("1000"), num("1000")
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
}

// Two documents that were left out make up for each other in the total. The history
// then no longer adds up to either balance.
func TestChannelReconLeftOut(t *testing.T) {
	whole := func() *scene {
		s := &scene{}
		s.pool(usd, "300", "300")
		for subject, value := range map[string]string{"dep-1": "200", "dep-2": "100"} {
			s.line(usd, Deposit, value, subject)
			s.booked(usd, Deposit, subject, value)
		}
		return s
	}
	s := whole()
	s.compare(t, round, Bank, s.Input).want(t, Equal, Counts{Compared: 1})
	s.Lines, s.Documents = nil, nil
	s.compare(t, round, Bank, s.Input).find(t, BalanceGap).says(t, Different, "300", "300", "0")
	// Each side is looked at alone.
	s = whole()
	s.Books[0].Opening = num("0.01")
	s.compare(t, round, Bank, s.Input).find(t, BalanceGap)
	s = whole()
	s.Outside[0].Opening = num("0.01")
	s.compare(t, round, Bank, s.Input).find(t, BalanceGap)
}

// An account that was only opened keeps nobody from an answer about the others.
func TestChannelReconOnlyOpened(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "10", "10")
	s.Books = append(s.Books, Book{Pool: trc})
	s.run(t, round, Custody).want(t, Equal, Counts{Compared: 2})
	s.Books[2].Used = true
	s.run(t, round, Custody).want(t, Incomplete, Counts{Compared: 2, Missing: 1})
}

// One line that may wait does not cover for another that may not, in either order.
func TestPoolCarriesTheWorst(t *testing.T) {
	for _, late := range []string{"dep-1", "dep-2"} {
		s := &scene{}
		s.pool(usd, "0", "20")
		for _, subject := range []string{"dep-1", "dep-2"} {
			l := s.line(usd, Deposit, "10", subject)
			s.booked(usd, Deposit, subject, "0").Pending = KYTPending
			if subject == late {
				l.At = noon.Add(-2 * time.Hour)
			}
		}
		out := s.run(t, round, Bank)
		if out.want(t, Unequal, Counts{Compared: 1, Differences: 1, Unbooked: 1}); out.Items[0].State != Different {
			t.Error(out.Items[0])
		}
	}
}

// A balance that moved without a line is a finding even if the books moved with it.
func TestChannelReconStep(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "150", "150")
	o.Step, o.First = &Step{Posted: num("100"), Listed: num("50")}, false
	s.run(t, round, Bank).want(t, Equal, Counts{Compared: 1})
	s.Outside[0].Step.Listed = num("49.99")
	s.run(t, round, Bank).find(t, BalanceGap).says(t, Different, "150", "150", "0")
}

// Without the step nobody knows whether money moved unlisted.
func TestChannelReconStepUnknown(t *testing.T) {
	s := &scene{}
	o := s.pool(usd, "150", "150")
	o.First = false
	if out, err := Compare(round, Bank, s.told(t)); !errors.Is(err, ErrInvalid) || out.Result != "" {
		t.Error(err, out)
	}
	o.First, o.Step = true, &Step{Posted: num("150")} // The first cut has none before it.
	if out, err := Compare(round, Bank, s.told(t)); !errors.Is(err, ErrInvalid) || out.Result != "" {
		t.Error(err, out)
	}
}

// What belongs to another network is refused and never compared, on either side.
func TestReconOneEnvironment(t *testing.T) {
	for name, change := range map[string]func(*scene){
		"channel": func(s *scene) { s.Channels[0].Environment = "SANDBOX" }, "book": func(s *scene) { s.Books[0].Environment = "SANDBOX" },
		"outside": func(s *scene) { s.Outside[0].Environment = "SANDBOX" }, "line": func(s *scene) { s.Lines[0].Environment = "SANDBOX" },
		"document": func(s *scene) { s.Documents[0].Environment = "SANDBOX" },
	} {
		s := &scene{}
		s.pool(usd, "1", "1")
		s.line(usd, Deposit, "1", "dep-1")
		s.booked(usd, Deposit, "dep-1", "1")
		change(s)
		if out, err := Compare(round, Bank, s.Input); !errors.Is(err, ErrInvalid) || out.Result != "" {
			t.Error(name, err, out.Result)
		}
	}
}

func TestCompareRefuses(t *testing.T) {
	late := round
	late.DayEnd = noon.Add(1)
	zero := amount.Decimal{}
	tiny := num("0.001")
	for name, c := range map[string]struct {
		r      Round
		check  Check
		change func(*scene)
	}{
		"the third check":           {round, Coverage, nil},
		"no time":                   {Round{Environment: "SIMULATED", Limits: limits}, Bank, nil},
		"no environment of its own": {Round{CutAt: noon, Limits: limits}, Bank, nil},
		"closed before the end":     {late, Bank, nil},
		"book precision":            {round, Bank, func(s *scene) { s.Books[0].Balance = tiny }},
		"book opening":              {round, Bank, func(s *scene) { s.Books[0].Opening = tiny }},
		"outside precision":         {round, Bank, func(s *scene) { s.Outside[0].Posted = tiny }},
		"held precision":            {round, Bank, func(s *scene) { s.Outside[0].Held = &tiny }},
		"transit precision":         {round, Bank, func(s *scene) { s.Outside[0].InTransit = &tiny }},
		"opening precision":         {round, Bank, func(s *scene) { s.Outside[0].Opening = tiny }},
		"step balance":              {round, Bank, func(s *scene) { s.Outside[0].First, s.Outside[0].Step = false, &Step{Posted: tiny} }},
		"step lines":                {round, Bank, func(s *scene) { s.Outside[0].First, s.Outside[0].Step = false, &Step{Listed: tiny} }},
		"no cut":                    {round, Bank, func(s *scene) { s.Outside[0].Cut = 0 }},
		"cut not read to the end":   {round, Bank, func(s *scene) { s.Outside[0].Completed = 4 }},
		"no time of the balance":    {round, Bank, func(s *scene) { s.Outside[0].AsOf = time.Time{} }},
		"line number":               {round, Bank, func(s *scene) { s.Lines[0].ID = 0 }},
		"line kind":                 {round, Bank, func(s *scene) { s.Lines[0].Kind = Trial }},
		"line precision":            {round, Bank, func(s *scene) { s.Lines[0].Amount = tiny }},
		"line of nothing":           {round, Bank, func(s *scene) { s.Lines[0].Amount = zero }},
		"line cut":                  {round, Bank, func(s *scene) { s.Lines[0].Cut = -1 }},
		"line time":                 {round, Bank, func(s *scene) { s.Lines[0].At = time.Time{} }},
		"line place":                {round, Bank, func(s *scene) { s.Lines[0].Place = "MOON" }},
		"line pool":                 {round, Bank, func(s *scene) { s.Lines[0].Network, s.Lines[0].Currency = "ERC20", "TRX" }},
		"line twice":                {round, Bank, func(s *scene) { s.Lines = append(s.Lines, s.Lines[0]) }},
		"document number":           {round, Bank, func(s *scene) { s.Documents[0].Subject = "" }},
		"document kind":             {round, Bank, func(s *scene) { s.Documents[0].Kind = "" }},
		"document precision":        {round, Bank, func(s *scene) { s.Documents[0].Booked = tiny }},
		"document time":             {round, Bank, func(s *scene) { s.Documents[0].At = time.Time{} }},
		"document pending":          {round, Bank, func(s *scene) { s.Documents[0].Pending = BookedAhead }},
		"document dispute":          {round, Bank, func(s *scene) { s.Documents[0].Dispute = Stale }},
		"document vault":            {round, Bank, func(s *scene) { s.Documents[0].Vault = Hot }},
		"document twice":            {round, Bank, func(s *scene) { s.Documents = append(s.Documents, s.Documents[0]) }},
		"book twice":                {round, Bank, func(s *scene) { s.Books = append(s.Books, s.Books[0]) }},
		"outside twice":             {round, Bank, func(s *scene) { s.Outside = append(s.Outside, s.Outside[0]) }},
		"no environment":            {round, Bank, func(s *scene) { s.Channels[0].Environment = "" }},
		"no provider":               {round, Bank, func(s *scene) { s.Channels[0].Provider = "" }},
		"no account":                {round, Bank, func(s *scene) { s.Channels[0].Account = "" }},
		"unknown chain":             {round, Bank, func(s *scene) { s.Channels[0].Network, s.Channels[0].Vault = "BSC", Hot }},
		"book vault":                {round, Bank, func(s *scene) { s.Books[0].Network, s.Books[0].Currency, s.Books[0].Vault = "SOL", "USDT", "WARM" }},
	} {
		s := &scene{}
		s.pool(usd, "0", "0")
		s.line(usd, Deposit, "1", "dep-1")
		s.booked(usd, Deposit, "dep-1", "1")
		if c.change != nil {
			c.change(s)
		}
		if out, err := Compare(c.r, c.check, s.Input); !errors.Is(err, ErrInvalid) || out.Result != "" {
			t.Error(name, err, out.Result)
		}
	}
}

// The rules may not import the ports, so their shared words are compared here.
func TestSameWordsAsPorts(t *testing.T) {
	for _, k := range []ports.TransferKind{ports.Deposit, ports.Payout, ports.PayoutReturn, ports.ChannelCost} {
		if Kind(k).inward() == 0 {
			t.Error(k)
		}
	}
	for currency, scale := range scales {
		if got, ok := ports.Scale(currency); !ok || got != scale {
			t.Error(currency, got, scale)
		}
	}
	for _, coin := range coins {
		if _, ok := scales[coin]; !ok {
			t.Error(coin)
		}
	}
}
