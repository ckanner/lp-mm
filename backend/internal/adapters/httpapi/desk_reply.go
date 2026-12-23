package httpapi

import (
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	pb "github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

func levelWire(src []orders.Level) []*pb.Level {
	var levels []*pb.Level
	for _, v := range src {
		levels = append(levels, &pb.Level{Quantity: v.Quantity, Price: v.Price})
	}
	return levels
}
func quoteWire(q orders.Quote) *pb.Quote {
	return &pb.Quote{QuoteId: q.QuoteID, Pair: q.Pair, Side: q.Side, Revision: strconv.FormatInt(q.Revision, 10),
		UsedQuantity: q.UsedQuantity, MaxQuantity: q.MaxQuantity, RemainingQuantity: q.RemainingQuantity, Levels: levelWire(q.Levels),
		ExpiresAt: q.ExpiresAt.UTC().Format(wireTime), ServerTime: q.ServerTime.UTC().Format(wireTime)}
}
func receiptWire(r orders.Receipt) *pb.OrderReceipt {
	return &pb.OrderReceipt{ClientOrderId: r.ClientOrderID, OrderId: r.OrderID, FillId: r.FillID, QuoteId: r.QuoteID,
		Pair: r.Pair, Side: r.Side, Price: r.Price, Quantity: r.Quantity, Amount: r.Amount, FilledAt: r.FilledAt.UTC().Format(wireTime),
		UsedQuantity: r.UsedQuantity, RemainingQuantity: r.RemainingQuantity, RemainingLevels: levelWire(r.RemainingLevels), Revision: strconv.FormatInt(r.Revision, 10)}
}
func confirmationFile(r orders.Receipt) ([]byte, error) {
	// Every permitted scalar excludes delimiters, line breaks and formula prefixes.
	if !id.ValidID(r.OrderID) || !id.ValidID(r.ClientOrderID) || !id.ValidID(r.FillID) || !id.ValidID(r.QuoteID) || !validPair(r.Pair) ||
		r.Side != pricing.Buy && r.Side != pricing.Sell || !valueText(r.Quantity) || !valueText(r.Price) || !valueText(r.Amount) || r.FilledAt.IsZero() {
		return nil, orders.ErrInvalid
	}
	const header = "\ufefforderId,clientOrderId,fillId,quoteId,pair,side,quantity,price,amount,filledAt\r\n"
	row := []string{r.OrderID, r.ClientOrderID, r.FillID, r.QuoteID, r.Pair, r.Side, r.Quantity, r.Price, r.Amount, r.FilledAt.UTC().Format(wireTime)}
	return []byte(header + strings.Join(row, ",") + "\r\n"), nil
}

func controlWire(p hedge.ProgressSnapshot) *pb.ControlState {
	c := &pb.ControlState{Scope: "ALL", Revision: strconv.FormatInt(p.Revision, 10), Required: p.Required, Phase: "RUNNING"}
	state := "RUNNING"
	if p.Halted {
		state = "PENDING"
		c.CommandId = p.ID
		c.RequestedAt = p.ChangedAt.UTC().Format(wireTime)
		c.Phase = "STOPPING"
		if p.AllStopped() {
			c.Phase = "STOPPED"
		} else if len(p.Acks) == 0 {
			c.Phase = "RECEIVED"
		}
	}
	for _, name := range p.Required {
		node := &pb.HaltNode{Id: name, State: state}
		for _, a := range p.Acks {
			if p.Halted && a.ID == name && !a.At.Before(p.ChangedAt) {
				node.State = "STOPPED"
				node.At = a.At.UTC().Format(wireTime)
			}
		}
		c.Nodes = append(c.Nodes, node)
	}
	return c
}

func riskWire(r operations.Risk) *pb.RiskSnapshot {
	// Operations alerts, discrepancies and internal references are not a
	// platform contract. Unknown valuations must stay absent, never zero.
	m := &pb.RiskSnapshot{Revision: r.Revision, ServerTime: r.ServerTime, AsOf: r.AsOf, ExpiresAt: r.ExpiresAt,
		Aggregate: &pb.RiskTotal{Asset: r.Aggregate.Asset, Exposure: r.Aggregate.Exposure, Limit: r.Aggregate.Limit}}
	for _, p := range r.Positions {
		row := &pb.RiskPosition{Pair: p.Pair, Net: p.Net, Band: p.Band, Pending: p.Pending, Side: p.Side, Sendable: p.Sendable, AveragePrice: p.AveragePrice,
			Realized: p.Realized, Unrealized: p.Unrealized, Limit: p.Limit, Reason: p.Reason, Since: p.Since, DueAt: p.DueAt}
		if p.ExternalOrderID != "" {
			row.ExternalOrderId = proto.String(p.ExternalOrderID)
		}
		m.Positions = append(m.Positions, row)
	}
	for _, b := range r.Balances {
		m.Balances = append(m.Balances, &pb.RiskBalance{Asset: b.Asset, Net: b.Net, Bank: b.Bank, Venue: b.Venue, Broker: b.Broker, Margin: b.Margin, Custody: b.Custody, Client: b.Client})
	}
	return m
}

func ladderWire(x desk.Ladder) *pb.Ladder {
	pack := func(rows []desk.Point) []*pb.LadderLevel {
		var out []*pb.LadderLevel
		for _, v := range rows {
			out = append(out, &pb.LadderLevel{Quantity: v.Quantity, Price: v.Price, Indicative: v.Indicative})
		}
		return out
	}
	return &pb.Ladder{Pair: x.Pair, Serial: x.Serial, Source: x.Source, ServerTime: x.At.UTC().Format(wireTime), ExpiresAt: x.Until.UTC().Format(wireTime),
		Buy: pack(x.Buy), Sell: pack(x.Sell), ManualAllowed: x.ManualAllowed, MaxDeviationBps: x.MaxDeviationBPS}
}

func tradeReply(c *app.RequestContext, task desk.Task, o desk.Output) error {
	var m proto.Message
	switch task {
	case desk.Depth:
		b := o.Depth
		source := b.Origin
		if source == "" {
			source = "local"
		}
		rows := func(levels []market.Level) []*pb.Level {
			points := make([]*pb.Level, 0, len(levels))
			for _, x := range levels {
				points = append(points, &pb.Level{Price: x.Price.String(), Quantity: x.Quantity.String()})
			}
			return points
		}
		m = &pb.MarketDepth{Pair: b.Pair, Source: source, ObservedAt: b.At.UTC().Format(wireTime), ExpiresAt: b.ValidUntil.UTC().Format(wireTime), ServerTime: o.ServerTime.UTC().Format(wireTime), Bids: rows(b.Bids), Asks: rows(b.Asks)}
	case desk.Pairs:
		list := &pb.PairDirectory{}
		for _, p := range o.Pairs {
			list.Items = append(list.Items, &pb.PairAccess{Base: p.Base, Counter: p.Counter, Precision: &pb.PairPrecision{Quantity: p.Quantity, Price: p.Price, Amount: p.Amount}})
		}
		m = list
	case desk.Quote, desk.Revisit, desk.Override:
		m = quoteWire(o.Quote)
	case desk.Place, desk.Lookup, desk.Order:
		m = receiptWire(o.Receipt)
	case desk.History:
		page := &pb.OrderPage{NextCursor: o.Page.Next}
		for _, r := range o.Page.Items {
			page.Items = append(page.Items, receiptWire(r))
		}
		m = page
	case desk.Confirmation:
		data, err := confirmationFile(o.Receipt)
		if err != nil {
			return err
		}
		c.Header("Content-Disposition", "attachment; filename=\"confirmation.csv\"")
		c.Data(200, "text/csv; charset=utf-8", data)
		return nil
	case desk.LadderView:
		m = ladderWire(o.Ladder)
	case desk.Positions:
		m = riskWire(o.Risk)
	case desk.Control, desk.Halt, desk.Inspect:
		m = controlWire(o.Progress)
	default:
		return id.ErrDenied
	}
	data, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(m)
	if err != nil || len(data) > 64<<10 {
		return orders.ErrUnavailable
	}
	c.Data(200, "application/json", data)
	return nil
}
