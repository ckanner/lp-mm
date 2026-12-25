package postgres

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func TestRiskFramePolicy(t *testing.T) {
	s := ops.Operator{Entity: "desk", Actor: "trader", Role: "dealer", Revision: 1}
	var v ops.Risk
	read := func(f *Facts) error { var e error; v, e = f.TraderRisk(t.Context(), s); return e }
	if e := read(&Facts{}); e == nil || e.Error() != "FORBIDDEN" {
		t.Fatal(e)
	}
	s.Grants = []string{"RISK_READ"}
	runSQL(t, []sqlStep{sqlError("RiskFrame", io.EOF)}, read, io.EOF)
	step := func(rows []byte) []sqlStep {
		return []sqlStep{rowOf("RiskFrame", orderUS, orderUS+1000, false, asJSON(ops.Aggregate{Asset: "USD"}), rows, []byte("[]"), []byte("[]"))}
	}
	runSQL(t, step([]byte("null")), read, ErrInvalid)
	qty := "1"
	x := framePosition{Position: ops.Position{Pair: "BTC/USDT", Unrealized: &qty, Sendable: &qty}, ControlID: 2, MarkUS: orderUS - 1000000, SinceUS: orderUS - 2000000, Warning: "NO_MARKET"}
	runSQL(t, step(asJSON([]framePosition{x})), read, nil)
	if v.ExpiresAt != opStamp(orderUS+2000000) || v.Positions[0].Since == nil || v.Positions[0].DueAt != nil || v.Alerts != nil || v.Source != "" {
		t.Fatal(v)
	}
	x.Sendable = nil
	x.ExternalOrderID = "H-1"
	x.FXAlertUS = orderUS - 1000
	inspect := func(f *Facts) error { var e error; v, e = f.readRiskFrame(t.Context(), "desk", true); return e }
	runSQL(t, step(asJSON([]framePosition{x})), inspect, nil)
	if len(v.Alerts) != 2 || v.Alerts[0].ID == v.Alerts[1].ID || v.Alerts[0].Text != x.Warning ||
		v.Alerts[0].Since != opStamp(x.MarkUS) || v.Alerts[1].Since != opStamp(x.FXAlertUS) || v.Alerts[1].Reference != "H-1" || v.Alerts[1].Text != "外汇回报待核实，保留在途" || *v.Positions[0].Since != opStamp(x.SinceUS) {
		t.Fatal("missing independent exposure and execution warnings", v.Alerts)
	}
	runSQL(t, step(asJSON([]framePosition{x})), read, nil)
	if v.ExpiresAt != v.AsOf || v.Alerts != nil {
		t.Fatal(v)
	}
}

func TestFrameValuation(t *testing.T) {
	policy, _ := frameFixture(t)
	book := func(origin, bid, ask string, until int64) json.RawMessage {
		c := pricedRouteBook(policy.Profile.Sources[0])
		c.Levels = asJSON(storedLevels{Origin: origin, Peg: &storedPeg{Bid: "0.9", Ask: "1.1", Sources: "kraken", At: orderUS - 1, Until: until, Version: 1}, Bids: []priceLevel{{bid, "2"}}, Asks: []priceLevel{{ask, "1"}}})
		return asJSON(c)
	}
	near, far := book("kraken", "100", "110", orderUS+1), book("kraken", "95", "120", orderUS+1)
	late := book("kraken", "1", "900", orderUS) // The dollar range has just ended.
	var ether routeBook
	if json.Unmarshal(near, &ether) != nil {
		t.Fatal("book")
	}
	ether.Route.Pair = "ETH/USDT"
	for _, tc := range []struct {
		name, net, cost   string
		books             []json.RawMessage
		profit, committed string
	}{
		{"long takes the lowest bid", "2", "150", []json.RawMessage{far, near}, "40", "180"},
		{"short takes the highest ask", "-2", "150", []json.RawMessage{near, far}, "-90", "264"},
		{"flat needs no price", "0", "0", nil, "0", "0"},
		{"no book", "2", "150", []json.RawMessage{}, "", ""},
		{"no readable book", "2", "150", []json.RawMessage{json.RawMessage("[]"), book("rumour", "100", "110", orderUS+1)}, "", ""},
		{"no dollar range", "2", "150", []json.RawMessage{late}, "-148", ""},
		{"a coin takes the dollar range", "-10", "8", []json.RawMessage{near}, "-3", "11"},
		{"a coin outlives its range", "-10", "8", []json.RawMessage{late}, "", ""},
		{"other pair", "2", "150", []json.RawMessage{asJSON(ether)}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := "777" // An evaluation from an earlier market never fills a gap.
			pair, own := "BTC/USDT", tc.committed
			if strings.HasPrefix(tc.name, "a coin") {
				pair, own = market.StableDollar, "" // It never joins what the limit covers.
			}
			rows := []framePosition{{Position: ops.Position{Pair: pair, Net: tc.net, Unrealized: &old, Sendable: new("0")}, OpenCost: tc.cost, MarkUS: orderUS}}
			var v ops.Risk
			steps := []sqlStep{rowOf("RiskFrame", orderUS, orderUS+1000, false, asJSON(ops.Aggregate{Asset: "USD"}), asJSON(rows), []byte("[]"), asJSON(tc.books))}
			if pair == market.StableDollar {
				steps = append(steps, rowOf("ConvertUsage", "100", int32(0)))
			}
			runSQL(t, steps,
				func(f *Facts) error { var e error; v, e = f.readRiskFrame(t.Context(), "desk", true); return e }, nil)
			for _, x := range []struct {
				got  *string
				want string
			}{{v.Positions[0].Unrealized, tc.profit}, {v.Aggregate.Exposure, own}, {v.Aggregate.Combined, tc.committed}} {
				if (x.got == nil) != (x.want == "") || x.got != nil && *x.got != x.want {
					t.Fatalf("got %v, want %q", x.got, x.want)
				}
			}
			if (v.ExpiresAt == v.AsOf) != (tc.profit == "") {
				t.Fatal("an unpriced position left the view actionable", v.ExpiresAt)
			}
			if pair != market.StableDollar {
				return
			}
			if len(v.Alerts) != 1 || v.Alerts[0].Text != "该币对不自动对冲，待兑换功能处理" || v.Alerts[0].Since != v.AsOf || !v.Alerts[0].ObservedOnly || *v.Positions[0].Sendable != "0" {
				t.Fatal("a position nobody hedges looks handled", v.Alerts)
			}
		})
	}
}

// Two desks, two figures. An unknown price on one side leaves the other side's
// figure alone, and always takes the sum away.
func TestFrameDesks(t *testing.T) {
	policy, _ := frameFixture(t)
	c := pricedRouteBook(policy.Profile.Sources[0])
	peg := &storedPeg{Bid: "0.9", Ask: "1.1", Sources: "kraken", At: orderUS - 1, Until: orderUS + 1, Version: 1}
	c.Levels = asJSON(storedLevels{Origin: "kraken", Peg: peg, Bids: []priceLevel{{"100", "2"}}, Asks: []priceLevel{{"110", "1"}}})
	var v ops.Risk
	run := func(btc, coin string, usage []sqlStep, want error, books ...json.RawMessage) {
		t.Helper()
		rows := []framePosition{{Position: ops.Position{Pair: "BTC/USDT", Net: btc, Sendable: new("0")}, OpenCost: "150", MarkUS: orderUS},
			{Position: ops.Position{Pair: market.StableDollar, Net: coin}, OpenCost: "8", SinceUS: orderUS - 2000000}}
		frame := rowOf("RiskFrame", orderUS, orderUS+1000, false, asJSON(ops.Aggregate{Asset: "USD", Limit: new("500")}), asJSON(rows), []byte("[]"), asJSON(append([]json.RawMessage{}, books...)))
		runSQL(t, append([]sqlStep{frame}, usage...), func(f *Facts) error { var e error; v, e = f.readRiskFrame(t.Context(), "desk", true); return e }, want)
	}
	usage := func(limit string, state int32) []sqlStep { return []sqlStep{rowOf("ConvertUsage", limit, state)} }
	// 2 at 100 and 0.9 is 180. 10 short at 1.1 is 11.
	run("2", "-10", usage("20", 0), nil, asJSON(c))
	if *v.Aggregate.Exposure != "180" || *v.Aggregate.Combined != "191" || *v.Aggregate.Limit != "500" || *v.Positions[1].Limit != "20" || len(v.Alerts) != 1 {
		t.Fatal("the desks were mixed", v.Aggregate, v.Alerts)
	}
	// The console refuses an alarm without a recorded start that claims one.
	if a := v.Alerts[0]; a.Since != opStamp(orderUS-2000000) || a.ObservedOnly {
		t.Fatal("wrong start of the position", a)
	}
	run("2", "-10", usage("20", 0), nil)
	if v.Aggregate.Exposure != nil || v.Aggregate.Combined != nil {
		t.Fatal("a figure without a price", v.Aggregate)
	}
	run("0", "-10", usage("20", 0), nil)
	if v.Aggregate.Exposure == nil || *v.Aggregate.Exposure != "0" || v.Aggregate.Combined != nil {
		t.Fatal("an unpriced conversion hides the institutions, or looks like nothing", v.Aggregate)
	}
	run("0", "0", nil, nil)
	if len(v.Alerts) != 0 || *v.Aggregate.Combined != "0" || v.Positions[1].Limit != nil {
		t.Fatal("an empty desk raises an alarm", v.Alerts)
	}
	for _, x := range []struct {
		state       int32
		limit, text string
	}{{1, "12", "已到告警线，上限 12 USDT"}, {2, "10", "已达到上限，同方向的兑换不再成交，上限 10 USDT"}, {-1, "", "没有对应方向的兑换条款"}} {
		run("2", "-10", usage(x.limit, x.state), nil, asJSON(c))
		if len(v.Alerts) != 2 {
			t.Fatal("no alarm for the limit of the conversions", x)
		}
		if a := v.Alerts[1]; a.ID != "CONVERT-LIMIT" || a.Reference != "CONVERT_LIMIT" || a.Since != v.AsOf || !a.ObservedOnly || !strings.Contains(a.Text, "兑换持仓 -10 USDT ") || !strings.Contains(a.Text, x.text) {
			t.Fatal("wrong alarm for the limit of the conversions", x, a)
		}
	}
	run("2", "-10", []sqlStep{sqlError("ConvertUsage", io.EOF)}, io.EOF)
}

func TestDollarWarnings(t *testing.T) {
	standard := frameLimits{LongUSD: "7.000000000000000001", ShortUSD: "5"}
	wide := frameLimits{LongUSD: "10", ShortUSD: "9"}
	bad := frameLimits{LongUSD: "0", ShortUSD: "5"}
	long := "7.000000000000000001"
	for _, tc := range []struct {
		name   string
		limits []frameLimits
		net    *string
		want   []string
		text   string
	}{
		{"disabled", nil, nil, nil, ""},
		{"unknown net", []frameLimits{standard}, nil, []string{"NET"}, "超出可表示范围"},
		{"malformed net", []frameLimits{standard}, new("7?"), []string{"NET"}, "不可用"},
		{"no USD", []frameLimits{standard}, nil, nil, ""},
		{"flat", []frameLimits{standard}, new("0"), nil, ""},
		{"below", []frameLimits{standard}, new("7"), nil, ""},
		{"exact long", []frameLimits{standard, wide}, &long, []string{"LONG"}, "净多头 " + long + " USD"},
		{"exact short", []frameLimits{wide, standard}, new("-5"), []string{"SHORT"}, "净空头 5 USD"},
		{"overlap", []frameLimits{wide, standard}, new("-11"), []string{"SHORT"}, "净空头 11 USD"},
		{"bad only", []frameLimits{bad, {LongUSD: "11", ShortUSD: "bad"}}, new("-10"), []string{"RULES"}, "有效的美元上限"},
		{"mixed", []frameLimits{bad, standard, wide}, new("11"), []string{"RULES", "LONG"}, "净多头 11 USD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := frameSummary{Aggregate: ops.Aggregate{Asset: "USD", Exposure: new("555"), Limit: new("999")}, USDLimits: tc.limits}
			balances := []ops.Balance{{Asset: "USDT", Net: new("8888")}}
			if tc.name != "no USD" {
				balances = append(balances, ops.Balance{Asset: "USD", Net: tc.net, Bank: new("900"), Margin: new("91")})
			}
			step := func() []sqlStep {
				return []sqlStep{rowOf("RiskFrame", orderUS, orderUS+1000, false, asJSON(summary), []byte("[]"), asJSON(balances), []byte("[]"))}
			}
			var report ops.Risk
			runSQL(t, step(), func(f *Facts) error {
				var err error
				report, err = f.readRiskFrame(t.Context(), "desk", true)
				return err
			}, nil)
			if len(report.Alerts) != len(tc.want) || report.Aggregate.Exposure == nil || *report.Aggregate.Exposure != "555" || report.Aggregate.Limit == nil || *report.Aggregate.Limit != "999" || report.Aggregate.Combined != nil {
				t.Fatal("signed net changed gross or duplicated warnings", report)
			}
			for i, code := range tc.want {
				a := report.Alerts[i]
				if a.ID != "USD-"+code || a.Reference != "USD_"+code || a.Source != "美元净敞口" || !a.ObservedOnly || a.Since != report.AsOf || i == len(tc.want)-1 && !strings.Contains(a.Text, tc.text) {
					t.Fatal("incorrect warning type, side, amount or observation time", a)
				}
			}
			if strings.Contains(string(asJSON(report)), "LongUSD") || strings.Contains(string(asJSON(report)), "ShortUSD") {
				t.Fatal("customer-specific limits disclosed")
			}
			// Even if an old reader supplies the thresholds, a trading
			// projection must never expose operational alarms.
			runSQL(t, step(), func(f *Facts) error {
				var err error
				report, err = f.TraderRisk(t.Context(), ops.Operator{Entity: "desk", Actor: "staff", Role: "dealer", Revision: 1, Grants: []string{"RISK_READ"}})
				return err
			}, nil)
			if report.Alerts != nil || report.Source != "" {
				t.Fatal("trading projection disclosed operations alerts")
			}
		})
	}
}
