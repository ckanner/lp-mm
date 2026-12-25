package httpapi

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
	pb "github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

const wireTime = "2006-01-02T15:04:05.000Z"

type Trading struct {
	Browser
	Run func(context.Context, id.Request, id.Rules, authn.Ticket, desk.Input) (desk.Output, error)
}

func (a Trading) Bind(h *server.Hertz) error {
	if !a.valid() || a.Site != id.Platform || a.Run == nil {
		return id.ErrInvalid
	}
	h.GET(routes.ListPairsPath, a.visit(desk.Pairs))
	h.POST(routes.QuotePricePath, a.visit(desk.Quote))
	h.GET(routes.GetQuotePath, a.visit(desk.Revisit))
	h.POST(routes.PlacePath, a.visit(desk.Place))
	h.GET(routes.LookupPath, a.visit(desk.Lookup))
	h.GET(routes.ListOrdersPath, a.visit(desk.History))
	h.GET(routes.OrderByIDPath, a.visit(desk.Order))
	h.GET(routes.ConfirmationPath, a.visit(desk.Confirmation))
	h.GET(routes.ReadDepthPath, a.visit(desk.Depth))
	h.GET(routes.ReadLadderPath, a.visit(desk.LadderView))
	h.POST(routes.OverridePricePath, a.visit(desk.Override))
	h.GET(routes.ReadPositionsPath, a.visit(desk.Positions))
	h.GET(routes.ReadControlPath, a.visit(desk.Control))
	h.POST(routes.HaltPath, a.visit(desk.Halt))
	h.GET(routes.LookupHaltPath, a.visit(desk.Inspect))
	return nil
}

func (a Trading) visit(task desk.Task) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		r, err := a.begin(c)
		if err != nil {
			failure(c, r, err)
			return
		}
		ticket, err := a.ticket(c, false)
		if err != nil {
			failure(c, r, err)
			return
		}
		in, err := readTrade(c, task)
		if err != nil {
			failure(c, r, err)
			return
		}
		out, err := within(ctx, task == desk.Halt, func(ctx context.Context) (desk.Output, error) {
			return a.Run(ctx, r, a.Rules, ticket, in)
		})
		if err != nil {
			tradeFailure(c, r, err)
			return
		}
		if err = tradeReply(c, task, out); err != nil {
			failure(c, r, err)
		}
	}
}

func tradeFailure(c *app.RequestContext, r id.Request, err error) {
	code := desk.Rejection(err)
	status := map[string]int{"PRICE_CHANGED": 409, "INSUFFICIENT_REMAINING": 409, "INVALID_REQUEST": 400, "FORBIDDEN": 403,
		"NOT_FOUND": 404, "QUOTE_EXPIRED": 410, "MARKET_CLOSED": 422, "LIMIT_EXCEEDED": 422, "NO_QUOTE": 422, "INVENTORY_UNKNOWN": 422}[code]
	if status == 0 {
		failure(c, r, err)
		return
	}
	result := &pb.Problem{Code: code, RequestId: r.RequestID}
	var conflict *orders.Conflict
	if errors.As(err, &conflict) {
		result.CurrentQuote = quoteWire(conflict.Current)
	}
	reply(c, status, result)
}

func validPair(pair string) bool {
	return (catalog.Key{Entity: "e", Institution: "i", Pair: pair}).Valid()
}
func valueText(v string) bool { _, err := amount.ParsePositive(v, amount.MaxScale); return err == nil }

func readTrade(c *app.RequestContext, task desk.Task) (desk.Input, error) {
	in := desk.Input{Task: task}
	h := c.Request.Header.PeekAll("X-Account-ID")
	if len(h) > 0 {
		if len(h) != 1 || !id.ValidID(string(h[0])) {
			return in, id.ErrInvalid
		}
		in.Target = string(h[0])
	}
	if _, err := in.Access(); err != nil {
		return in, err
	}
	raw := string(c.Request.URI().QueryString())
	args, err := url.ParseQuery(raw)
	if err != nil || len(raw) > 2048 || len(args) > 0 && task != desk.History && task != desk.LadderView {
		return in, id.ErrInvalid
	}
	for k, v := range args {
		if len(v) != 1 || v[0] == "" || !utf8.ValidString(v[0]) || strings.ContainsAny(v[0], "\r\n\x00") {
			return in, id.ErrInvalid
		}
		if task == desk.LadderView && !slices.Contains([]string{"quantity", "pair"}, k) || task == desk.History && !slices.Contains([]string{"from", "to", "pair", "cursor", "limit"}, k) {
			return in, id.ErrInvalid
		}
	}
	switch task {
	case desk.History:
		in.Filter, err = orderFilter(args)
	case desk.LadderView:
		in.Quote = orders.Request{Pair: args.Get("pair"), Quantity: args.Get("quantity")}
		if !validPair(in.Quote.Pair) || in.Quote.Quantity != "" && !valueText(in.Quote.Quantity) {
			err = id.ErrInvalid
		}
	case desk.Revisit:
		in.Reference = c.Param("quoteId")
	case desk.Lookup:
		in.Reference = c.Param("clientOrderId")
	case desk.Order, desk.Confirmation:
		in.Reference = c.Param("orderId")
	case desk.Inspect:
		in.Reference = c.Param("commandId")
	case desk.Place, desk.Quote, desk.Override, desk.Halt:
		err = readTradeBody(c.Request.Body(), &in)
	}
	if in.Reference != "" && !id.ValidID(in.Reference) {
		return desk.Input{}, id.ErrInvalid
	}
	return in, err
}

func orderFilter(q url.Values) (orders.Filter, error) {
	f := orders.Filter{Pair: q.Get("pair"), Cursor: q.Get("cursor"), Limit: 5}
	if f.Pair != "" && !validPair(f.Pair) {
		return f, id.ErrInvalid
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		// The browser decodes at most 64 KiB. The repository can serve larger
		// pages to other callers, but this projection carries all remaining tiers.
		if err != nil || n < 1 || n > 25 || strconv.FormatInt(n, 10) != raw {
			return f, id.ErrInvalid
		}
		f.Limit = int32(n)
	}
	for k, p := range map[string]*time.Time{"from": &f.From, "to": &f.Until} {
		if raw := q.Get(k); raw != "" {
			t, err := time.Parse(wireTime, raw)
			if err != nil || t.Unix() <= 0 || t.Format(wireTime) != raw {
				return f, id.ErrInvalid
			}
			*p = t
		}
	}
	if !f.Until.IsZero() && !f.From.Before(f.Until) {
		return f, id.ErrInvalid
	}
	return f, nil
}

func readTradeBody(data []byte, in *desk.Input) error {
	switch in.Task {
	case desk.Place:
		var m pb.OrderRequest
		if readMessage(data, &m) != nil || !id.ValidID(m.ClientOrderId) || !id.ValidID(m.QuoteId) || !valueText(m.Quantity) || !valueText(m.SeenPrice) {
			return id.ErrInvalid
		}
		in.Intent = orders.Intent{ClientOrderID: m.ClientOrderId, QuoteID: m.QuoteId, Quantity: m.Quantity, SeenPrice: m.SeenPrice}
	case desk.Quote:
		var m pb.QuoteRequest
		if readMessage(data, &m) != nil || !validPair(m.Pair) || m.Side != pricing.Buy && m.Side != pricing.Sell ||
			m.RequestedSize != nil && !valueText(m.GetQuantity()) && !valueText(m.GetAmount()) {
			return id.ErrInvalid
		}
		in.Quote = orders.Request{Pair: m.Pair, Side: m.Side, Quantity: m.GetQuantity(), Amount: m.GetAmount()}
	case desk.Override:
		var m pb.ManualQuote
		if readMessage(data, &m) != nil || m.TargetId != in.Target || !id.ValidID(m.QuoteId) || !valueText(m.Quantity) || !valueText(m.Price) ||
			strings.TrimSpace(m.Reason) == "" || utf8.RuneCountInString(m.Reason) > 120 {
			return id.ErrInvalid
		}
		in.Manual = orders.Override{QuoteID: m.QuoteId, Quantity: m.Quantity, Price: m.Price, Reason: m.Reason}
	case desk.Halt:
		var m pb.HaltCommand
		if readMessage(data, &m) != nil || !id.ValidID(m.CommandId) {
			return id.ErrInvalid
		}
		in.Reference = m.CommandId
	}
	return nil
}
