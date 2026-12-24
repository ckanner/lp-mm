package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	venueActor  = "local-venue"
	venueProof  = "verified-partial"
	venueIntent = "demo-only"
)

// Keep report application and cancellation out of the material interface.
// Only the independently authorized operator may review an imported proof.
type venueFacts interface {
	LookupOrder(context.Context, orders.Scope, string) (orders.Receipt, error)
	LockPosition(context.Context, risk.Key) (risk.Position, error)
	ReserveHedge(context.Context, postgres.HedgeRequest) (postgres.HedgeResult, error)
	ExternalReview(context.Context, string, string) (postgres.ExternalSnapshot, error)
	VerifyExternal(context.Context, string, string, string, string, venue.Evidence, []venue.Fill) (postgres.Result, error)
	ReadBalances(context.Context, ops.Operator, books.BalanceQuery) (books.BalancePage, error)
}

func venueCommitment(key []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/venue/v1\n"), key...)))
}

func venueSetup(users []id.Profile, reconciliation bool) {
	for i := range users {
		if users[i].Role == id.Operator {
			users[i].TradingLead = false
			users[i].Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "EXTERNAL_READ", "EXTERNAL_REVIEW", "AUDIT_READ"}
			if reconciliation && users[i].Organization == issuer && users[i].Principal == "finance" {
				users[i].Grants = append(users[i].Grants, "RECON_READ", "RECON_VERIFY")
			}
		}
	}
}

// The descriptor has one reader. Only the stock publisher also uses stock.
// This peer never obtains a remote transport or a generic order callback.
type venuePeer struct {
	stock          venueInventory
	recon          *venueReconciliation
	gate           *hedge.Gate
	check          hedge.CheckWrite
	acquire        func(context.Context, postgres.HedgeRequest) (hedge.Permit, error)
	next, document string
	afterMS        int64
	sending        sendingNote
	order          venue.Order
	route          spot.Route
	sim            *simvenue.Simulator
	report         venue.Evidence
	fill           venue.Fill
}

type sendingNote struct {
	ClientOrderID, OrderID, FillID                                    string
	FilledUS                                                          int64
	ExternalID, ClientID, Venue, Account, Pair, Side, Quantity, Limit string
	Version                                                           int64
	State, Pending                                                    string
	ClaimedUS, WriteUS, EmptyUS                                       int64
	Stats                                                             simvenue.Stats
}

type foundNote struct {
	Sending                                 sendingNote
	Proof, Remote, Status, Filled           string
	AtUS                                    int64
	TradeID, Quantity, Price, Fee, FeeAsset string
	TradeUS, LookupUS, FillsUS              int64
	Stats                                   simvenue.Stats
}

func newVenuePeer() *venuePeer {
	return &venuePeer{next: "VENUE_DISPATCH", document: `{"ClientOrderID":"demo-only"}`}
}

func (r *localSites) acceptVenue(ctx context.Context, n materialNote, now time.Time) (string, error) {
	v := r.peer.venue
	if n.Run != r.peer.run || n.Entity != issuer || r.approval.Entity != issuer ||
		time.UnixMilli(n.IssuedMS).Before(time.UnixMicro(r.approval.FromUS)) || n.IssuedMS < v.afterMS ||
		n.IssuedMS > now.UnixMilli() || now.UnixMicro() >= r.approval.UntilUS ||
		n.Purpose != v.next {
		return "DENIED", nil
	}
	if v.recon != nil && v.recon.started {
		return v.acceptRecon(ctx, r.source, n, now, r.approval.UntilUS)
	}
	if n.Document != v.document {
		return "DENIED", nil
	}
	switch v.next {
	case "VENUE_DISPATCH":
		return v.dispatch(ctx, r, now, n.IssuedMS)
	case "VENUE_LOOKUP":
		return v.lookup(ctx)
	case "VENUE_PROOF":
		return v.verify(ctx, r.source)
	case "VENUE_CHECK":
		return v.confirm(ctx, r.source, n.IssuedMS)
	}
	return "DENIED", nil
}

// Simulator event time advances by 1ms per event. Never release a document
// before the last event it attests, even on a fast in-process round trip.
func (v *venuePeer) reply(ctx context.Context, until time.Time, next, label string, doc any) (string, error) {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
	}
	body, _ := json.Marshal(doc)
	v.document, v.next, v.afterMS = string(body), next, max(until.UnixMilli(), time.Now().UnixMilli())
	return label + " " + v.document, nil
}

func (v *venuePeer) lookup(ctx context.Context) (string, error) {
	e, fills, err := v.route.Recover(ctx, v.sim, v.order)
	if err != nil {
		return "", err
	}
	stats, events := v.sim.Stats(), v.sim.Trace()
	if !venueTrace(events, v.order.Key, true) || stats != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 2, FillQueries: 1}) ||
		e.State != venue.Partial || e.OrderID != "sim-39-1" || e.Filled != fixed(materials().SyntheticDeal.Filled) || e.Reason != "" || len(fills) != 1 {
		return "", errIsolation
	}
	t := fills[0]
	if t.TradeID != "sim-39-1-1" || t.Price != v.order.Limit || t.Fee.Sign() != 0 || t.FeeAsset != "USDT" ||
		t.At != e.At || t.At != events[3].At || events[3].TradeID != t.TradeID || events[3].OrderID != e.OrderID {
		return "", errIsolation
	}
	v.report, v.fill = e, t
	n := foundNote{Sending: v.sending, Proof: venueProof, Remote: e.OrderID, Status: string(e.State), Filled: e.Filled.String(),
		AtUS: e.At.UnixMicro(), TradeID: t.TradeID, Quantity: t.Quantity.String(), Price: t.Price.String(), Fee: t.Fee.String(), FeeAsset: t.FeeAsset,
		TradeUS: t.At.UnixMicro(), LookupUS: events[8].At.UnixMicro(), FillsUS: events[9].At.UnixMicro(), Stats: stats}
	return v.reply(ctx, events[9].At, "VENUE_PROOF", "FOUND", n)
}

func (v *venuePeer) matches(s postgres.ExternalSnapshot) bool {
	o := v.order
	return s.OrderID == v.sending.ExternalID && s.ClientID == o.Key.ClientID && s.Venue == o.Key.Venue && s.Account == o.Key.Account &&
		s.Instrument == o.Key.Pair && s.Side == string(o.Side) && s.Quantity == o.Quantity.String() && s.LimitPrice == o.Limit.String() &&
		!s.Review && len(s.Holds) == 1
}

func (v *venuePeer) unverified(s postgres.ExternalSnapshot) bool {
	d := materials().SyntheticDeal
	return v.matches(s) && s.Version == v.sending.Version && s.State == "SENDING" && s.Pending == d.Lot && s.Filled == "0" &&
		s.Proof == "" && s.VerifiedAt.IsZero() && s.LastReportAt.IsZero() && len(s.Fills) == 0 && len(s.FillProof) == 0 &&
		s.Holds[0] == (hedge.Usage{Asset: "USDT", Held: fixed(d.Cost)})
}

func (v *venuePeer) verify(ctx context.Context, source localSource) (string, error) {
	result := "DENIED"
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		s, err := f.ExternalReview(ctx, issuer, v.sending.ExternalID)
		if err != nil || !v.unverified(s) || s.AsOf.Before(v.report.At) {
			return err
		}
		imported, err := f.VerifyExternal(ctx, issuer, venueActor, s.OrderID, venueProof, v.report, []venue.Fill{v.fill})
		if err != nil {
			return err
		}
		if imported.ID <= 0 || imported.Replay {
			return errIsolation
		}
		result = "VERIFIED"
		return nil
	})
	if err != nil {
		return "", err
	}
	if result == "VERIFIED" {
		v.next = "VENUE_CHECK"
	}
	return result, nil
}

func (v *venuePeer) reviewed(s postgres.ExternalSnapshot) bool {
	t := v.fill
	t.FeeAsset = "" // the proof importer normalizes a zero fee
	d := materials().SyntheticDeal
	return v.matches(s) && s.Version > v.sending.Version && s.State == "PARTIAL" && s.Pending == d.Open && s.Filled == d.Filled &&
		s.Proof == "" && !s.LastReportAt.Before(t.At) && len(s.Fills) == 1 && s.Fills[0] == t &&
		len(s.FillProof) == 1 && s.FillProof[t.TradeID] == venueProof && s.Holds[0] == (hedge.Usage{Asset: "USDT", Held: fixed(d.Held), Spent: fixed(d.Spent)})
}

func venueOrderID(p hedge.Permit) string { return "H-" + strconv.FormatInt(p.OrderID, 10) }
