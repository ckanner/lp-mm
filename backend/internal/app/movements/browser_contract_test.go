package movements

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

// Keep the wire samples usable by both the operator and the protected ledger path.
func TestPaymentBrowserContract(t *testing.T) {
	models := map[string]map[string]any{
		"movements": {
			"exchange": &Command{}, "exchangePreview": &Preview{}, "page": &Page{}, "pending": &PendingPage{},
			"receipt": &Command{}, "receiptPreview": &Preview{}, "receiptResponse": &ops.Receipt{Current: &Current{}},
			"reversal": &ops.Reversal{}, "reversalResponse": &ops.Receipt{Current: &Current{}},
		},
		"payment-registry": {
			"delivery": &Command{}, "dictionaries": &registry.Page{Items: &[]registry.Dictionary{}},
			"externals": &registry.Page{Items: &[]registry.External{}}, "page": &Page{}, "preview": &Preview{},
			"receipt": &ops.Receipt{Current: &Current{}}, "recipients": &registry.Page{Items: &[]registry.Recipient{}}, "reveal": &registry.Reveal{},
		},
	}
	for file, cases := range models {
		raw, e := os.ReadFile("../../../../web/test/fixtures/" + file + ".json")
		var examples map[string]json.RawMessage
		if e != nil || json.Unmarshal(raw, &examples) != nil || len(examples) != len(cases) {
			t.Fatal(file, e)
		}
		for name, dst := range cases {
			t.Run(file+"/"+name, func(t *testing.T) {
				sample := examples[name]
				decoder := json.NewDecoder(bytes.NewReader(sample))
				decoder.DisallowUnknownFields()
				if e := decoder.Decode(dst); e != nil {
					t.Fatal(e)
				}
				wire, e := json.Marshal(dst)
				var got, want any
				if e != nil || json.Unmarshal(wire, &got) != nil || json.Unmarshal(sample, &want) != nil || !reflect.DeepEqual(got, want) {
					t.Fatal("wire mismatch", string(wire), e)
				}
				if c, ok := dst.(*Command); ok {
					req := ops.Request{Command: *c}
					a, e := req.Access()
					if e != nil || a.Resource != "CASH_REGISTER" || !c.PreviewOnly() {
						t.Fatal(e, a)
					}
					if _, e := Prepare("desk", "operator-session", *c); e != nil {
						t.Fatal("browser command rejected", e)
					}
				}
			})
		}
	}
}
