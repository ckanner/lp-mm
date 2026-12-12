package operations

import "testing"

func TestVenueGrantKeys(t *testing.T) {
	key := func(owner, subject, pair, venue, routePair, account, inventory string) string {
		return VenueResourceID("issuer", owner, subject, pair, venue, routePair, account, inventory)
	}
	first := key("client", "client", "BTC/USDT", "alpha", "BTC/USDT", "demo", "inventory")
	want := ResourceID("issuer", "VENUE_ENABLED", "client", "client", "BTC/USDT@alpha@BTC/USDT@demo@inventory")
	if first != want {
		t.Fatal(first, want)
	}
	for _, id := range []string{
		key("another", "client", "BTC/USDT", "alpha", "BTC/USDT", "demo", "inventory"),
		key("client", "another", "BTC/USDT", "alpha", "BTC/USDT", "demo", "inventory"),
		key("client", "client", "BTC/EUR", "alpha", "BTC/USDT", "demo", "inventory"),
		key("client", "client", "BTC/USDT", "beta", "BTC/USDT", "demo", "inventory"),
		key("client", "client", "BTC/USDT", "alpha", "EUR/USD", "demo", "inventory"),
		key("client", "client", "BTC/USDT", "alpha", "BTC/USDT", "two", "inventory"),
		key("client", "client", "BTC/USDT", "alpha", "BTC/USDT", "demo", "money"),
	} {
		if first == id {
			t.Fatal("grant escaped resource")
		}
	}
}
