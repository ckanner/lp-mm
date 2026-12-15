package receipts

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
)

// The fixture uses literal external wire bytes, independently of the decoder.
type sample struct {
	policy, body, instance, key string
	sign                        ed25519.PrivateKey
	now                         time.Time
}

func example(t *testing.T) sample {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clear(priv) })
	f := sample{instance: strings.Repeat("ab", 32), key: hex.EncodeToString(pub), sign: priv,
		now: time.Date(2026, 12, 15, 10, 3, 4, 0, time.UTC)}
	f.policy = fmt.Sprintf(`{"Instance":"%s","Entity":"issuer","Verifier":"receipt-source","Party":"client",`+
		`"ExternalID":"alpha-demo","ExternalVersion":"1","LedgerKey":"inventory","Counter":"customer-usdt",`+
		`"Source":"user-credit","PublicKey":"%s","ValidFrom":"2026-12-15T10:00:00.000Z","ValidUntil":"2026-12-15T11:00:00.000Z"}`, f.instance, f.key)
	f.body = fmt.Sprintf(`{"Policy":"%x","Kind":"RECEIPT","Currency":"USDT","Network":"ETHEREUM","Proof":"incoming-a",`+
		`"Reference":"%s","Amount":"1.000001","OccurredAt":"2026-12-15T10:00:00.000Z","IssuedAt":"2026-12-15T10:03:04.000Z"}`,
		sha256.Sum256([]byte(f.policy)), strings.Repeat("c", 64))
	return f
}

func (f sample) signed(body string) string {
	sig := ed25519.Sign(f.sign, []byte("lpmm/receipt/v1\n"+body))
	return fmt.Sprintf(`{"Receipt":%s,"Signature":"%x"}`, body, sig)
}

func (f sample) deny(t *testing.T, policy, envelope string) {
	t.Helper()
	v, err := Verify([]byte(policy), []byte(envelope), f.instance, f.now)
	if err != ErrInvalid || !reflect.DeepEqual(v, mv.Verification{}) {
		t.Fatal("rejected observations must have a single public error and no provisional result")
	}
}

func TestVerify(t *testing.T) {
	f := example(t)
	want := mv.Verification{Entity: "issuer", Verifier: "receipt-source", Kind: "RECEIPT", Party: "client", Legs: []mv.Evidence{{
		Counter: "customer-usdt", OccurredAt: "2026-12-15T10:00:00.000Z",
		Leg: mv.Leg{LegID: "in", ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: "inventory",
			Channel: "ETHEREUM", Network: "ETHEREUM", Currency: "USDT", Source: "user-credit", Proof: "incoming-a",
			Reference: strings.Repeat("c", 64), Amount: "1.000001"},
	}}}
	policy, envelope := []byte(f.policy), []byte(f.signed(f.body))
	if Check(policy, f.instance, f.now) != nil {
		t.Fatal("valid policy rejected")
	}
	for range 2 {
		got, err := Verify(policy, envelope, f.instance, f.now)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("expected one unsealed inbound movement")
		}
	}
}

func TestLocalIssuer(t *testing.T) {
	f := example(t)
	policy := strings.Replace(f.policy, `"issuer"`, `"another-issuer"`, 1)
	if Check([]byte(policy), f.instance, f.now) != ErrInvalid {
		t.Fatal("unexpected authorization for a foreign issuer")
	}
	body := strings.Replace(f.body, fmt.Sprintf("%x", sha256.Sum256([]byte(f.policy))), fmt.Sprintf("%x", sha256.Sum256([]byte(policy))), 1)
	f.deny(t, policy, f.signed(body))
}

func TestAuthority(t *testing.T) {
	f := example(t)
	envelope := f.signed(f.body)
	for _, pair := range [][2]string{
		{"issuer", ""}, {"client", " "}, {"receipt-source", "operator"}, {"user-credit", "another-source"},
		{"alpha-demo", "bad.id"}, {`"1"`, `"01"`}, {`"1"`, `"0"`}, {`"1"`, `"9223372036854775807"`},
		{"inventory", "customer-usdt"}, {"customer-usdt", "/"}, {"inventory", "?"},
		{"10:00:00.000Z", "10:04:00.000Z"}, {"11:00:00.000Z", "10:03:04.000Z"},
		{"10:00:00.000Z", "10:00:00Z"}, {"11:00:00.000Z", "11:00:00.000+00:00"},
		{f.key, "abcd"}, {f.key, strings.Repeat("gg", 32)}, {f.key, strings.Repeat("AA", 32)},
		{f.instance, strings.Repeat("12", 32)}, {`"Party"`, `"party"`}, {`"Entity"`, `"Entity":"issuer","Entity"`},
		{`"Instance"`, `"Unknown":"","Instance"`},
	} {
		raw := strings.Replace(f.policy, pair[0], pair[1], 1)
		if Check([]byte(raw), f.instance, f.now) != ErrInvalid {
			t.Errorf("unchecked authority field %q", pair[1])
		}
		f.deny(t, raw, envelope)
	}
	for _, instance := range []string{"", strings.ToUpper(f.instance), strings.Repeat("z", 64)} {
		if Check([]byte(strings.Replace(f.policy, f.instance, instance, 1)), instance, f.now) != ErrInvalid {
			t.Fatal("invalid installation")
		}
	}
	if Check([]byte(f.policy), f.instance, f.now.Add(-184*time.Second)) != nil {
		t.Fatal("lower bound is inclusive")
	}
}

func TestSigningKeyEncoding(t *testing.T) {
	f := example(t)
	for _, encoded := range []string{
		strings.Repeat("00", 32), "01" + strings.Repeat("00", 31),
		"ec" + strings.Repeat("ff", 30) + "7f", "ed" + strings.Repeat("ff", 30) + "7f",
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
	} {
		raw, _ := hex.DecodeString(encoded)
		for range 2 {
			policy := strings.Replace(f.policy, f.key, hex.EncodeToString(raw), 1)
			if Check([]byte(policy), f.instance, f.now) != ErrInvalid {
				t.Fatal("unusable public key")
			}
			raw[31] ^= 0x80
		}
	}
}

func TestBindingAndSignature(t *testing.T) {
	f := example(t)
	envelope := f.signed(f.body)
	// A replacement scope is well formed and uses the same valid signer.
	for old, next := range map[string]string{"client": "next", "alpha-demo": "beta",
		`"1"`: `"2"`, "customer-usdt": "customer-other", "inventory": "clearing", "11:00": "12:00"} {
		policy := strings.Replace(f.policy, old, next, 1)
		if Check([]byte(policy), f.instance, f.now) != nil {
			t.Fatal("invalid test scope")
		}
		f.deny(t, policy, envelope)
	}
	f.deny(t, f.policy, example(t).signed(f.body))
	f.deny(t, f.policy, strings.Replace(envelope, "1.000001", "10", 1))
	f.deny(t, f.policy, fmt.Sprintf(`{"Receipt":%s,"Signature":"%x"}`, f.body, ed25519.Sign(f.sign, []byte(f.body))))
	for _, signature := range []string{"", "ff", strings.Repeat("GG", 64), strings.Repeat("00", 64)} {
		f.deny(t, f.policy, fmt.Sprintf(`{"Receipt":%s,"Signature":"%s"}`, f.body, signature))
	}
}

func TestSignedButOutsideContract(t *testing.T) {
	f := example(t)
	ref := strings.Repeat("c", 64)
	for _, pair := range [][2]string{
		{"RECEIPT", "DELIVERY"}, {"USDT", "BTC"}, {"ETHEREUM", "BITCOIN"},
		{"incoming-a", ""}, {"incoming-a", "12345678"}, {ref, "0x" + ref}, {ref, strings.ToUpper(ref)},
		{"10:00:00.000Z", "09:59:59.999Z"}, {"10:00:00.000Z", "10:03:04.001Z"},
		{"10:03:04.000Z", "10:03:04.001Z"}, {"10:03:04.000Z", "10:03:04Z"},
		{`"1.000001"`, `1`}, {`"Proof"`, `"Proof":"incoming-a","Proof"`}, {`"Kind"`, `"kind"`},
		{`"Proof"`, `"Pro\u006ff"`}, {`"Proof"`, `"Verifier":"receipt-source","Proof"`},
		{`"Proof"`, `"Counter":"customer-usdt","Proof"`}, {`"Proof"`, `"PublicKey":"bad","Proof"`},
	} {
		f.deny(t, f.policy, f.signed(strings.Replace(f.body, pair[0], pair[1], 1)))
	}
	for _, amount := range []string{"0", "-1", "+1", "0.0000001", "1.0", "01", "1e2", "NaN"} {
		f.deny(t, f.policy, f.signed(strings.Replace(f.body, "1.000001", amount, 1)))
	}
}

func TestEnvelopeLimits(t *testing.T) {
	f := example(t)
	env := f.signed(f.body)
	for _, raw := range []string{"", f.body, env + "\n", env + env, strings.Replace(env, "Signature", "signature", 1),
		strings.Replace(env, `"Receipt"`, `"Receipt":null,"Receipt"`, 1), strings.Repeat(" ", MaxBytes) + env} {
		f.deny(t, f.policy, raw)
	}
	for _, n := range []int{MaxBytes, MaxBytes + 1} {
		raw := strings.Replace(f.policy, "issuer", "issuer"+strings.Repeat("a", n-len(f.policy)), 1)
		if canonical([]byte(raw), &authority{}) != (n == MaxBytes) {
			t.Fatal("exact byte limit")
		}
	}
}

func TestAuthorizedRoutes(t *testing.T) {
	f := example(t)
	target := strings.Repeat("a", 64)
	for _, tc := range []struct {
		kind, currency, network, quantity string
	}{
		{"RECEIPT", "BTC", "BITCOIN", "0.00000001"},
		{"RECEIPT", "ETH", "ETHEREUM", "1"},
		{"DELIVERY", "USDT", "ETHEREUM", "-1.123456"},
		{"DELIVERY", "BTC", "BITCOIN", "-0.05"},
		{"DELIVERY", "ETH", "ETHEREUM", "-0.1"},
	} {
		outbound := tc.kind == "DELIVERY"
		var recipient, version, proof string
		policy := strings.TrimSuffix(f.policy, "}")
		if outbound {
			policy = strings.Replace(policy, "user-credit", "", 1)
			recipient, version, proof = "wallet", "1", target
		}
		policy += fmt.Sprintf(`,"Route":{"Kind":"%s","Currency":"%s","Network":"%s","RecipientID":"%s","RecipientVersion":"%s","TargetRef":"%s"}}`, tc.kind, tc.currency, tc.network, recipient, version, proof)
		body := strings.NewReplacer(fmt.Sprintf("%x", sha256.Sum256([]byte(f.policy))), fmt.Sprintf("%x", sha256.Sum256([]byte(policy))), "RECEIPT", tc.kind, "USDT", tc.currency, "ETHEREUM", tc.network, "1.000001", tc.quantity).Replace(f.body)
		sign := func(message string) string {
			signature := ed25519.Sign(f.sign, []byte("lpmm/receipt/v2\n"+message))
			return fmt.Sprintf(`{"Receipt":%s,"Signature":"%x"}`, message, signature)
		}
		v, err := Verify([]byte(policy), []byte(sign(body)), f.instance, f.now)
		if err != nil || v.Kind != tc.kind || len(v.Legs) != 1 {
			t.Fatal(tc, err)
		}
		e := v.Legs[0]
		if e.TargetRef != proof || e.Leg.RecipientID != recipient || e.Leg.RecipientVersion != version || e.Leg.Network != tc.network || e.Leg.Currency != tc.currency || e.Leg.Amount != tc.quantity || (e.Leg.LegID == "out") != outbound {
			t.Fatal(tc, e)
		}
		f.deny(t, policy, f.signed(body))
		f.deny(t, f.policy, sign(f.body))
		for _, pair := range [][2]string{{tc.kind, "DEPOSIT"}, {tc.network, "OTHER"}, {tc.currency, "USD"}, {tc.quantity, "0"}} {
			f.deny(t, policy, sign(strings.Replace(body, pair[0], pair[1], 1)))
		}
		bad := [][2]string{{tc.network, "OTHER"}, {tc.kind, "DEPOSIT"}, {`"Source":"`, `"Source":"invalid`}}
		if outbound {
			bad = append(bad, [2]string{"wallet", "bad.id"}, [2]string{`"RecipientVersion":"1"`, `"RecipientVersion":"01"`}, [2]string{target, strings.Repeat("A", 64)})
			changed := strings.Replace(policy, target, strings.Repeat("c", 64), 1)
			if Check([]byte(changed), f.instance, f.now) != nil {
				t.Fatal("bad test target")
			}
			f.deny(t, changed, sign(body))
		} else {
			bad = append(bad, [2]string{`"TargetRef":""`, `"TargetRef":"x"`}, [2]string{`"RecipientID":""`, `"RecipientID":"wallet"`})
		}
		for _, pair := range bad {
			if Check([]byte(strings.Replace(policy, pair[0], pair[1], 1)), f.instance, f.now) != ErrInvalid {
				t.Fatal("unchecked route", pair)
			}
		}
	}
}
