package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/gen/trading"
)

var precision = Precision{Quantity: 8, Price: 2, Amount: 2}

func TestSharedContract(t *testing.T) {
	src, err := os.ReadFile("../../../../contracts/examples/trading.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Kind, Body string
		Status           int
		Valid            bool
		Precision        Precision
	}
	if err := json.Unmarshal(src, &cases); err != nil || len(cases) < 50 {
		t.Fatal("fixture inventory", err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var got proto.Message
			var problem error
			switch tc.Kind {
			case "order":
				got, problem = DecodeOrder([]byte(tc.Body), tc.Precision)
			case "receipt":
				got, problem = DecodeReceipt([]byte(tc.Body), tc.Precision)
			case "problem":
				got, problem = DecodeProblem(tc.Status, []byte(tc.Body), tc.Precision)
			case "quote":
				got, problem = DecodeQuote([]byte(tc.Body), tc.Precision)
			case "request":
				got, problem = DecodeQuoteRequest([]byte(tc.Body), tc.Precision)
			default:
				t.Fatal(tc.Kind)
			}
			if !tc.Valid {
				if !errors.Is(problem, ErrMessage) || !reflect.ValueOf(got).IsNil() {
					t.Fatalf("expected safe rejection, got %v %v", got, problem)
				}
				return
			}
			if problem != nil {
				t.Fatal(problem)
			}
			body, err := Encode(got)
			if err != nil {
				t.Fatal(err)
			}
			var actual, want any
			if json.Unmarshal(body, &actual) != nil || json.Unmarshal([]byte(tc.Body), &want) != nil || !reflect.DeepEqual(actual, want) {
				t.Errorf("roundtrip %s != %s", body, tc.Body)
			}
		})
	}
}

func TestInputShape(t *testing.T) {
	body := []byte(`{"clientOrderId":"i","quoteId":"q","quantity":"1","seenPrice":"1.01"}`)
	for _, p := range []Precision{{Price: 1}, {Quantity: -1}, {Amount: 19}} {
		if _, err := DecodeOrder(body, p); err == nil {
			t.Fatal(p)
		}
	}
	largest := append(bytes.Clone(body), bytes.Repeat([]byte{' '}, 65536-len(body))...)
	if _, err := DecodeOrder(largest, precision); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeOrder(append(largest, ' '), precision); err == nil {
		t.Fatal("no upper limit")
	}
	if _, err := Encode(&trading.Problem{Code: "\xff"}); err == nil {
		t.Fatal("invalid UTF-8")
	}
	if _, err := DecodeProblem(500, []byte(`{"code":"RESULT_UNKNOWN","requestId":"id"}`), precision); err == nil {
		t.Fatal("unknown status")
	}
	if _, err := DecodeProblem(0, []byte(`{"code":"UNKNOWN","requestId":"id"}`), precision); err == nil {
		t.Fatal("zero status")
	}
}

func TestQuoteRequest(t *testing.T) {
	for _, tc := range []struct {
		extra string
		valid bool
	}{
		{"", true}, {`,"quantity":"0.1"`, true}, {`,"amount":"22"`, true},
		{`,"amount":"20.0"`, false}, {`,"quantity":null`, false}, {`,"amount":"22","quantity":"1"`, false},
		{`,"quantity":"0"`, false}, {`,"amount":"0"`, false},
	} {
		body := []byte(`{"pair":"BTC/JPY","side":"BUY"` + tc.extra + "}")
		if _, err := DecodeQuoteRequest(body, precision); (err == nil) != tc.valid {
			t.Fatalf("%s %v", body, err)
		}
	}
	if _, err := DecodeQuoteRequest([]byte(`{"pair":"BTC/USD","side":"SELL","amount":"1.01"}`), precision); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeQuoteRequest([]byte(`{"pair":"BTC","side":"BUY"}`), precision); err == nil {
		t.Fatal("pair")
	}
}

func TestQuoteBands(t *testing.T) {
	valid := `{"quoteId":"q1","expiresAt":"2026-01-01T00:00:06.000Z","serverTime":"2026-01-01T00:00:01.000Z","pair":"BTC/EUR","side":"BUY","levels":[{"quantity":"0.1","price":"60000.00"},{"quantity":"0.2","price":"60003"}],"remainingQuantity":"0.2","maxQuantity":"0.5","usedQuantity":"0.3","revision":"1"}`
	q, err := DecodeQuote([]byte(valid), precision)
	if err != nil || len(q.Levels) != 2 {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{"60003", "59999"}, {"60003", "no"}, {"0.1\"", "0.2\""}, {"60000.00", "0"},
		{"BUY", "BID"}, {"0.5", "0.4"}, {"0.5", "0"}, {"0.5", "0.2"}, {"0.3\"", "0.1\""},
		{"q1", "bad id"}, {"EUR", "eur"}, {`"revision":"1"`, `"revision":"0"`},
		{`"usedQuantity":"0.3"`, `"usedQuantity":"-1"`}, {`"remainingQuantity":"0.2"`, `"remainingQuantity":"0.1"`},
		{"2026-01-01", "2026-02-29"}, {"01.000Z", "01Z"}, {"0.1\"", "0.000000001\""},
		{`[{"quantity"`, `[{"price":"1","quantity":"1"},{"price":"1","quantity":"2"},{"price":"1","quantity":"3"},{"price":"1","quantity":"4"},{"quantity"`},
	} {
		b := strings.Replace(valid, pair[0], pair[1], 1)
		if _, err := DecodeQuote([]byte(b), precision); err == nil {
			t.Error(pair)
		}
	}
	sell := strings.Replace(valid, "BUY", "SELL", 1)
	if _, err := DecodeQuote([]byte(sell), precision); err == nil {
		t.Fatal("sell levels")
	}
	if _, err := DecodeQuote([]byte(strings.Replace(sell, "60003", "59999", 1)), precision); err != nil {
		t.Fatal(err)
	}
	q.Levels = nil
	q.RemainingQuantity = "0"
	closed, err := Encode(q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeQuote(closed, precision); err != nil {
		t.Fatal(err)
	}
}

func FuzzOrder(f *testing.F) {
	f.Add([]byte(`{"clientOrderId":"i","quoteId":"q","quantity":"1","seenPrice":"1.00"}`))
	f.Add([]byte(`{"quantity":null}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		order, err := DecodeOrder(b, precision)
		if err != nil {
			return
		}
		encoded, err := Encode(order)
		if err != nil {
			t.Fatal(err)
		}
		again, err := DecodeOrder(encoded, precision)
		if err != nil || !proto.Equal(order, again) {
			t.Fatal("unstable roundtrip")
		}
	})
}
