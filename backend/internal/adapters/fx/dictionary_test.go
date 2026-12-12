package fx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
)

const logon = "98=0|108=30|"
const prices = "55=EUR/USD|268=2|269=0|270=1.1200|271=20000|269=1|270=1.1210|271=22000|"

var clock = time.Date(2026, 12, 12, 9, 0, 0, 123456000, time.UTC)
var feed = fx.Binding{Source: market.Source{Venue: "demo", Pair: "EUR/USD"}, Sender: "STREAM", Target: "DESK"}

func wrap(body string) []byte {
	body = strings.ReplaceAll(body, "|", "\x01")
	frame := fmt.Sprintf("%s9=%d\x01%s", begin, len(body), body)
	sum := 0
	for _, b := range []byte(frame) {
		sum += int(b)
	}
	return []byte(frame + fmt.Sprintf("10=%03d\x01", sum%256))
}

func wire(kind string, seq int, body string) []byte {
	header := fmt.Sprintf("35=%s|49=STREAM|56=DESK|34=%d|", kind, seq)
	if kind == fx.GapFill {
		header += "43=Y|"
	}
	header += "52=" + clock.Format(stamp) + "|"
	if kind == fx.GapFill {
		header += "122=" + clock.Add(-time.Second).Format(stamp) + "|"
	}
	return wrap(header + body)
}

func dictionary(t *testing.T) *Dictionary {
	t.Helper()
	d, err := Local44()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLocalProfile(t *testing.T) {
	d := dictionary(t)
	for _, tc := range []struct {
		kind, body string
		next       int64
	}{
		{fx.Logon, logon, 3}, {fx.Heartbeat, "", 3}, {fx.Snapshot, prices, 3},
		{fx.GapFill, "123=Y|36=9|", 9}, {fx.Logout, "", 3},
	} {
		raw := wire(tc.kind, 2, tc.body)
		frame, err := readFrame(bufio.NewReader(bytes.NewReader(raw)))
		if err != nil || !bytes.Equal(raw, frame) {
			t.Fatal(err)
		}
		e, err := d.Decode(feed, 7, frame)
		if err != nil || e.Generation != 7 || e.Kind != tc.kind || e.Sequence != 2 || e.Next != tc.next || !e.SentAt.Equal(clock) {
			t.Fatalf("kind %s event=%+v err=%v", tc.kind, e, err)
		}
		if tc.kind == fx.Snapshot && (e.Bids[0].Price.String() != "1.12" || e.Bids[0].Quantity.String() != "20000" ||
			e.Asks[0].Price.String() != "1.121" || e.Asks[0].Quantity.String() != "22000") {
			t.Fatal(e)
		}
	}
}

func TestRejectMalformed(t *testing.T) {
	if _, err := compile("<"); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	d := dictionary(t)
	for _, raw := range []string{"", begin, begin + "8=1\x01", begin + "9=999999\x01", begin + "9=8\x01abc", begin + "9=01\x01", strings.Repeat("1", 8192)} {
		if _, err := readFrame(bufio.NewReader(strings.NewReader(raw))); !errors.Is(err, ErrProtocol) {
			t.Fatal(err)
		}
	}
	badChecksum := wire("A", 1, logon)
	badChecksum[len(badChecksum)-2] ^= 1
	for _, raw := range [][]byte{
		nil, badChecksum, wrap("35=A|"), wrap("35=0|49=OTHER|56=DESK|34=1|52=20261212-09:00:00.123456|"),
		wrap("35=0|49=STREAM|56=DESK|34=1|43=Y|52=20261212-09:00:00.123456|"),
		wire("A", 1, "98=0|108=10|"), wire("A", 1, "98=0|"), wire("A", 1, "98=0|108=30|108=30|"),
		wire("0", 1, "bad|"), wire("4", 1, "123=N|36=7|"), wire("4", 1, "123=Y|36=2|"),
		wire("W", 2, "55=EUR/USD|268=99999999|"), wire("W", 2, "55=EUR/USD|268=1|269=0|270=1|271=1|"),
		wire("W", 2, strings.Replace(prices, "EUR/USD", "USD/EUR", 1)),
		wire("W", 2, strings.Replace(prices, "1.1200", "0.0", 1)),
		wire("W", 2, strings.Replace(prices, "269=1", "269=2", 1)),
		wire("W", 2, strings.Replace(prices, "1.1210", "1.1000", 1)),
		wire("W", 2, strings.Replace(prices, "1.1200", "1.12e0", 1)),
		wire("D", 2, ""), wire("X", 2, ""), wire("A", 1, "98=0|108=30|141=Y|"),
	} {
		if e, err := d.Decode(feed, 7, raw); !errors.Is(err, ErrProtocol) {
			t.Fatalf("unexpectedly accepted %+v", e)
		}
	}
}

func FuzzMarketProfile(f *testing.F) {
	f.Add([]byte(prices))
	f.Add([]byte("55=EUR/USD|268=3|"))
	f.Add([]byte("55=EUR/USD|268=00|269=1|270=5|271=0|"))
	f.Add([]byte("268=1|270=1|269=1|"))
	d, err := Local44()
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > 8192 {
			return
		}
		e, err := d.Decode(feed, 7, wire("W", 2, string(payload)))
		if err == nil && (!e.Valid() || e.Generation != 7 || e.Sequence != 2 || e.Kind != "W") {
			t.Fatal(e)
		}
	})
}
