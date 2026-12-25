//go:build simulation

package bootstrap

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func (p *reversalProbe) invalid(n materialNote) {
	p.t.Helper()
	before, tx := *p.r.peer.reversal, p.transactions
	answer, e := p.r.acceptReversal(p.t.Context(), n, p.now)
	if e != nil || answer != "DENIED" || before != *p.r.peer.reversal || p.transactions != tx {
		p.t.Fatal("rejected material reached the database or changed state", n.Purpose)
	}
}

// Change one value without inadvertently invalidating JSON key order.
func (p *reversalProbe) alterDocument(purpose, doc string, count int) {
	p.t.Helper()
	fields := regexp.MustCompile(`"\w+":("[^"]*"|[0-9]+)`).FindAllStringSubmatchIndex(doc, -1)
	if len(fields) != count {
		p.t.Fatal("untested scalar")
	}
	for _, m := range fields {
		old := doc[m[2]:m[3]]
		changed := `"other"`
		if old[0] != '"' {
			n, err := strconv.ParseInt(old, 10, 64)
			checkLocal(p.t, err)
			changed = strconv.FormatInt(n+1, 10)
		} else if old == `"3503.5"` {
			changed = `"3503.50"`
		}
		p.invalid(p.note(purpose, doc[:m[2]]+changed+doc[m[3]:]))
	}
	for _, bad := range []string{"", "{}", " " + doc, doc + " ", doc + "{}", doc[:len(doc)-1] + `,"Other":"x"}`,
		strings.Replace(doc, `"Proof":"payment"`, `"Proof":"payment","Proof":"payment"`, 1),
		strings.Replace(doc, `"Proof":"payment"`, `"proof":"payment"`, 1)} {
		p.invalid(p.note(purpose, bad))
	}
}

func TestReversalDocuments(t *testing.T) {
	p := reversalFixture(t)
	// A shifted AtMS is valid for a new observation. A replay must retain it.
	p.record()
	p.alterDocument("PAYMENT_RECEIPT", p.payment(), 11)
	p.alterDocument("REVERSAL_TARGET", sampleTarget, 2)
	p.invalid(p.note("REVERSAL_TARGET", p.target()))
	p.invalid(p.note("REVERSAL_PROOF", p.correction()))
	p.invalid(p.note("REVERSAL_PROOF", strings.Replace(p.correction(), p.target(), `{"OperationID":"","JournalID":"","Version":"","PostedMS":0}`, 1)))
	p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
	p.alterDocument("REVERSAL_PROOF", p.correction(), 17)
	for _, purpose := range []string{"REVERSAL_PROOF ", "VENUE_PROOF", "RESUME_PROOF", "RECON_CORRECTION", "SETTLEMENT_PAIR"} {
		p.invalid(p.note(purpose, p.correction()))
	}
	p.invalid(p.note("PAYMENT_RECEIPT", p.payment()))
	p.invalid(p.note("REVERSAL_PROOF", p.target()))
	old := p.note("REVERSAL_PROOF", p.correction())
	old.IssuedMS--
	p.invalid(old)
	p.r.client.Unallocated = "other-client"
	p.invalid(p.note("REVERSAL_PROOF", p.correction()))
}

func TestReversalScope(t *testing.T) {
	for i, alter := range []func(*reversalProbe, *materialNote){
		func(_ *reversalProbe, n *materialNote) { n.Run = "another" },
		func(_ *reversalProbe, n *materialNote) { n.Entity = "other" },
		func(_ *reversalProbe, n *materialNote) { n.IssuedMS++ },
		func(_ *reversalProbe, n *materialNote) { n.IssuedMS -= 8000 },
		func(p *reversalProbe, _ *materialNote) { p.now = p.now.Add(30 * time.Second) },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Entity = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.FromUS = p.now.UnixMicro() + 1 },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.UntilUS = p.now.UnixMicro() },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources = nil },
		func(p *reversalProbe, _ *materialNote) {
			p.r.approval.Sources = append(p.r.approval.Sources, p.r.approval.Sources[0])
		},
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].ExternalID = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Inventory = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Venue = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Account = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Instrument = "other" },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Revision++ },
		func(p *reversalProbe, _ *materialNote) { p.r.approval.Sources[0].Enabled = "false" },
		func(p *reversalProbe, _ *materialNote) { p.r.client.Unallocated = "" },
		func(p *reversalProbe, _ *materialNote) { p.r.client.Settlement = "" },
		func(p *reversalProbe, _ *materialNote) { p.r.client.Unallocated = p.r.client.Settlement },
		func(p *reversalProbe, _ *materialNote) { p.r.client.Unallocated = "bad counter" },
		func(p *reversalProbe, n *materialNote) {
			p.paid = p.now.Add(time.Millisecond)
			n.Document = p.payment()
		},
		func(p *reversalProbe, n *materialNote) {
			p.paid = p.now.Add(-8 * time.Second)
			n.Document = p.payment()
		},
		func(p *reversalProbe, n *materialNote) { p.paid = time.Unix(0, 0); n.Document = p.payment() },
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			p := reversalFixture(t)
			n := p.note("PAYMENT_RECEIPT", p.payment())
			alter(p, &n)
			p.invalid(n)
		})
	}
	p := reversalFixture(t)
	p.record()
	p.now = p.now.Add(24 * time.Hour)
	p.r.approval.UntilUS = p.now.Add(time.Second).UnixMicro()
	p.invalid(p.note("REVERSAL_TARGET", sampleTarget))
}

func TestReversalTrade(t *testing.T) {
	for _, alter := range []func(*orders.Receipt){
		func(o *orders.Receipt) { o.ClientOrderID = "other" },
		func(o *orders.Receipt) { o.Pair = "BTC/USD" },
		func(o *orders.Receipt) { o.Side = "SELL" },
		func(o *orders.Receipt) { o.Quantity = "0.051" },
		func(o *orders.Receipt) { o.Price = "70000" },
		func(o *orders.Receipt) { o.Amount = "3503.51" },
		func(o *orders.Receipt) { o.OrderID = "" },
		func(o *orders.Receipt) { o.FillID = "" },
		func(o *orders.Receipt) { o.FilledAt = o.FilledAt.Add(2 * time.Microsecond) },
		func(o *orders.Receipt) { o.FilledAt = o.FilledAt.Add(-3 * time.Second) },
	} {
		p := reversalFixture(t)
		alter(&p.orderReceipt)
		p.expect("PAYMENT_RECEIPT", p.payment(), "DENIED")
		if p.trace != "lookup" || p.commits != 0 || p.r.peer.reversal.paidMS != 0 {
			t.Fatal("payment without the matching historical trade")
		}
	}
	p := reversalFixture(t)
	p.r.approval.Sources[0].SpecUS = p.now.Add(-10 * time.Second).UnixMicro()
	p.orderReceipt.FilledAt = p.now.Add(-8 * time.Second)
	p.expect("PAYMENT_RECEIPT", p.payment(), "DENIED")
	p.orderReceipt.FilledAt = p.paid
	p.record()
}

func TestReversalOriginal(t *testing.T) {
	for i, alter := range []func(*reversalProbe){
		func(p *reversalProbe) { p.shapeInvalid = true },
		func(p *reversalProbe) { p.page.NextCursor = "more" },
		func(p *reversalProbe) { p.page.Sources = nil },
		func(p *reversalProbe) { p.page.Sources = append(p.page.Sources, p.page.Sources[0]) },
		func(p *reversalProbe) { p.page.Journal = nil },
		func(p *reversalProbe) { p.page.Journal = append(p.page.Journal, p.page.Journal[0]) },
		func(p *reversalProbe) { p.page.Sources[0].Statement = "another" },
		func(p *reversalProbe) { p.page.Sources[0].At = p.now.Format(mv.Stamp) },
		func(p *reversalProbe) { p.page.Sources[0].Entity = "another" },
		func(p *reversalProbe) { p.page.Sources[0].Account = "another" },
		func(p *reversalProbe) { p.page.Sources[0].Correction = "payment-correction" },
		func(p *reversalProbe) { p.page.Sources[0].Proof = "another" },
		func(p *reversalProbe) { p.page.Sources[0].Amount = "3503" },
		func(p *reversalProbe) { p.page.Sources[0].Related = "J-CASH-29" },
		func(p *reversalProbe) { p.page.Journal[0].Actor = "other" },
		func(p *reversalProbe) { p.page.Journal[0].Source = "another" },
		func(p *reversalProbe) { p.page.Journal[0].Credit = "posted-client" },
		func(p *reversalProbe) { p.page.Journal[0].Debit = "other" },
		func(p *reversalProbe) { p.page.Journal[0].Proof = "another" },
		func(p *reversalProbe) { p.page.Journal[0].Version = "2" },
		func(p *reversalProbe) { p.page.Journal[0].Reason = "" },
		func(p *reversalProbe) { p.page.Journal[0].Reverses = "J-CASH-1" },
		func(p *reversalProbe) { p.page.Journal[0].OperationID = "" },
		func(p *reversalProbe) { p.page.Journal[0].ID = "J-27"; p.page.Sources[0].Related = "J-27" },
		func(p *reversalProbe) { p.page.Journal[0].At = "invalid" },
		func(p *reversalProbe) { p.page.Journal[0].At = p.paid.Add(-time.Millisecond).Format(mv.Stamp) },
		func(p *reversalProbe) { p.page.Journal[0].At = p.now.Add(time.Millisecond).Format(mv.Stamp) },
		func(p *reversalProbe) { p.book.ID = "J-CASH-28" },
		func(p *reversalProbe) { p.book.Kind = "DELIVERY" },
		func(p *reversalProbe) { p.book.Status = "REVERSED" },
		func(p *reversalProbe) { p.book.Source = "LEDGER" },
		func(p *reversalProbe) { p.book.Version = "2" },
		func(p *reversalProbe) { p.book.Reversible = true },
		func(p *reversalProbe) { p.book.BlockedReason = "RESERVED" },
		func(p *reversalProbe) { p.book.BlockedReason = "ALLOCATED" },
		func(p *reversalProbe) { p.book.ReversedBy = "J-CASH-28" },
		func(p *reversalProbe) { p.book.Reverses = "J-CASH-11" },
		func(p *reversalProbe) { p.book.NextLinkCursor = "more" },
		func(p *reversalProbe) { p.book.Links[1].Party = "another" },
		func(p *reversalProbe) { p.book.Links[1].Reference = "other" },
		func(p *reversalProbe) { p.book.Entries[0].Amount = "3503.4" },
		func(p *reversalProbe) { p.book.Entries[1].LedgerKey = "other" },
		func(p *reversalProbe) { p.book.Entries = append(p.book.Entries, books.Entry{}) },
	} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			p := reversalFixture(t)
			p.record()
			alter(p)
			p.expect("REVERSAL_TARGET", sampleTarget, "DENIED")
			if p.r.peer.reversal.target.JournalID != "" || p.commits != 1 {
				t.Fatal("wrong original was bound")
			}
		})
	}
}

func TestReversalUnderLock(t *testing.T) {
	p := reversalFixture(t)
	p.bind()
	// A different operation with the same legs, even if both projections
	// change consistently, cannot replace a previously bound target.
	p.page.Journal[0].OperationID = "register-50"
	p.book.Links[1].Reference = "register-50"
	p.expect("REVERSAL_TARGET", sampleTarget, "DENIED")
	p.expect("REVERSAL_PROOF", p.correction(), "DENIED")
	if p.trace != "lockcashbook" || p.r.peer.reversal.authorized {
		t.Fatal("changed binding accepted")
	}
	for _, alter := range []func(*reversalProbe){
		func(p *reversalProbe) { p.page.Journal[0].At = p.now.Format(mv.Stamp) },
		func(p *reversalProbe) { p.approvalInTx = "other" },
		func(p *reversalProbe) { p.approvalInTx = "" },
		func(p *reversalProbe) { p.page.Sources[0].Party = "other" },
		func(p *reversalProbe) { p.book.BlockedReason = "ALLOCATED" },
		func(p *reversalProbe) { p.book.BlockedReason = "ALREADY_REVERSED" },
		func(p *reversalProbe) { p.book.Entries[1].Amount = "-3500" },
		func(p *reversalProbe) { p.page.Journal = append(p.page.Journal, ops.Journal{Reverses: "J-CASH-27"}) },
	} {
		p := reversalFixture(t)
		p.bind()
		alter(p)
		p.expect("REVERSAL_PROOF", p.correction(), "DENIED")
		if p.r.peer.reversal.authorized || p.commits != 2 || !strings.HasPrefix(p.trace, "lockcash") {
			t.Fatal("evidence committed despite drift")
		}
	}
}

func (p *reversalProbe) abort(purpose, doc string, want error) {
	p.t.Helper()
	prev, commits := *p.r.peer.reversal, p.commits
	reply, e := p.r.acceptReversal(p.t.Context(), p.note(purpose, doc), p.now)
	if !errors.Is(e, want) || reply != "" || prev != *p.r.peer.reversal || p.commits != commits {
		p.t.Fatal("provisional success escaped a failed transaction", purpose, p.fail)
	}
}
func TestReversalFailures(t *testing.T) {
	for _, fail := range []string{"lookup", "verify", "commit"} {
		p := reversalFixture(t)
		p.fail = fail
		want := errStep
		if fail == "commit" {
			want = postgres.ErrCommitUnknown
		}
		p.abort("PAYMENT_RECEIPT", p.payment(), want)
	}
	for _, fail := range []string{"lock", "cash", "book", "commit"} {
		p := reversalFixture(t)
		p.record()
		p.fail = fail
		want := errStep
		if fail == "commit" {
			want = postgres.ErrCommitUnknown
		}
		if fail != "lock" {
			p.abort("REVERSAL_TARGET", sampleTarget, want)
		}
		p.fail = ""
		p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
		p.fail = fail
		p.abort("REVERSAL_PROOF", p.correction(), want)
	}
	p := reversalFixture(t)
	p.paymentResult.ID++
	p.abort("PAYMENT_RECEIPT", p.payment(), errIsolation)
	p.paymentResult = postgres.Result{ID: p.paid.UnixMicro(), Replay: true}
	p.abort("PAYMENT_RECEIPT", p.payment(), errIsolation)
	p.paymentResult.Replay = false
	p.record()
	p.paymentResult.ID++
	p.abort("PAYMENT_RECEIPT", p.payment(), errIsolation)
	p.paymentResult.Replay = false
	p.abort("PAYMENT_RECEIPT", p.payment(), errIsolation)
	p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
	p.correctionResult.ID++
	p.abort("REVERSAL_PROOF", p.correction(), errIsolation)
	p.correctionResult = postgres.Result{ID: 27, Replay: true}
	p.abort("REVERSAL_PROOF", p.correction(), errIsolation)
	p.correctionResult.Replay = false
	p.fail = "rollback"
	p.book.BlockedReason = "ALLOCATED"
	p.abort("REVERSAL_PROOF", p.correction(), errStep)
}
