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
	type nested struct{ inner Secret }
	key := WebhookKey{Version: "canary-version", Secret: []byte("canary-secret")}
	secret := NewSecret("canary-token")
	var log bytes.Buffer
	for _, logger := range []*slog.Logger{slog.New(slog.NewJSONHandler(&log, nil)), slog.New(slog.NewTextHandler(&log, nil))} {
		logger.Info("send", "secret", secret, "key", key, "nested", nested{secret})
	}
	raw, err := json.Marshal(struct{ Token Secret }{secret})
	if err != nil {
		t.Fatal(err)
	}
	out := log.String() + string(raw)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		out += fmt.Sprintf(verb+verb+verb, secret, key, nested{secret})
	}
	if strings.Contains(out, "canary") || strings.Contains(out, fmt.Sprintf("%x", "canary")) || !strings.Contains(out, hidden) {
		t.Fatal(out)
	}
	if secret.Reveal() != "canary-token" || (Secret{}).Reveal() != "" {
		t.Fatal("reveal")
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
		o := PayoutObservation{PayoutID: "P1", Outcome: c.outcome, Requested: Money{"USDT", dec(t, c.requested)},
			Settled: dec(t, c.settled), Failed: dec(t, c.failed), At: time.Unix(1, 0)}
		if o.Valid() != c.valid || o.Final() != c.final {
			t.Error("wrong classification", c, o.Valid(), o.Final())
		}
	}
	good := PayoutObservation{PayoutID: "P1", Outcome: Accepted, Requested: Money{"USDT", dec(t, "1")}, Cost: Money{"ETH", dec(t, "0.0004")}, At: time.Unix(1, 0)}
	if !good.Valid() {
		t.Fatal("gas in another asset")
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
	good := Transfer{ID: id, Kind: Deposit, Status: Booked, Amount: dec(t, "1"), Risk: RiskHigh, At: time.Unix(1, 0)}
	if !good.Valid() {
		t.Fatal("valid transfer")
	}
	for name, change := range map[string]func(*Transfer){
		"id": func(x *Transfer) { x.ID.ExternalTxID = "" }, "zero": func(x *Transfer) { x.Amount = amount.Decimal{} },
		"scale": func(x *Transfer) { x.Amount = dec(t, "0.0000001") }, "deducted": func(x *Transfer) { x.Deducted = dec(t, "-1") },
		"kind": func(x *Transfer) { x.Kind = "GIFT" }, "status": func(x *Transfer) { x.Status = "" },
		"risk": func(x *Transfer) { x.Risk = "MAYBE" }, "time": func(x *Transfer) { x.At = time.Time{} },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
}
