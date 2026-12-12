package books

import (
	"testing"
)

func samplePosting() Posting {
	return Posting{ID: 3, AtUS: 1722123456123456, Kind: "RECEIPT", Cash: true, Links: []Link{}, LineCount: 2,
		Entries: []Entry{{"A", "BANK", "USD", "D", "123.000000000000000001"}, {"B", "CLIENT", "USD", "C", "-123.000000000000000001"}}}
}
func TestPostingBalanceByCurrency(t *testing.T) {
	p := samplePosting()
	x, e := p.Project(true)
	if e != nil || !x.Reversible || x.BlockedReason != "" || x.ID != "J-CASH-3" || x.Status != "POSTED" || x.Version != "1" || x.At != "2024-07-27T23:37:36.123Z" {
		t.Fatal(x, e)
	}
	for i, f := range []func(*Posting){
		func(p *Posting) { p.ID = 0 }, func(p *Posting) { p.Links = nil }, func(p *Posting) { p.LineCount++ },
		func(p *Posting) { p.Entries[0].Currency = "BTC" }, func(p *Posting) { p.Entries[0].Amount = "123" },
		func(p *Posting) { p.Entries[1].Side = "D" }, func(p *Posting) { p.Entries[0].Amount = "0" }, func(p *Posting) { p.Entries[0].Amount = "1e3" },
		func(p *Posting) { p.Entries[0].LedgerKey = "bad key" }, func(p *Posting) { p.ReversedBy = p.ID },
		func(p *Posting) { p.Reverses = 2 }, func(p *Posting) { p.Kind = "REVERSAL" }, func(p *Posting) { p.Kind = "bad" },
	} {
		v := samplePosting()
		f(&v)
		if _, e = v.Project(true); e != ErrRecord {
			t.Fatal(i, v, e)
		}
	}
}
func TestPostingCorrections(t *testing.T) {
	for _, v := range []struct {
		kind, src, block                      string
		cash, allocated, reserved, authorized bool
		prev, next                            int64
	}{
		{"VENUE_FILL", "HEDGE", "UNSUPPORTED", false, false, false, true, 0, 0},
		{"CLIENT_TRADE", "CUSTOMER", "UNSUPPORTED", true, false, false, true, 0, 0},
		{"OPENING", "LEDGER", "UNSUPPORTED", false, false, false, true, 0, 0},
		{"ALLOCATION", "SETTLEMENT", "UNSUPPORTED", false, false, false, true, 0, 0},
		{"REVERSAL", "CORRECTION", "REVERSAL", true, false, false, true, 2, 0},
		{"DEPOSIT", "MOVEMENT", "RESERVED", true, false, true, true, 0, 0},
		{"RECEIPT", "MOVEMENT", "ALLOCATED", true, true, false, true, 0, 0},
		{"RECEIPT", "MOVEMENT", "FORBIDDEN", true, false, false, false, 0, 0},
		{"RECEIPT", "MOVEMENT", "ALREADY_REVERSED", true, false, false, true, 0, 4},
	} {
		p := samplePosting()
		p.Kind, p.Cash, p.Allocated, p.Reserved, p.Reverses, p.ReversedBy = v.kind, v.cash, v.allocated, v.reserved, v.prev, v.next
		x, e := p.Project(v.authorized)
		if e != nil || x.Source != v.src || x.BlockedReason != v.block || x.Reversible ||
			v.next != 0 && (x.Status != "REVERSED" || x.Version != "2" || x.ReversedBy != "J-CASH-4") ||
			v.prev != 0 && x.Reverses != "J-CASH-2" {
			t.Fatal(x, e)
		}
	}
}
