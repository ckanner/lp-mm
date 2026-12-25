//go:build simulation

package bootstrap

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

type reconSheet struct {
	reconCut
	Venue, Account, Cursor, Pair, ClientID                string
	State, Side, Quantity, Filled, RemoteID               string
	TradeID, OrderID, TradeQuantity, Price, Fee, FeeAsset string
	ExecutedUS                                            int64
	BTCAvailable, BTCFrozen, USDTAvailable, USDTFrozen    string
}

// Authenticate every field of the statement against the one approved
// synthetic case. The observed values below come from this signed document,
// never from a projection of recon_cuts or the current inventory.
func (v *venuePeer) compareVenue(ctx context.Context, source localSource, document, day string) (string, error) {
	c := v.recon.cut
	d := materials().SyntheticDeal
	var x reconSheet
	want := reconSheet{reconCut{c.ID, c.At.UnixMicro(), day},
		"alpha", "demo", "venue-statement", symbol, v.sending.ClientID,
		"PARTIAL", "BUY", d.Lot, d.Filled, "sim-39-1",
		"sim-39-1-1", v.sending.ClientID, d.Filled, d.Spot, "0", "NONE", v.fill.At.UnixMicro(),
		d.Stated, "0", d.Free[1], d.Held}
	if !materialDocument(document, &x) || x != want {
		return "DENIED", nil
	}
	sheet := x.sheet()
	var batch reconBatch
	err := source.change(ctx, func(ctx context.Context, f localFacts) error {
		r, err := f.RunRecon(ctx, recon.Request{Entity: issuer, Reference: reconRef, Actor: reconActor, Owner: reconOwner, CutID: x.CutID, Sheets: []recon.Sheet{sheet}})
		if err != nil {
			return err
		}
		if r.ID <= 0 || r.Cut != c || r.Reference != reconRef || r.Actor != reconActor || r.Owner != reconOwner ||
			len(r.Cursors) != 1 || r.Cursors[0] != (recon.Cursor{Source: sheet.Source, Cursor: x.Cursor}) ||
			len(r.Findings) != 1 || !soleVenueDifference(r.Findings[0]) {
			return errIsolation
		}
		id := strconv.FormatInt(r.ID, 10)
		batch = reconBatch{"B-" + id, "D-" + id + "-1", "1"}
		return nil
	})
	if err != nil {
		return "", err
	}
	v.recon.batch = batch
	v.next, v.afterMS = "RECON_CORRECTION", time.Now().UnixMilli()
	b, _ := json.Marshal(batch)
	return "BATCH " + string(b), nil
}

func soleVenueDifference(d recon.Finding) bool {
	return d.ID == 1 && d.Version == 1 && d.Check == recon.Stock && d.Trace == "inventory" &&
		d.Source == (recon.Source{Venue: "alpha", Account: "demo"}) &&
		d.Key == (recon.Key{Kind: "BALANCE", Asset: "BTC", Reference: "BTC", Field: "AVAILABLE"}) &&
		d.Expected == "2.02" && d.Observed == "2.03" && d.Difference == "0.01" && d.Reason == "DIFFERENCE"
}

func (x reconSheet) sheet() recon.Sheet {
	s := recon.Sheet{Entity: issuer, Source: recon.Source{Venue: x.Venue, Account: x.Account}, Cursor: x.Cursor, CutUS: x.CutUS}
	add := func(kind, asset, ref, field, value string) {
		s.Rows = append(s.Rows, recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: ref, Field: field}, Value: value})
	}
	add("ORDER", x.Pair, x.ClientID, "STATE", x.State)
	add("ORDER", x.Pair, x.ClientID, "SIDE", x.Side)
	add("ORDER", x.Pair, x.ClientID, "QUANTITY", x.Quantity)
	add("ORDER", x.Pair, x.ClientID, "FILLED", x.Filled)
	add("ORDER", x.Pair, x.ClientID, "REMOTE_ID", x.RemoteID)
	add("FILL", x.Pair, x.TradeID, "ORDER_ID", x.OrderID)
	add("FILL", x.Pair, x.TradeID, "QUANTITY", x.TradeQuantity)
	add("FILL", x.Pair, x.TradeID, "PRICE", x.Price)
	add("FILL", x.Pair, x.TradeID, "FEE", x.Fee)
	add("FILL", x.Pair, x.TradeID, "FEE_ASSET", x.FeeAsset)
	add("FILL", x.Pair, x.TradeID, "EXECUTED_US", strconv.FormatInt(x.ExecutedUS, 10))
	add("BALANCE", "BTC", "BTC", "AVAILABLE", x.BTCAvailable)
	add("BALANCE", "BTC", "BTC", "FROZEN", x.BTCFrozen)
	add("BALANCE", "USDT", "USDT", "AVAILABLE", x.USDTAvailable)
	add("BALANCE", "USDT", "USDT", "FROZEN", x.USDTFrozen)
	return s
}
