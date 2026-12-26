package convert

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func number(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.ParseSigned(text, amount.MaxScale)
	if err != nil {
		t.Fatal(text, err)
	}
	return d
}

func terms(t *testing.T, spread, fee string) Terms {
	t.Helper()
	return Terms{Spread: number(t, spread), Fee: number(t, fee), Min: number(t, "0.000001"), Max: number(t, "100000000000000"), PriceScale: 5}
}

// huge has as many digits as a computation can hold.
func huge(t *testing.T) amount.Decimal {
	t.Helper()
	d := number(t, strings.Repeat("9", 38))
	for range 2 {
		var err error
		if d, err = d.Mul(d); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// Whoever buys pays the ask and whoever sells gets the bid, never the middle, the
// other end or one dollar.
func TestConvertPriceSides(t *testing.T) {
	seen := market.Peg{Bid: number(t, "0.99921"), Ask: number(t, "0.9993"), At: time.Unix(1, 0), Until: time.Unix(6, 0), Version: 1, Sources: "kraken"}
	for side, want := range map[Side]string{Buy: "0.9993", Sell: "0.99921"} {
		if got, err := Reference(side, seen); err != nil || got.String() != want {
			t.Error(side, got, err)
		}
	}
	if _, err := Reference("SWAP", seen); !errors.Is(err, ErrInvalid) {
		t.Error("unknown side", err)
	}
	if _, err := Reference(Buy, market.Peg{}); !errors.Is(err, ErrInvalid) {
		t.Error("no range", err)
	}
}

func TestConvertRounding(t *testing.T) {
	for _, c := range []struct {
		side                                      Side
		paid, price, spread, fee, rate, gross, at string
		net                                       string
	}{
		{Buy, "1000", "0.9993", "0.001", "0.0005", "1.0002993", "999.700789", "0.499851", "999.200938"},
		{Sell, "1000", "0.99921", "0.001", "0.0005", "0.99821079", "998.21", "0.5", "997.71"},
		// Even, without a fee, and one that does not end.
		{Buy, "200", "1", "0", "0", "1", "200", "0", "200"},
		{Buy, "1", "0.9", "0", "0", "0.9", "1.111111", "0", "1.111111"},
		{Sell, "0.019999", "1", "0", "0", "1", "0.01", "0", "0.01"},
	} {
		got, err := terms(t, c.spread, c.fee).Convert(c.side, number(t, c.paid), number(t, c.price))
		if err != nil || got.Rate.String() != c.rate || got.Gross.String() != c.gross || got.Fee.String() != c.at || got.Net.String() != c.net {
			t.Error(c.side, c.paid, got.Rate, got.Gross, got.Fee, got.Net, err)
		}
	}
}

// The same examples that the page and the database are checked against.
func TestConvertExamples(t *testing.T) {
	raw, err := os.ReadFile("../../../../contracts/examples/convert.json")
	var rows []struct {
		Name, FromCurrency, FromAmount, Rate, FeeAmount, ToAmount string
		Valid                                                     bool
	}
	if err != nil || json.Unmarshal(raw, &rows) != nil {
		t.Fatal(err)
	}
	valid := 0
	for _, row := range rows {
		if !row.Valid {
			continue
		}
		valid++
		side := map[string]Side{"USD": Buy, "USDT": Sell}[row.FromCurrency]
		x := terms(t, "0", "0")
		x.PriceScale = RateScale
		got, err := x.Convert(side, number(t, row.FromAmount), number(t, row.Rate))
		sum, e := number(t, row.FeeAmount).Add(number(t, row.ToAmount))
		if err != nil || e != nil || got.Gross.Cmp(sum) != 0 {
			t.Error(row.Name, got.Gross, sum, err)
		}
	}
	if valid < 10 {
		t.Fatal("examples are missing", valid)
	}
}

func TestConvertScale(t *testing.T) {
	ok := terms(t, "0.0010001", "0")
	if got, err := ok.Convert(Buy, number(t, "100"), number(t, "1.00001")); err != nil || got.Rate.String() != "1.001010110001" {
		t.Fatal(got, err)
	}
	digits := ok
	digits.Spread = number(t, "0.00100001")
	limits := ok
	limits.Min, limits.Max = number(t, "10"), number(t, "20")
	for name, c := range map[string]struct {
		terms       Terms
		side        Side
		paid, price string
		want        error
	}{
		"price beyond the terms":   {ok, Buy, "100", "1.000001", ErrDigits},
		"price though a rate fits": {terms(t, "0.002", "0"), Buy, "100", "1.000001", ErrDigits},
		"rate beyond the contract": {digits, Buy, "100", "1.00001", ErrDigits},
		"unknown side":             {ok, "SWAP", "100", "1", ErrInvalid},
		"no price":                 {ok, Buy, "100", "0", ErrInvalid},
		"parts of a cent":          {ok, Buy, "100.001", "1", ErrInvalid},
		"parts of a coin":          {ok, Sell, "100.0000001", "1", ErrInvalid},
		"below the limit":          {limits, Buy, "9.99", "1", ErrLimit},
		"above the limit":          {limits, Buy, "20.01", "1", ErrLimit},
		"spread of everything":     {terms(t, "1", "0"), Sell, "100", "1", ErrInvalid},
		"less than a cent":         {ok, Sell, "0.001", "1", ErrTooSmall},
		"nothing after the fee":    {terms(t, "0", "0.5"), Sell, "0.01", "1", ErrTooSmall},
	} {
		_, err := c.terms.Convert(c.side, number(t, c.paid), number(t, c.price))
		if !errors.Is(err, c.want) {
			t.Error(name, err)
		}
	}
	for name, at := range map[string]string{"at the lower limit": "10", "at the upper limit": "20"} {
		if _, err := limits.Convert(Buy, number(t, at), number(t, "1")); err != nil {
			t.Error(name, err)
		}
	}
	// What cannot be computed exactly is refused and never cut.
	vast := Terms{Spread: huge(t), Max: huge(t)}
	if _, err := vast.Convert(Buy, number(t, "100"), huge(t)); !errors.Is(err, ErrInvalid) {
		t.Error("vast rate", err)
	}
	vast.Spread, vast.PriceScale = amount.Decimal{}, 3
	if _, err := vast.Convert(Buy, huge(t), number(t, "0.001")); !errors.Is(err, ErrInvalid) {
		t.Error("vast payment", err)
	}
}

func TestConvertAverage(t *testing.T) {
	book := func(rows ...string) (out []market.Level) {
		for i := 0; i < len(rows); i += 2 {
			out = append(out, market.Level{Price: number(t, rows[i]), Quantity: number(t, rows[i+1])})
		}
		return out
	}
	asks, bids := book("0.9993", "100", "0.9995", "200", "1.2", "900"), book("0.9992", "100", "0.9991", "200")
	for _, c := range []struct {
		side     Side
		levels   []market.Level
		quantity string
		want     string
	}{
		{Buy, asks, "50", "0.9993"}, {Buy, asks, "100", "0.9993"}, {Buy, asks, "150", "0.999367"}, {Buy, asks, "300", "0.999434"},
		{Sell, bids, "150", "0.999166"}, {Sell, bids, "300", "0.999133"},
	} {
		if got, err := Average(c.side, c.levels, number(t, c.quantity), 6); err != nil || got.String() != c.want {
			t.Error(c.side, c.quantity, got, err)
		}
	}
	big := huge(t)
	for name, c := range map[string]struct {
		side     Side
		levels   []market.Level
		quantity amount.Decimal
		want     error
	}{
		"beyond the book": {Sell, bids, number(t, "300.000001"), ErrDepth}, "no book": {Buy, nil, number(t, "1"), ErrDepth},
		"unknown side": {"SWAP", asks, number(t, "1"), ErrInvalid}, "nothing": {Buy, asks, number(t, "0"), ErrInvalid},
		"too large": {Buy, []market.Level{{Price: number(t, "99"), Quantity: big}}, big, ErrInvalid},
	} {
		if _, err := Average(c.side, c.levels, c.quantity, 6); !errors.Is(err, c.want) {
			t.Error(name, err)
		}
	}
}
