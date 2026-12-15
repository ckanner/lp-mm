package cex

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestManagedLoopbackNamespace(t *testing.T) {
	const origin = "http://127.0.0.1:7"
	for _, tc := range [][3]string{
		{"https://example.invalid", "unit", "desk"},
		{"http://127.0.0.2:7", "unit", "desk"},
		{origin, "a:b", "c"}, {origin, "a", "b:c"},
		{origin, "a/b", "desk"}, {origin, "", "desk"},
		{origin, strings.Repeat("x", 32), strings.Repeat("y", 23)},
	} {
		if c, e := NewManagedLoopback(tc[0], tc[1], tc[2], rules(), time.Now); c != nil || !errors.Is(e, venue.ErrInvalid) {
			t.Fatal("invalid managed identity was accepted")
		}
	}
	if c, e := NewManagedLoopback(origin, strings.Repeat("x", 32), strings.Repeat("y", 22), rules(), time.Now); e != nil || len(c.Key("H-1").Account) != 64 {
		t.Fatal("canonical boundary rejected", e)
	}
	old, legacy := fixture(t, func(http.ResponseWriter, *http.Request) { t.Error("foreign account reached transport") })
	c, e := NewManagedLoopback(old.base, "batch1", "desk", rules(), old.now)
	if e != nil {
		t.Fatal(e)
	}
	c.transport = old.transport
	key := c.Key(legacy.Key.ClientID)
	if key.Account != "loopback:batch1:desk" || legacy.Key.Account != "loopback/batch1/desk" || key.Venue != legacy.Key.Venue {
		t.Fatal("ambiguous namespace")
	}
	if _, e = c.SendOnce(t.Context(), legacy); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	if _, e = old.Lookup(t.Context(), key); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	other, e := NewManagedLoopback(old.base, "batch2", "desk", rules(), old.now)
	if e != nil {
		t.Fatal(e)
	}
	other.transport = old.transport
	if _, e = other.Lookup(t.Context(), key); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	if _, e = other.Cancel(t.Context(), key); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
}

func TestManagedPrivateAliases(t *testing.T) {
	seq := NewKrakenSequence(0)
	cfg := accountConfig()
	for _, makeClient := range []func(ReplayAccount) (interface{ Key(string) venue.Key }, error){
		func(c ReplayAccount) (interface{ Key(string) venue.Key }, error) { return NewManagedBitstamp(c) },
		func(c ReplayAccount) (interface{ Key(string) venue.Key }, error) { return NewManagedKraken(c, seq) },
	} {
		for _, mutate := range []func(*ReplayAccount){
			func(c *ReplayAccount) { c.Origin = "https://example.invalid" },
			func(c *ReplayAccount) { c.Batch = "z:a" },
			func(c *ReplayAccount) { c.Alias = "x/z" },
			func(c *ReplayAccount) { c.Batch = strings.Repeat("x", 32); c.Alias = strings.Repeat("y", 23) },
			func(c *ReplayAccount) { c.Original = nil },
		} {
			bad := cfg
			mutate(&bad)
			if _, err := makeClient(bad); !errors.Is(err, venue.ErrInvalid) {
				t.Fatal("unexpected managed binding", err)
			}
		}
		api, err := makeClient(cfg)
		if err != nil || api.Key("H-1").Account != "loopback:A:desk" {
			t.Fatal("invalid canonical alias", err)
		}
	}
}
