package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

const (
	reconActor = "local-recon"
	reconOwner = "finance"
	reconRef   = "venue-close"
	reconZone  = "Asia/Hong_Kong"
)

// The private reader may supply authenticated material. Only a separately
// authorized operator can explain the discrepancy through the existing API.
type localReconFacts interface {
	TrustReconScope(context.Context, board.SignedScope) (postgres.Result, error)
	TrustReconCorrection(context.Context, board.Correction) (postgres.Result, error)
}

func reconCommitment(key []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/recon/v1\n"), key...)))
}

// Only the descriptor reader accesses this state. The regular scheduler
// keeps observing the venue and making its own, separately named cuts.
type venueReconciliation struct {
	started    bool
	cut        recon.Cut
	batch      reconBatch
	correction int64
}

type reconScope struct {
	Day, Zone                        string
	NoBanks                          bool
	Venue, Account, BTC, USDT, Proof string
}

type reconCut struct {
	CutID, CutUS int64
	Day          string
}

type reconBatch struct {
	Batch, FindingID, Version string
}

type reconCorrection struct {
	Batch, FindingID, ExpectedVersion, Venue, Account             string
	Asset, Reference, Field, Observed, Corrected, Proof, Operator string
}

func reconDay(at time.Time, zone string) string {
	location, err := time.LoadLocation(zone)
	if err != nil {
		return ""
	}
	return at.In(location).Format(time.DateOnly)
}

func (v *venuePeer) acceptRecon(ctx context.Context, source localSource, n materialNote, now time.Time, untilUS int64) (string, error) {
	day := reconDay(now, reconZone)
	if day == "" || day != reconDay(time.UnixMilli(n.IssuedMS), reconZone) ||
		day != reconDay(time.UnixMicro(v.sending.FilledUS), reconZone) || day != reconDay(v.fill.At, reconZone) {
		return "DENIED", nil
	}
	switch v.next {
	case "RECON_CUT":
		return v.captureVenue(ctx, source, n, day, untilUS)
	case "RECON_SHEET":
		return v.compareVenue(ctx, source, n.Document, day)
	case "RECON_CORRECTION":
		return v.recon.correct(ctx, source, n.Document)
	}
	return "DENIED", nil
}

func (v *venuePeer) captureVenue(ctx context.Context, source localSource, n materialNote, day string, untilUS int64) (string, error) {
	var x reconScope
	if !materialDocument(n.Document, &x) || x != (reconScope{day, reconZone, true, "alpha", "demo", "0", "0", "recon-scope"}) {
		return "DENIED", nil
	}
	approved := board.SignedScope{Entity: issuer, Verifier: reconActor, Proof: x.Proof, Zone: x.Zone, Day: x.Day, NoBanks: x.NoBanks, Limits: []board.Tolerance{
		{Code: recon.Stock, Venue: x.Venue, Account: x.Account, Asset: "BTC", Amount: x.BTC},
		{Code: recon.Stock, Venue: x.Venue, Account: x.Account, Asset: "USDT", Amount: x.USDT},
	}}
	var c recon.Cut
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		s, err := f.TrustReconScope(ctx, approved)
		if err != nil {
			return err
		}
		if s.ID <= 0 || s.Replay {
			return errIsolation
		}
		c, err = f.CaptureRecon(ctx, recon.Capture{Entity: issuer, Reference: reconRef, Actor: reconActor, Owner: reconOwner, Zone: x.Zone})
		if err != nil {
			return err
		}
		if c.ID <= 0 || c.Entity != issuer || c.Zone != x.Zone || c.Snapshot == "" ||
			c.At.UnixMilli() < n.IssuedMS || c.At.UnixMicro() >= untilUS || reconDay(c.At, c.Zone) != day ||
			c.LastTrade <= 0 || "O"+strconv.FormatInt(c.LastTrade, 10) != v.sending.OrderID ||
			c.LastFill <= 0 || c.LastJournal <= 0 || c.LastEvent <= 0 || c.LastAllocation != 0 {
			return errIsolation
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	v.recon.cut = c
	v.next, v.afterMS = "RECON_SHEET", time.Now().UnixMilli()
	b, _ := json.Marshal(reconCut{c.ID, c.At.UnixMicro(), day})
	return "CUT " + string(b), nil
}

func (r *venueReconciliation) correct(ctx context.Context, source localSource, document string) (string, error) {
	var x reconCorrection
	b := r.batch
	want := reconCorrection{b.Batch, b.FindingID, b.Version, "alpha", "demo", "BTC", "inventory", "AVAILABLE", "2.03", "2.02", "recon-corrected", reconOwner}
	if !materialDocument(document, &x) || x != want {
		return "DENIED", nil
	}
	proof := board.Correction{Entity: issuer, Verifier: reconActor, Proof: x.Proof, Batch: x.Batch, FindingID: x.FindingID, ExpectedVersion: x.ExpectedVersion,
		Venue: x.Venue, Account: x.Account, Asset: x.Asset, Reference: x.Reference, Field: x.Field, Observed: x.Observed, Corrected: x.Corrected}
	var result postgres.Result
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		var err error
		result, err = f.TrustReconCorrection(ctx, proof)
		if err != nil {
			return err
		}
		if result.ID <= 0 || result.Replay != (r.correction != 0) || result.Replay && result.ID != r.correction {
			return errIsolation
		}
		return nil
	})
	if err == postgres.ErrInvalid {
		return "DENIED", nil
	}
	if err != nil {
		return "", err
	}
	if result.Replay {
		return "REPLAY", nil
	}
	r.correction = result.ID
	return "CORRECTED", nil
}
