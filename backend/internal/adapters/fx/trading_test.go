package fx

import (
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var replaySession = broker.Session{Account: broker.Account{Binding: feed, Entity: "issuer", Alias: "paper", Trading: "desk", Position: "position", Collateral: "margin", Expense: "fee"}, Generation: 1}
var reportBody = "37=B1|11=LP-A|17=E1|150=F|39=1|1=paper|55=EUR/USD|460=4|54=1|38=1000|40=2|44=1.12|15=EUR|59=3|32=400|31=1.1|151=600|14=400|6=1.1|75=20261212|60=" + clock.Format(stamp) + "|12=0.03|13=3|479=USD|"

func tradeDictionary(t *testing.T) *Trading44 {
	t.Helper()
	d, err := LocalTrading44()
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func TestBrokerDictionary(t *testing.T) {
	d := tradeDictionary(t)
	s := replaySession
	e, err := d.decode(s, wire("8", 2, reportBody))
	if err != nil || e.Report.Last.String() != "400" || e.Report.Key() != "20261212-E1" {
		t.Fatal(e, err)
	}
	saved := e.Report
	head := "35=8|49=STREAM|56=DESK|34=2|43=Y|52=" + clock.Add(time.Second).Format(stamp) + "|122=" + clock.Format(stamp) + "|"
	e, err = d.decode(s, wrap(head+reportBody))
	if err != nil || e.Report != saved || !e.Original.Equal(clock) {
		t.Fatal(e, err)
	}
	for _, change := range [][2]string{
		{"34=2", "34=02"}, {"43=Y", "43=N"}, {"43=Y", "43=Y|43=Y"}, {"43=Y", "43=Y|001=bad"},
		{"1=paper", "1=real"}, {"17=E1", "17=0"}, {"150=F|39=1", "150=4|39=C"}, {"17=E1", "17=E1|103=3"},
		{"13=3", "13=2"}, {"479=USD", "479=JPY"}, {"75=20261212", "75=20261211"}, {"38=1000", "38=1.0e3"}, {"38=1000", "38=01000"}, {"14=400", "14=-400"}, {"12=0.03", "12=0.0000000000000000001"},
		{"38=1000", "88=1000"}, {"150=F", "150=0"}, {"14=400", "14=0"}, {"49=STREAM", "49=OTHER"},
		{"34=2", "34=2147483647"}, {"460=4", "460=2"},
	} {
		raw := head + reportBody
		wrong := strings.Replace(raw, change[0], change[1], 1)
		if wrong == raw {
			t.Fatal("missing fixture token", change)
		}
		if _, err := d.decode(s, wrap(wrong)); err == nil {
			t.Fatal(change)
		}
	}
	for _, bad := range [][]byte{nil, wire("A", 1, "98=0|108=1|"), wire("4", 1, "123=Y|36=4|"), wire("8", 2, "1=paper|")} {
		if _, err := d.decode(s, bad); err == nil {
			t.Fatal(string(bad))
		}
	}
	if _, err := d.decode(s, wire("A", 1, logon)); err != nil {
		t.Fatal(err)
	}
	rejected := "37=B1|11=LP-A|17=E2|150=8|39=8|103=3|1=paper|55=EUR/USD|460=4|54=1|38=1000|40=2|44=1.12|15=EUR|59=3|151=0|14=0|6=0|75=20261212|60=" + clock.Format(stamp) + "|"
	if x, err := d.decode(s, wire("8", 2, rejected)); err != nil || x.Report.Reason != "LIMIT" {
		t.Fatal(x, err)
	}
	x := broker.Outbound{Session: s, Kind: broker.Admin, Sequence: 1, SentAt: clock}
	if _, err := d.encode(x); err != nil {
		t.Fatal(err)
	}
	x.Kind, x.First, x.Last = broker.Resend, 2, 5
	if _, err := d.encode(x); err != nil {
		t.Fatal(err)
	}
	x.Kind, x.First, x.Last, x.Order = broker.Submit, 0, 0, e.Report.Order
	for _, kind := range []string{broker.Submit, broker.Status} {
		x.Kind, x.Order.Side = kind, "BUY"
		for _, side := range []string{"1", "2"} {
			if side == "2" {
				x.Order.Side = "SELL"
			}
			raw, err := d.encode(x)
			if err != nil || !strings.Contains(string(raw), "54="+side+"\x01") {
				t.Fatal(err, string(raw))
			}
		}
	}
	if _, err := (*Trading44)(nil).encode(x); err == nil {
		t.Fatal("nil dictionary")
	}
	x.Order.Quantity = amount.Decimal{}
	if _, err := d.encode(x); err == nil {
		t.Fatal(x)
	}
	old := tradingProfile
	tradingProfile = "<"
	defer func() { tradingProfile = old }()
	if _, err := LocalTrading44(); err == nil {
		t.Fatal("bad dictionary")
	}
}

func FuzzBrokerFrame(f *testing.F) {
	d, err := LocalTrading44()
	if err != nil {
		f.Fatal(err)
	}
	f.Add("35=8|49=STREAM|56=DESK|34=2|52=" + clock.Format(stamp) + "|" + reportBody)
	f.Add("35=4|49=STREAM|56=DESK|34=3|52=" + clock.Format(stamp) + "|123=Y|36=42|")
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > maxBody {
			return
		}
		x, err := d.decode(replaySession, wrap(raw))
		if err == nil && (!x.Valid() || x.Session != replaySession) {
			t.Fatal("invalid broker frame")
		}
	})
}
