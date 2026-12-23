package policyboard

import (
	"bytes"
	json "encoding/json/v2"
	"testing"
)

func TestActivePairBookInvalidWire(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		leg := Leg{BookInvalid: invalid, Blocked: invalid}
		row := Pair{BookInvalid: invalid, Blocked: invalid, Legs: []Leg{leg}}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if invalid {
			if bytes.Count(raw, []byte(`"bookInvalid":true`)) != 2 || bytes.Count(raw, []byte(`"blocked":true`)) != 2 {
				t.Fatalf("expected blocked pair and leg with invalid books: %s", raw)
			}
		} else if bytes.Contains(raw, []byte(`"bookInvalid"`)) || bytes.Count(raw, []byte(`"blocked":false`)) != 2 {
			t.Fatalf("healthy pair and leg must omit only bookInvalid: %s", raw)
		}
	}
}
