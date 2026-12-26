package httpapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestRiskNetWire(t *testing.T) {
	const exact = "-9007199254740993.123456789123456789"
	var risk operations.Risk
	if err := json.Unmarshal([]byte(`{"source":"LEDGER","balances":[{"asset":"BTC","net":"`+exact+`","bank":null,"venue":"2","broker":null,"margin":"1"},{"asset":"USD","net":"0"},{"asset":"HKD","net":null}]}`), &risk); err != nil {
		t.Fatal(err)
	}
	payload, err := protojson.Marshal(riskWire(risk))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Balances []map[string]string `json:"balances"`
	}
	if err = json.Unmarshal(payload, &wire); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{{"asset": "BTC", "net": exact, "venue": "2", "margin": "1"}, {"asset": "USD", "net": "0"}, {"asset": "HKD"}}
	if !reflect.DeepEqual(wire.Balances, want) {
		t.Fatalf("lost signed posted net, zero or unknown: %s", payload)
	}
}

func TestRiskTotals(t *testing.T) {
	all := "768"
	got := riskWire(operations.Risk{Aggregate: operations.Aggregate{Asset: "USD", Combined: &all}}).Aggregate
	if got.Combined == nil || *got.Combined != all || got.Exposure != nil || got.Limit != nil {
		t.Fatalf("want 768 for both desks together and nothing for the institutions, got %v", got)
	}
}
