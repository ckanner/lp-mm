package amount_test

import (
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func dec(t *testing.T, s string) amount.Decimal {
	t.Helper()
	d, err := amount.ParseSigned(s, amount.MaxScale)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return d
}

func check(t *testing.T, want string) func(amount.Decimal, error) {
	t.Helper()
	return func(d amount.Decimal, err error) {
		t.Helper()
		if err != nil || d.String() != want {
			t.Fatalf("want %s, got %s (%v)", want, d, err)
		}
	}
}

func TestStrictInput(t *testing.T) {
	for _, tc := range []struct {
		text  string
		scale int
		want  error
	}{
		{"", 2, amount.ErrSyntax}, {".1", 2, amount.ErrSyntax}, {"1.", 2, amount.ErrSyntax},
		{"1.2.3", 3, amount.ErrSyntax}, {"1,200.00", 2, amount.ErrSyntax}, {"01.0", 2, amount.ErrSyntax},
		{"١", 2, amount.ErrSyntax}, {"１２", 2, amount.ErrSyntax}, {"1_2", 2, amount.ErrSyntax},
		{"+1", 2, amount.ErrSyntax}, {"-1", 2, amount.ErrSyntax}, {"-0", 2, amount.ErrSyntax},
		{"NaN", 2, amount.ErrSyntax}, {"Inf", 2, amount.ErrSyntax}, {"Infinity", 2, amount.ErrSyntax},
		{"1e+2", 2, amount.ErrSyntax}, {"1E99999", 0, amount.ErrSyntax},
		{"1\t", 2, amount.ErrSyntax}, {" 1", 2, amount.ErrSyntax}, {"1\x00", 2, amount.ErrSyntax},
		{"1.0", 0, amount.ErrScale}, {"0.000", 2, amount.ErrScale}, {"1", -1, amount.ErrScale},
		{"1", amount.MaxScale + 1, amount.ErrScale},
		{strings.Repeat("9", amount.MaxDigits+1), 2, amount.ErrRange},
		{strings.Repeat("0", 10000), 0, amount.ErrRange},
	} {
		if got, err := amount.Parse(tc.text, tc.scale); !errors.Is(err, tc.want) || got != (amount.Decimal{}) {
			t.Errorf("Parse(%q,%d)=%s,%v; want %v", tc.text, tc.scale, got, err, tc.want)
		}
	}
	check(t, "0")(amount.Parse("0", 0))
	check(t, "0")(amount.ParseSigned("-0.00", 2))
	check(t, "-1.2")(amount.ParseSigned("-1.20", 2))
	check(t, "0.01")(amount.ParsePositive("0.01", 2))
	if _, err := amount.ParsePositive("0.0000", 4); !errors.Is(err, amount.ErrNonPositive) {
		t.Fatal(err)
	}
	if _, err := amount.ParsePositive("-0.1", 1); !errors.Is(err, amount.ErrSyntax) {
		t.Fatal(err)
	}
	if _, err := amount.ParseSigned("--1", 1); !errors.Is(err, amount.ErrSyntax) {
		t.Fatal(err)
	}
	top := strings.Repeat("9", amount.MaxDigits)
	check(t, top)(amount.Parse(top, 0))
	small := "0." + strings.Repeat("0", amount.MaxScale-1) + "1"
	check(t, small)(amount.Parse(small, amount.MaxScale))
}

func TestComparableAndFixed(t *testing.T) {
	var zero amount.Decimal
	if zero.String() != "0" || zero != dec(t, "0.00") || zero != zero.Neg() || zero.Sign() != 0 {
		t.Fatal("noncanonical zero")
	}
	a, b := dec(t, "120.00"), dec(t, "120")
	if a != b || a.Cmp(b) != 0 || a.Sign() != 1 || a.Neg().Sign() != -1 || a.Neg().Abs() != b {
		t.Fatal("noncanonical decimal")
	}
	if x := a.Neg(); x.Cmp(b) >= 0 || b.Cmp(x) <= 0 || x.Min(b) != x || b.Min(x) != x || x.Max(b) != b || b.Max(x) != b {
		t.Fatal("signed ordering")
	}
	for _, tc := range []struct {
		text  string
		scale int
		want  string
	}{
		{"0", 0, "0"}, {"0", 2, "0.00"}, {"0.2", 2, "0.20"}, {"-0.2", 4, "-0.2000"}, {"12512.50", 2, "12512.50"}, {"120", 2, "120.00"}, {"120", 0, "120"}, {"0.123", 3, "0.123"},
	} {
		got, err := dec(t, tc.text).Fixed(tc.scale)
		if err != nil || got != tc.want {
			t.Errorf("%s fixed(%d)=%q, %v", tc.text, tc.scale, got, err)
		}
	}
	if _, err := dec(t, "1.01").Fixed(1); !errors.Is(err, amount.ErrInexact) {
		t.Fatal(err)
	}
	if _, err := a.Fixed(-1); !errors.Is(err, amount.ErrScale) {
		t.Fatal(err)
	}
}

func TestWithinInputBounds(t *testing.T) {
	// Arithmetic may generate more digits or decimal places than the wire
	// format allows. Use the original canonical text parser as the oracle.
	values := []string{
		"0", "1", "0.1", "10", "0.000000000000000001", "0.000000001", "1.20",
		"12345678901234567890.123456789012345678",
		strings.Repeat("9", 19), strings.Repeat("9", 20), strings.Repeat("9", 38),
		"1" + strings.Repeat("0", 37),
	}
	for _, x := range values {
		for _, y := range values {
			product, err := dec(t, x).Mul(dec(t, y))
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range []amount.Decimal{product, product.Neg()} {
				_, err := amount.ParseSigned(d.String(), amount.MaxScale)
				if d.WithinInputBounds() != (err == nil) {
					t.Fatalf("bounds differ for %s, parser returned %v", d, err)
				}
			}
		}
	}
}

func TestFiatUnits(t *testing.T) {
	for _, code := range []string{"USD", "EUR", "GBP", "CAD", "CHF", "AUD", "HKD", "SGD", "JPY"} {
		scale, err := amount.FiatScale(code)
		want := 2
		if code == "JPY" {
			want = 0
		}
		if err != nil || scale != want {
			t.Fatalf("scale %s=%d/%v", code, scale, err)
		}
		_, err = amount.Parse("7.00", scale)
		if (code == "JPY") != errors.Is(err, amount.ErrScale) {
			t.Fatalf("%s precision: %v", code, err)
		}
	}
	for _, code := range []string{"", "jpy", "USD ", "USDT", "BTC", "CNY"} {
		if _, err := amount.FiatScale(code); !errors.Is(err, amount.ErrCurrency) {
			t.Fatalf("%q: %v", code, err)
		}
	}
	// L02: the JPY total is integral. The BTC quantity still has its own scale.
	btc, err := amount.ParsePositive("0.10", 8)
	if err != nil {
		t.Fatal(err)
	}
	check(t, "1051050")(btc.Mul(dec(t, "10510500")))
	// S05: HKD payments are independent of the USD exposure.
	hkd := dec(t, "54670.20")
	check(t, "24670.2")(hkd.Sub(dec(t, "30000")))
	check(t, "7009")(hkd.Div(dec(t, "7.80"), 2, amount.Exact))
	check(t, "800000")(dec(t, "792991").Add(dec(t, "7009")))
}

func TestArithmeticAndBounds(t *testing.T) {
	a, b := dec(t, "0.1"), dec(t, "0.2")
	check(t, "0.3")(a.Add(b))
	check(t, "-0.1")(a.Sub(b))
	check(t, "0")(a.Sub(a))
	check(t, "0.02")(a.Mul(b))
	check(t, "0")(a.Neg().Mul(amount.Decimal{}))
	check(t, "12512.5")(b.Mul(dec(t, "62562.50")))
	// Keep the full tail until the client-facing price is chosen (X05).
	price, err := dec(t, "100.05").Mul(dec(t, "1.0005"))
	if err != nil || price.String() != "100.100025" {
		t.Fatal(price, err)
	}
	check(t, "100.11")(price.Round(2, amount.Ceiling))
	check(t, "100.1")(price.Round(2, amount.Floor))
	check(t, "1")(dec(t, "10").Div(dec(t, "10"), 0, amount.Exact))
	check(t, "0.001")(dec(t, "1").Div(dec(t, "1000"), 3, amount.Exact))
	for _, tc := range []struct {
		start string
		ratio string
	}{
		{strings.Repeat("9", 38), "10"}, {"0.000000000000000001", "0.1"}, {"1.000000000000000001", "1.000000000000000001"},
	} {
		d := dec(t, tc.start)
		for i := 0; i < 2; i++ {
			d, err = d.Mul(d)
			if err != nil {
				t.Fatalf("unexpected overflow on %s: %v", tc.start, err)
			}
		}
		if _, err := d.Mul(dec(t, tc.ratio)); !errors.Is(err, amount.ErrRange) {
			t.Fatalf("missing range error on %s: %v", tc.start, err)
		}
	}
}

func TestDivAndRound(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		scale int
		mode  amount.Rounding
		want  string
	}{
		{"1", "3", 2, amount.Floor, "0.33"}, {"1", "3", 2, amount.Ceiling, "0.34"},
		{"1", "-3", 2, amount.Ceiling, "-0.33"}, {"-1", "3", 2, amount.Floor, "-0.34"},
		{"-1", "-3", 2, amount.Ceiling, "0.34"}, {"-1", "3", 2, amount.TowardZero, "-0.33"},
		{"1", "8", 2, amount.HalfEven, "0.12"}, {"3", "8", 2, amount.HalfEven, "0.38"},
		{"-5", "2", 0, amount.HalfEven, "-2"}, {"-7", "2", 0, amount.HalfEven, "-4"},
		{"0.0005", "1", 0, amount.Floor, "0"}, {"0.0005", "1", 0, amount.Ceiling, "1"},
		{"1", "0.00001", 0, amount.Exact, "100000"}, {"0", "-1", 0, amount.Exact, "0"},
		{"0.499999999999999999", "1", 0, amount.HalfEven, "0"},
		{"0.500000000000000001", "1", 0, amount.HalfEven, "1"},
	} {
		check(t, tc.want)(dec(t, tc.a).Div(dec(t, tc.b), tc.scale, tc.mode))
	}
	one := dec(t, "1")
	if _, err := one.Div(dec(t, "3"), 2, amount.Exact); !errors.Is(err, amount.ErrInexact) {
		t.Fatal(err)
	}
	if _, err := one.Div(amount.Decimal{}, 0, amount.Exact); !errors.Is(err, amount.ErrZeroDivisor) {
		t.Fatal(err)
	}
	if _, err := one.Round(-1, amount.Ceiling); !errors.Is(err, amount.ErrScale) {
		t.Fatal(err)
	}
	if _, err := one.Round(1000000, amount.Ceiling); !errors.Is(err, amount.ErrScale) {
		t.Fatal(err)
	}
	if _, err := one.Round(2, amount.Rounding(99)); !errors.Is(err, amount.ErrRounding) {
		t.Fatal(err)
	}
}

func TestConcurrentCopies(t *testing.T) {
	s := strings.Repeat("9", 38)
	a, b := dec(t, s), dec(t, "0.01")
	var g sync.WaitGroup
	for range 8 {
		g.Go(func() {
			x, err := a.Sub(b)
			if err != nil || x.String() != s[:37]+"8.99" {
				t.Errorf("large coefficient %s, %v", x, err)
			}
			if a.Neg().String() != "-"+s || a.String() != s {
				t.Error("aliased operand")
			}
		})
	}
	g.Wait()
}

// Cross-check signed division using rational arithmetic, independently of apd.
func FuzzDirectedDivision(f *testing.F) {
	f.Add(int64(1), int64(3), uint8(2))
	f.Add(int64(-10), int64(3), uint8(0))
	f.Add(int64(0), int64(-2), uint8(9))
	f.Add(int64(-9223372036854775808), int64(1), uint8(17))
	f.Fuzz(func(t *testing.T, a, b int64, places uint8) {
		if b == 0 {
			return
		}
		scale := int(places) % 19
		x, y := dec(t, strconv.FormatInt(a, 10)), dec(t, strconv.FormatInt(b, 10))
		exact := new(big.Rat).SetFrac(big.NewInt(a), big.NewInt(b))
		step := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil))
		for _, mode := range []amount.Rounding{amount.Ceiling, amount.Floor} {
			q, err := x.Div(y, scale, mode)
			if err != nil {
				t.Fatal(err)
			}
			actual, ok := new(big.Rat).SetString(q.String())
			if !ok {
				t.Fatal(q)
			}
			diff := new(big.Rat).Sub(actual, exact)
			if mode == amount.Floor {
				diff.Neg(diff)
			}
			if diff.Sign() < 0 || diff.Cmp(step) >= 0 {
				t.Fatalf("%s / %s at %d = %s (mode %v)", x, y, scale, q, mode)
			}
		}
	})
}

// The acceptance grammar is checked independently from production's
// coefficient parser. Successful values must reproduce the original text
// exactly at its supplied precision, including any trailing zeros.
func FuzzParse(f *testing.F) {
	re := regexp.MustCompile("^(0|[1-9][0-9]*)([.][0-9]+)?$")
	for _, s := range []string{"0", "1", "-1", "+1", "0.00", "1.50", "00.10", "1.2.3", "", "9E99", "１２", "1_0", strings.Repeat("9", 38)} {
		f.Add(s, uint8(2))
	}
	f.Fuzz(func(t *testing.T, s string, rawScale uint8) {
		scale := int(rawScale)
		n, err := amount.Parse(s, scale)
		whole, part, _ := strings.Cut(s, ".")
		want := len(whole)+len(part) <= 38 && scale <= 18 && len(part) <= scale && re.MatchString(s)
		if (err == nil) != want {
			t.Fatalf("%q scale %d accepted=%t", s, scale, err == nil)
		}
		if !want {
			return
		}
		if out, err := n.Fixed(len(part)); err != nil || out != s {
			t.Fatalf("%q -> %q (%v)", s, out, err)
		}
	})
}

func TestCashInputScales(t *testing.T) {
	for currency, want := range map[string]int{"BTC": 8, "USDT": 6, "ETH": 18, "JPY": 0, "CHF": 2, "btc": -1, "UNSET": -1} {
		got := amount.CashScale(currency)
		if got != want {
			t.Fatal(currency, got)
		}
		if _, err := amount.ParsePositive("1", got); (err == nil) != (want >= 0) {
			t.Fatal(currency, err)
		}
	}
}
