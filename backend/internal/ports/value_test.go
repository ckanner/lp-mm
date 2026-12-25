package ports

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func dec(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.ParseSigned(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A caller that only knows ErrUnknown still treats every open case as open.
func TestOpenOutcomesAreUnknown(t *testing.T) {
	for _, err := range []error{ErrTimeout, ErrUpstream, ErrNotFound} {
		if !errors.Is(err, ErrUnknown) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	if errors.Is(ErrInvalid, ErrUnknown) || errors.Is(ErrConflict, ErrUnknown) {
		t.Fatal("a refusal is not an open outcome")
	}
}

func TestSecretsStayHidden(t *testing.T) {
	type nested struct {
		inner Secret
		key   WebhookKey
	}
	key := WebhookKey{Version: "k1", Secret: NewSecret("canary-secret")}
	secret := NewSecret("canary-token")
	// fmt cannot call a method on an unexported field.
	verifier, err := NewVerifier(VerifierConfig{Provider: "sim", Keys: []WebhookKey{{Version: "k1", Secret: NewSecret(strings.Repeat("canary", 6))}}, MaxAge: 1, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	line := Transfer{Kind: Deposit, Counterparty: NewSecret("canary-payer")}
	for name, value := range map[string]any{"secret": secret, "pointer": &secret, "key": key, "nested": nested{secret, key}, "verifier": verifier, "transfer": line, "list": []Transfer{line}} {
		var log bytes.Buffer
		slog.New(slog.NewJSONHandler(&log, nil)).Info("send", "value", value)
		slog.New(slog.NewTextHandler(&log, nil)).Info("send", "value", value)
		out := log.String()
		if name != "verifier" { // Its clock has no JSON form.
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(name, err)
			}
			out += string(raw)
		}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			out += fmt.Sprintf(verb, value)
		}
		if strings.Contains(out, "canary") || strings.Contains(out, fmt.Sprintf("%x", "canary")) || strings.Contains(out, "99 97 110") {
			t.Error(name, out)
		}
	}
	for _, out := range []string{fmt.Sprintf("%v", secret), fmt.Sprintf("%#v", key), secret.String(), secret.GoString(), key.String(), key.GoString(), secret.LogValue().String()} {
		if out != hidden {
			t.Error(out)
		}
	}
	raw, err := json.Marshal(map[string]any{"a": secret, "b": key})
	if want := `{"a":"[redacted]","b":"[redacted]"}`; err != nil || string(raw) != want {
		t.Error(string(raw), err)
	}
	if secret.Reveal() != "canary-token" || (Secret{}).Reveal() != "" || NewSecret("") != (Secret{}) || NewSecret("canary-token") != secret || NewSecret("other") == secret {
		t.Fatal("reveal")
	}
}

func TestCanonicalText(t *testing.T) {
	seen := map[Secret]bool{}
	for _, parts := range [][]string{{""}, {"", ""}, {"ab", "c"}, {"a", "bc"}, {"abc"}, {"1:a"}, {"a", "1:b"}, {"a1:b"}} {
		text := Canonical(parts...)
		if seen[text] || text != Canonical(parts...) {
			t.Error("ambiguous parts", parts)
		}
		seen[text] = true
	}
	for in, want := range map[string]string{"Ada Lovelace": "ADA LOVELACE", " ada\t LOVELACE\n": "ADA LOVELACE", "AdaLovelace": "ADALOVELACE", " ": ""} {
		if got := PlainName(in); got != want {
			t.Errorf("%q became %q", in, got)
		}
	}
}

// Webhook bytes contain names and account numbers, and the signature could be
// sent again.
func TestPayloadStaysHidden(t *testing.T) {
	p := SignedPayload{Provider: "canary", Signature: "canary", Headers: map[string]string{"x-id": "canary"}, RawBody: []byte("canary")}
	var out bytes.Buffer
	for _, value := range []any{p, &p, []SignedPayload{p}, struct{ P SignedPayload }{p}} {
		slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "value", value)
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", "value", value)
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(&out, "%s %v %+v %#v %s %x", raw, value, value, value, value, value)
	}
	if text := out.String(); strings.Contains(text, "canary") || strings.Contains(text, "99 97 110") || strings.Contains(text, "63616e") || strings.Contains(text, "Y2FuYXJ5") {
		t.Fatal(text)
	}
}

func TestMoneyKeepsAssetPrecision(t *testing.T) {
	for asset, scale := range map[string]int{"USD": 2, "USDT": 6, "TRX": 6, "SOL": 9, "ETH": 18} {
		if got, ok := Scale(asset); !ok || got != scale {
			t.Fatal(asset, got)
		}
		last := "0." + strings.Repeat("0", scale-1) + "1"
		m, err := ParseMoney(asset, last)
		if err != nil || !m.Valid() || m.Value.String() != last {
			t.Fatal(asset, m, err)
		}
		if _, err := ParseMoney(asset, last+"1"); scale < 18 && !errors.Is(err, ErrInvalid) {
			t.Fatal("extra digit", asset, err)
		}
	}
	for _, bad := range [][2]string{{"EUR", "1"}, {"", "0"}, {"USD", "-1"}, {"USD", "1e2"}, {"USD", ""}} {
		if _, err := ParseMoney(bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Fatal(bad, err)
		}
	}
	if (Money{"USD", dec(t, "0.001")}).Valid() || (Money{"USD", dec(t, "-1")}).Valid() || (Money{}).Valid() || !(Money{Asset: "USD"}).Valid() {
		t.Fatal("money bounds")
	}
}

func TestPayoutObservationAmounts(t *testing.T) {
	if !UnknownPayout("P1").Valid() || UnknownPayout("P1").Final() || UnknownPayout("P1").Outcome != Unknown {
		t.Fatal("unknown payout")
	}
	huge := strings.Repeat("9", 38)
	for _, c := range []struct {
		outcome                    Outcome
		requested, settled, failed string
		valid, final               bool
	}{
		{Accepted, "1000", "0", "0", true, false},
		{Accepted, "1000", "1", "0", false, false},
		{Accepted, "1000", "0", "1", false, false},
		{Partial, "1000", "600", "0", true, false},
		{Partial, "1000", "600", "400", true, true},
		{Partial, "1000", "600", "300", false, false},
		{Partial, "1000", "600", "500", false, false},
		{Partial, "1000", "0", "0", false, false},
		{Partial, "1000", "0", "1000", false, false},
		{Partial, "1000", "1000", "0", false, false},
		{Succeeded, "1000", "1000", "0", true, true},
		{Succeeded, "1000", "999.999999", "0", false, false},
		{Succeeded, "1000", "1000", "1", false, false},
		{FailedUnpaid, "1000", "0", "1000", true, true},
		{FailedUnpaid, "1000", "0", "0", false, false},
		{FailedUnpaid, "1000", "600", "400", false, false},
		{"SETTLED", "1000", "1000", "0", false, false},
		{Accepted, "0", "0", "0", false, false},
		{Accepted, "0.0000001", "0", "0", false, false},
		{Partial, "1000", "0.0000001", "0", false, false},
		{Partial, "1000", "600", "-1", false, false},
		{Succeeded, huge, huge, "0", true, true},
	} {
		o := PayoutObservation{PayoutID: "P1", Outcome: c.outcome, Target: NewSecret("canary-receiver"), Requested: Money{"USDT", dec(t, c.requested)},
			Settled: dec(t, c.settled), Failed: dec(t, c.failed), At: time.Unix(1, 0)}
		if o.Valid() != c.valid || o.Final() != c.final {
			t.Error("wrong classification", c, o.Valid(), o.Final())
		}
	}
	good := PayoutObservation{PayoutID: "P1", Outcome: Accepted, Target: NewSecret("canary-receiver"), Requested: Money{"USDT", dec(t, "1")}, Cost: Money{"ETH", dec(t, "0.0004")}, At: time.Unix(1, 0)}
	unnamed, free := good, good
	unnamed.Target, free.Cost.Value = Secret{}, amount.Decimal{}
	if !good.Valid() || !unnamed.Valid() || !free.Valid() || free.Cost == (Money{}) {
		t.Fatal("gas in another asset, a webhook without a receiver, and a cost of zero that is not a missing one")
	}
	if out := fmt.Sprintf("%v %+v %#v", good, good, good); strings.Contains(out, "canary") {
		t.Fatal(out)
	}
	beyond := dec(t, "1")
	for range 6 {
		beyond, _ = beyond.Mul(dec(t, "1"+strings.Repeat("0", 25)))
	}
	tiny := dec(t, "0."+strings.Repeat("0", 17)+"1")
	tiny, _ = tiny.Mul(tiny)
	tiny, _ = tiny.Mul(tiny)
	for name, change := range map[string]func(*PayoutObservation){
		"number": func(o *PayoutObservation) { o.PayoutID = "" }, "time": func(o *PayoutObservation) { o.At = time.Time{} },
		"cost": func(o *PayoutObservation) { o.Cost.Value = dec(t, "-1") }, "cost asset": func(o *PayoutObservation) { o.Cost.Asset = "" },
		"overflow":              func(o *PayoutObservation) { o.Requested.Value, o.Settled = beyond, tiny },
		"unknown with a result": func(o *PayoutObservation) { o.Outcome = Unknown },
	} {
		bad := good
		change(&bad)
		if bad.Valid() || bad.Final() {
			t.Error("accepted", name)
		}
	}
}

func TestTransferIdentity(t *testing.T) {
	id := TransferID{"SIMULATED", "vault", "USDT", "TRC20", "0xabc", 0}
	seen := map[string]bool{id.Key(): true}
	if len(id.Key()) != 64 || !id.Valid() {
		t.Fatal(id.Key())
	}
	for _, change := range []func(*TransferID){
		func(x *TransferID) { x.Env = "SANDBOX" }, func(x *TransferID) { x.ProviderAccount = "other" }, func(x *TransferID) { x.Asset = "TRX" },
		func(x *TransferID) { x.Network = "ERC20" }, func(x *TransferID) { x.ExternalTxID = "0xabd" }, func(x *TransferID) { x.LineIndex = 1 },
		func(x *TransferID) { x.Asset, x.Network = "USDTT", "RC20" }, // The same characters, split elsewhere.
	} {
		other := id
		change(&other)
		if seen[other.Key()] {
			t.Fatal("two movements share a key", other)
		}
		seen[other.Key()] = true
	}
	hash := strings.Repeat("aB", 32)
	for network, c := range map[string]struct {
		folded    bool
		good, bad []string
	}{
		"ERC20":   {true, []string{"0x" + hash, "0X" + strings.ToUpper(hash)}, []string{hash, "0x" + hash[1:], "0x" + hash + "0", "0x" + hash[1:] + "g"}},
		"TRC20":   {true, []string{hash}, []string{"0x" + hash, hash[1:], hash + "0", hash[1:] + "g"}},
		"SOL":     {false, []string{strings.Repeat("5", 64), strings.Repeat("zA", 44)}, []string{strings.Repeat("5", 63), strings.Repeat("5", 89), strings.Repeat("5", 63) + "0"}},
		"USD_ABA": {false, []string{"any-Number", "REF 12/34 #5", strings.Repeat("x", 256)}, []string{"", " x", "x ", "x\ty", "Zürich", strings.Repeat("x", 257)}},
	} {
		for _, text := range c.good {
			x, lower := TransferID{"SANDBOX", "vault", "USDT", network, text, 0}, TransferID{"SANDBOX", "vault", "USDT", network, strings.ToLower(text), 0}
			if !x.Valid() || (x.Key() == lower.Key()) != (c.folded || text == strings.ToLower(text)) {
				t.Error(network, "refused or misread", text)
			}
		}
		for _, text := range c.bad {
			if (TransferID{"SANDBOX", "vault", "USDT", network, text, 0}).Valid() {
				t.Error(network, "accepted", text)
			}
		}
	}
	for name, change := range map[string]func(*TransferID){
		"space in the account": func(x *TransferID) { x.ProviderAccount = "my vault" }, "long account": func(x *TransferID) { x.ProviderAccount = strings.Repeat("a", 129) },
		"environment": func(x *TransferID) { x.Env = "SIM ULATED" }, "asset": func(x *TransferID) { x.Asset = "" }, "network": func(x *TransferID) { x.Network = "TRC 20" },
		"line": func(x *TransferID) { x.LineIndex = 1 << 31 },
	} {
		bad := TransferID{Simulated, "vault", "USDT", "TRC20", "abc", 0}
		if change(&bad); bad.Valid() {
			t.Error("cannot be stored", name)
		}
	}
	good := Transfer{ID: id, Kind: Deposit, Status: Booked, Amount: dec(t, "1"), Risk: RiskHigh, At: time.Unix(1, 0)}
	if !good.Valid() {
		t.Fatal("valid transfer")
	}
	for name, change := range map[string]func(*Transfer){
		"id": func(x *Transfer) { x.ID.ExternalTxID = "" }, "zero": func(x *Transfer) { x.Amount = amount.Decimal{} },
		"scale": func(x *Transfer) { x.Amount = dec(t, "0.0000001") }, "deducted": func(x *Transfer) { x.Deducted = dec(t, "-1") },
		"kind": func(x *Transfer) { x.Kind = "GIFT" }, "status": func(x *Transfer) { x.Status = "" },
		"risk": func(x *Transfer) { x.Risk = "MAYBE" }, "time": func(x *Transfer) { x.At = time.Time{} },
		"before Christ": func(x *Transfer) { x.At = time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC) }, "year nought": func(x *Transfer) { x.At = time.Date(0, 12, 31, 23, 59, 59, 0, time.UTC) },
		"far future": func(x *Transfer) { x.At = time.Date(300000, 1, 1, 0, 0, 0, 0, time.UTC) }, "year 10000": func(x *Transfer) { x.At = time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -3600)) },
		"place": func(x *Transfer) { x.Destination = "my place" }, "payout": func(x *Transfer) { x.PayoutID = "P 1" }, "contract": func(x *Transfer) { x.Contract = "0x-1" },
		"long name": func(x *Transfer) { x.Counterparty = NewSecret(strings.Repeat("a", 4001)) }, "odd name": func(x *Transfer) { x.Counterparty = NewSecret("\xff") },
		"no such chain": func(x *Transfer) { x.ID.Network = "BTC" }, "dollars on a chain": func(x *Transfer) { x.ID.Asset = "USD" },
		"payout of another coin": func(x *Transfer) { x.Kind, x.ID.Asset = Payout, "ETH" },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
	for name, change := range map[string]func(*Transfer){
		"long name": func(x *Transfer) { x.Counterparty = NewSecret(strings.Repeat("a", 4000)) }, "wire": func(x *Transfer) { x.ID.Asset, x.ID.Network = "USD", "USD_SWIFT" },
		"forged label": func(x *Transfer) { x.ID.Asset = "ETH" }, "coin of the chain": func(x *Transfer) { x.Kind, x.ID.Asset = Payout, "TRX" }, "payout": func(x *Transfer) { x.Kind = Payout },
	} {
		if x := good; !func() bool { change(&x); return x.Valid() }() {
			t.Error("refused", name)
		}
	}
}

// Two spellings of the rail of one wire wait for each other. Everything else that
// differs is another movement.
func TestTransferLock(t *testing.T) {
	wire := TransferID{"SANDBOX", "bank", "USD", "USD_ABA", "W1", 0}
	swift, chain := wire, TransferID{"SANDBOX", "vault", "USDT", "TRC20", "W1", 0}
	swift.Network = "USD_SWIFT"
	if wire.Key() == swift.Key() || wire.Lock() != swift.Lock() {
		t.Error("the rail divides the lock or not the identity")
	}
	seen := map[string]bool{wire.Lock(): true}
	for _, change := range []func(*TransferID){
		func(*TransferID) {}, func(x *TransferID) { x.Network = "ERC20" }, func(x *TransferID) { x.Asset = "TRX" }, func(x *TransferID) { x.ExternalTxID = "W2" },
		func(x *TransferID) { x.LineIndex = 1 }, func(x *TransferID) { x.Env = "PRODUCTION" }, func(x *TransferID) { x.ProviderAccount = "other" },
	} {
		x := chain
		change(&x)
		if seen[x.Lock()] {
			t.Error("shared", x)
		}
		seen[x.Lock()] = true
	}
	upper := chain
	upper.ExternalTxID = "w1"
	if upper.Lock() != chain.Lock() {
		t.Error("two spellings of one number")
	}
}
