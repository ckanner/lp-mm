package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

const (
	paymentVerifier    = "local-payment"
	correctionVerifier = "local-correction"
	correctionAlias    = "payment-correction"
)

func reversalCommitment(key []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/reversal/v1\n"), key...)))
}

func (x *localScenario) reversalSetup(users []id.Profile) error {
	found := false
	for i := range users {
		u := &users[i]
		if u.Role != id.Operator {
			continue
		}
		if found || u.Organization != issuer || u.Principal != "finance" {
			return errIsolation
		}
		found = true
		u.TradingLead = false
		u.Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "CASH_READ", "CASH_REGISTER",
			"CASH_REVERSE", "REGISTRY_READ", "JOURNAL_READ", "AUDIT_READ", "RISK_READ", "SETTLEMENT_READ"}
	}
	if !found {
		return errIsolation
	}
	return x.prepare([]registry.Command{localChannel("ETHEREUM")})
}

// This importer can supply proof but cannot post, allocate, or reverse.
// Operator actions must go through the normal authenticated operations site.
type localReversalFacts interface {
	ReadOperations(context.Context, ops.Operator, ops.Query) (any, error)
	ReadJournal(context.Context, ops.Operator, string) (books.Journal, error)
	VerifyMovementCorrection(context.Context, string, string, string, string) (postgres.Result, error)
}

type localPayment struct {
	ClientOrderID, Party, External, Version, Network, Currency, Amount, Source, Proof, Reference string
	AtMS                                                                                         int64
}
type reversalTarget struct {
	OperationID, JournalID, Version string
	PostedMS                        int64
}
type localCorrection struct {
	Target               reversalTarget
	Payment              localPayment
	Correction, Operator string
}

// Only the private descriptor reader advances this state, after commit.
// Remember the sealed source alias, never a submitted target or raw reference.
type reversalPeer struct {
	paidMS, afterMS int64
	counter         string
	source          ops.CashEvent
	target          reversalTarget
	authorized      bool
}

func observedPayment(ms int64) localPayment {
	return localPayment{"demo-only", "client", "alpha-demo", "1", "ETHEREUM", "USDT", materials().SyntheticDeal.Amount,
		"user-credit", "payment", strings.Repeat("a", 64), ms}
}

var errReversalScope = errors.New("local payment scope mismatch")

func (r *localSites) acceptReversal(ctx context.Context, n materialNote, now time.Time) (string, error) {
	p := r.peer.reversal
	a := r.approval
	day := reconDay(now, reconZone)
	issued := time.UnixMilli(n.IssuedMS)
	if n.Run != r.peer.run || n.Entity != issuer || a.Entity != issuer || len(a.Sources) != 1 ||
		issued.After(now) || !now.Before(issued.Add(30*time.Second)) || issued.UnixMicro() < a.FromUS || now.UnixMicro() >= a.UntilUS ||
		day == "" || reconDay(issued, reconZone) != day || n.IssuedMS < p.afterMS ||
		r.client.Settlement == "" || r.client.Unallocated == "" || r.client.Unallocated == r.client.Settlement ||
		p.paidMS != 0 && (r.client.Unallocated != p.counter || reconDay(time.UnixMilli(p.paidMS), reconZone) != day) {
		return "DENIED", nil
	}
	src := a.Sources[0]
	if src.ExternalID != "alpha-demo" || src.Inventory != "inventory" || src.Venue != "alpha" || src.Account != "demo" ||
		src.Instrument != symbol || src.Revision != 1 || src.Enabled != "true" {
		return "DENIED", nil
	}
	var reply string
	var err error
	switch n.Purpose {
	case "PAYMENT_RECEIPT":
		reply, err = r.recordLocalPayment(ctx, n, day)
	case "REVERSAL_TARGET":
		reply, err = p.bindOriginal(ctx, r.source, n, now)
	case "REVERSAL_PROOF":
		reply, err = p.verifyOriginal(ctx, r.source, n)
	default:
		return "DENIED", nil
	}
	// A rollback failure or unknown commit must terminate the rehearsal.
	if err == errReversalScope {
		return "DENIED", nil
	}
	return reply, err
}

func (r *localSites) recordLocalPayment(ctx context.Context, n materialNote, day string) (string, error) {
	p := r.peer.reversal
	var d localPayment
	if p.target.JournalID != "" || !materialDocument(n.Document, &d) || d != observedPayment(d.AtMS) ||
		d.AtMS <= 0 || d.AtMS > n.IssuedMS || reconDay(time.UnixMilli(d.AtMS), reconZone) != day ||
		p.paidMS != 0 && p.paidMS != d.AtMS {
		return "DENIED", nil
	}
	src := r.approval.Sources[0]
	leg := mv.Leg{LegID: "in", ExternalID: d.External, ExternalVersion: d.Version, LedgerKey: src.Inventory, Channel: d.Network,
		Network: d.Network, Currency: d.Currency, Amount: d.Amount, Reference: d.Reference, Proof: d.Proof, Source: d.Source}
	at := time.UnixMilli(d.AtMS).UTC()
	v := mv.Verification{Entity: issuer, Verifier: paymentVerifier, Kind: "RECEIPT", Party: d.Party,
		Legs: []mv.Evidence{{Leg: leg, Counter: r.client.Unallocated, OccurredAt: at.Format(mv.Stamp)}}}
	sealed, err := v.Seal()
	if err != nil {
		return "DENIED", nil
	}
	var result postgres.Result
	err = r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		s := orders.Scope{Entity: issuer, Institution: d.Party, Subject: d.Party, Actor: paymentVerifier, Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true}
		o, e := f.LookupOrder(ctx, s, d.ClientOrderID)
		if e == orders.ErrMissing {
			return errReversalScope
		}
		if e != nil {
			return e
		}
		deal := materials().SyntheticDeal
		if o.ClientOrderID != d.ClientOrderID || o.Pair != symbol || o.Side != "BUY" || o.Quantity != deal.Lot ||
			o.Price != deal.Price || o.Amount != d.Amount || !orders.ValidID(o.OrderID) || !orders.ValidID(o.FillID) ||
			o.FilledAt.UnixMicro() < src.SpecUS || o.FilledAt.After(at) || reconDay(o.FilledAt, reconZone) != day {
			return errReversalScope
		}
		result, e = f.VerifyMovement(ctx, v)
		if e != nil {
			return e
		}
		// Both original and replay return the immutable occurrence time in microseconds.
		if result.ID != at.UnixMicro() || result.Replay != (p.paidMS != 0) {
			return errIsolation
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if result.Replay {
		return "REPLAY", nil
	}
	p.paidMS, p.afterMS = d.AtMS, n.IssuedMS
	p.counter, p.source = r.client.Unallocated, sealed.Cash()
	return "RECORDED", nil
}

// Bind the posted receipt, not a journal number chosen by an operator.
// An unregistered receipt is absent from cash-events on upgraded databases.
func (p *reversalPeer) bindOriginal(ctx context.Context, source localSource, n materialNote, now time.Time) (string, error) {
	var d struct{ ClientOrderID, Proof string }
	if p.paidMS == 0 || p.authorized || !materialDocument(n.Document, &d) || d.ClientOrderID != "demo-only" || d.Proof != p.source.Proof {
		return "DENIED", nil
	}
	var target reversalTarget
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		var e error
		target, e = p.readOriginal(ctx, f, "", n.IssuedMS)
		return e
	})
	if err != nil {
		return "", err
	}
	if p.target.JournalID != "" && p.target != target {
		return "DENIED", nil
	}
	p.target, p.afterMS = target, now.UnixMilli()
	raw, _ := json.Marshal(target)
	return "BOUND " + string(raw), nil
}

func (p *reversalPeer) readOriginal(ctx context.Context, f localReversalFacts, correction string, issuedMS int64) (reversalTarget, error) {
	var empty reversalTarget
	s := ops.Operator{Entity: issuer, Actor: correctionVerifier, Role: "ops-reader", Revision: 1, AllParties: true, AllAccounts: true,
		Grants: []string{"CASH_READ", "JOURNAL_READ"}}
	x := p.source
	raw, err := f.ReadOperations(ctx, s, ops.Query{Resource: "cash-events", ID: x.Party, Limit: 2})
	if err != nil {
		return empty, err
	}
	page, ok := raw.(ops.CashPage)
	if !ok || page.NextCursor != "" || len(page.Sources) != 1 || len(page.Journal) != 1 {
		return empty, errReversalScope
	}
	j := page.Journal[0]
	evidence := ops.Evidence{ID: x.EventID, Entity: issuer, Account: x.Account, Party: x.Party, Statement: x.Statement, Line: x.Line,
		Proof: x.Proof, Asset: x.Asset, Scale: amount.CashScale(x.Asset), Amount: x.Amount, Direction: x.Direction, Purpose: x.Purpose,
		At: x.At, Related: j.ID, Correction: correction}
	want := ops.Journal{ID: j.ID, Source: x.EventID, OperationID: j.OperationID, Actor: "finance", Reason: j.Reason, At: j.At, Proof: x.Proof,
		Version: "1", Amount: x.Amount, Asset: x.Asset, Debit: x.Account, Credit: p.counter}
	at, parse := time.Parse(mv.Stamp, j.At)
	if page.Sources[0] != evidence || j != want || !strings.HasPrefix(j.ID, "J-CASH-") || !orders.ValidID(j.OperationID) ||
		!mv.ValidReason(j.Reason) || parse != nil || at.Format(mv.Stamp) != j.At || at.UnixMilli() < p.paidMS || at.UnixMilli() > issuedMS {
		return empty, errReversalScope
	}
	book, err := f.ReadJournal(ctx, s, j.ID)
	if err != nil {
		return empty, err
	}
	// The read-only projection tests ALLOCATED, RESERVED and prior reversal
	// before FORBIDDEN. A held receipt must never be approved for reversal.
	debit := books.Entry{LedgerKey: x.Account, Category: "VENUE", Currency: x.Asset, Side: "D", Amount: x.Amount}
	credit := books.Entry{LedgerKey: p.counter, Category: "CLIENT", Currency: x.Asset, Side: "C", Amount: "-" + x.Amount}
	link := books.Link{Type: "OPERATION", Reference: j.OperationID, Party: x.Party}
	if book.ID != j.ID || book.Kind != x.Purpose || book.Status != "POSTED" || book.Source != "MOVEMENT" || book.Version != j.Version ||
		book.Reversible || book.BlockedReason != "FORBIDDEN" || book.Reverses != "" || book.ReversedBy != "" ||
		book.NextLinkCursor != "" || !slices.Contains(book.Links, link) ||
		len(book.Entries) != 2 || !slices.Contains(book.Entries, debit) || !slices.Contains(book.Entries, credit) {
		return empty, errReversalScope
	}
	return reversalTarget{j.OperationID, j.ID, j.Version, at.UnixMilli()}, nil
}

func (p *reversalPeer) verifyOriginal(ctx context.Context, source localSource, n materialNote) (string, error) {
	var d localCorrection
	want := localCorrection{p.target, observedPayment(p.paidMS), correctionAlias, "finance"}
	if p.target.JournalID == "" || !materialDocument(n.Document, &d) || d != want {
		return "DENIED", nil
	}
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		// VerifyMovementCorrection locks the original claim. Revalidate the
		// source and both lines under that lock, including on a replay.
		got, e := f.VerifyMovementCorrection(ctx, issuer, correctionVerifier, p.target.JournalID, correctionAlias)
		if e != nil {
			return e
		}
		if got.ID <= 0 || fmt.Sprintf("J-CASH-%d", got.ID) != p.target.JournalID || got.Replay != p.authorized {
			return errIsolation
		}
		actual, e := p.readOriginal(ctx, f, correctionAlias, n.IssuedMS)
		if e != nil {
			return e
		}
		if actual != p.target {
			return errReversalScope
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if p.authorized {
		return "REPLAY", nil
	}
	p.authorized = true
	return "AUTHORIZED", nil
}
