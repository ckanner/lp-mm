package bootstrap

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func pegBook(at time.Time, bid, ask string) venue.Book {
	return venue.Book{Pair: pegSymbol, Session: 1, Version: 1, At: at, Bids: []venue.Level{{Price: fixed(bid), Quantity: fixed("9")}}, Asks: []venue.Level{{Price: fixed(ask), Quantity: fixed("9")}}}
}

func TestPegSelection(t *testing.T) {
	at := time.Unix(1000, 0).UTC()
	p := &pegBoard{latest: map[string]venue.Book{}}
	expect := func(now time.Time, bid, ask, sources string, seen time.Time, version int64) {
		t.Helper()
		got := p.current(now)
		if sources == "" {
			if got != (market.Peg{}) {
				t.Fatal("made up a rate", got)
			}
			return
		}
		if !got.Valid() || got.Bid.String() != bid || got.Ask.String() != ask || got.Sources != sources || !got.At.Equal(seen) || got.Until.Sub(got.At) != 5*time.Second || got.Version != version {
			t.Fatal(got)
		}
	}
	// Three missing sources are not one dollar.
	expect(at, "", "", "", at, 0)
	if (*pegBoard)(nil).current(at) != (market.Peg{}) {
		t.Fatal("no board, yet a rate")
	}
	p.put("kraken-usdt", pegBook(at, "0.99888", "0.99889"))
	expect(at, "0.99888", "0.99889", "kraken", at, 1)
	expect(at.Add(time.Second), "0.99888", "0.99889", "kraken", at, 1)
	later := at.Add(time.Second)
	p.put("bitstamp-usdt", pegBook(later, "0.99889", "0.99892"))
	p.put("coinbase-usdt", pegBook(later, "0.99886", "0.99887"))
	// The worse side of every source, dated by the oldest image.
	expect(later, "0.99886", "0.99892", "bitstamp,coinbase,kraken", at, 2)
	// An older image never replaces a newer one.
	p.put("coinbase-usdt", pegBook(at, "0.5", "0.6"))
	expect(later, "0.99886", "0.99892", "bitstamp,coinbase,kraken", at, 2)
	// The first source is lost. After three seconds the more recent ones replace it.
	expect(at.Add(3*time.Second-time.Nanosecond), "0.99886", "0.99892", "bitstamp,coinbase,kraken", at, 2)
	expect(at.Add(3*time.Second), "0.99886", "0.99892", "bitstamp,coinbase", later, 3)
	// With nothing more recent, an image counts for four seconds.
	expect(later.Add(3*time.Second), "0.99886", "0.99892", "bitstamp,coinbase", later, 3)
	expect(later.Add(4*time.Second-time.Nanosecond), "0.99886", "0.99892", "bitstamp,coinbase", later, 3)
	// An image from the future is not an observation.
	expect(at.Add(-time.Second), "", "", "", at, 0)
	expect(later.Add(4*time.Second), "", "", "", at, 0)
}

func TestPegDisagreement(t *testing.T) {
	at := time.Unix(1000, 0).UTC()
	for _, tc := range []struct {
		bid, ask string
		usable   bool
	}{{"0.9949", "0.9951", true}, {"1.0049", "1.0051", true}, {"0.9949", "0.99509", false}, {"1.0049", "1.00511", false}, {"99999999999999999999.999999999999999999", "99999999999999999999.999999999999999999", false}} {
		p := &pegBoard{latest: map[string]venue.Book{}}
		p.put("kraken-usdt", pegBook(at, "0.9999", "1.0001"))
		p.put("coinbase-usdt", pegBook(at, tc.bid, tc.ask))
		if got := p.current(at); got.Valid() != tc.usable {
			t.Fatal(tc, got)
		}
		// A slow source no longer sets the rate, but it can still contradict it.
		slow := at.Add(3 * time.Second)
		p.put("kraken-usdt", pegBook(slow, "0.9999", "1.0001"))
		if got := p.current(slow); got.Valid() != tc.usable || tc.usable && got.Sources != "kraken" {
			t.Fatal("slow", tc, got)
		}
		// After four seconds it is gone and contradicts nothing.
		gone := at.Add(4 * time.Second)
		if got := p.current(gone); !got.Valid() || got.Sources != "kraken" {
			t.Fatal("gone", tc, got)
		}
	}
}

func TestPegWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &seedTrace{t: t}
		db := &persistentDB{revision: 19, btc: "1", usdt: "5000"}
		r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}, mode: "kraken"}
		r.trading = postgres.New(db)
		r.pin = func(context.Context, int64) error { return nil }
		start := time.Now()
		read := func(ctx context.Context, mode string, id uint64, send func(venue.Book) error) error {
			switch mode {
			case "kraken":
				for range 9 {
					if err := send(venue.Book{Pair: symbol, Session: id, Version: uint64(time.Since(start)) + 1, At: time.Now().UTC(),
						Bids: []venue.Level{{Price: fixed("88"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("99"), Quantity: fixed("2")}}}); err != nil {
						return err
					}
					time.Sleep(time.Second)
				}
				<-ctx.Done()
			case "kraken-usdt":
				// One image, then an outage without any callback.
				if time.Since(start) < time.Second {
					return send(pegBook(time.Now().UTC(), "0.9988", "0.9989"))
				}
			case "bitstamp-usdt":
				b := pegBook(time.Now().UTC(), "0.5", "0.5001")
				b.Pair = "USDC/USDT"
				return send(b)
			case "coinbase-usdt":
				return send(venue.Book{Pair: pegSymbol, At: time.Now()})
			}
			return errors.Join(venue.ErrUnavailable, ctx.Err())
		}
		err := r.runFeed(t.Context(), func(ctx context.Context) error {
			time.Sleep(8500 * time.Millisecond)
			return errConfig
		}, read)
		if err != errConfig || len(trace.books) != 9 {
			t.Fatal(err, len(trace.books))
		}
		// The outage removes the rate from the book, never the book itself.
		for i, b := range trace.books {
			if i > 0 && i < 4 && (!b.Peg.Valid() || b.Peg.Bid.String() != "0.9988" || b.Peg.Sources != "kraken") || i >= 4 && b.Peg != (market.Peg{}) || !b.Complete(5) {
				t.Fatal(i, b.Peg)
			}
		}
	})
}

func TestPegObservation(t *testing.T) {
	db := &persistentDB{revision: 19, btc: "1", usdt: "5000"}
	r := persistentService{localSites: testSites(t, &seedTrace{t: t}), db: localCluster{ops: db}}
	for _, tc := range []struct {
		name            string
		bid, ask        string
		at, until       int64
		from, to        int64
		usable, visible bool
	}{
		{"inventory is newer", "0.9988", "0.9989", 900, 1900, 1000, 1900, true, true},
		{"range is newer", "0.9988", "0.9989", 1500, 2500, 1500, 2000, true, true},
		{"missing", "", "", 0, 0, 0, 0, false, true},
		{"crossed", "0.9989", "0.9988", 900, 1900, 0, 0, false, true},
		{"unreadable", "x", "0.9988", 900, 1900, 0, 0, false, true},
	} {
		db.peg, db.pegAt, db.pegUntil = [2]string{tc.bid, tc.ask}, tc.at, tc.until
		in := r.marketInputs(t.Context())(issuer)
		m, ok := in.Observations["USDT"]
		if ok != tc.usable || (in.Live[feed()] == 19) != tc.visible {
			t.Fatal(tc.name, in)
		}
		// The configured price never stands in for the one just read.
		if c, priced := in.Controls[symbol]; priced != tc.usable || priced && (c.USDPerBase.Long.String() != "9.988" || c.USDPerBase.Short.String() != "19.978" || c.USDPerBase.Version != 4 || c.At.UnixMicro() != max(950, tc.at) || c.Until.UnixMicro() != tc.until) {
			t.Fatal(tc.name, c)
		}
		if ok && (m.Price.String() != tc.bid || m.High.String() != tc.ask || m.At.UnixMicro() != tc.from || m.Until.UnixMicro() != tc.to || m.Origin != "kraken" || m.Version != 6 || m.Inventory.String() != "5000") {
			t.Fatal(tc.name, m)
		}
	}
}
