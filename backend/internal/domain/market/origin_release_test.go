//go:build !simulation && !integration

package market

import "testing"

func TestReleaseHasNoSyntheticOrigin(t *testing.T) {
	if SyntheticOrigin != "" {
		t.Fatal("a release knows the origin of a simulated book", SyntheticOrigin)
	}
	for _, origin := range []string{"", "fixture", "kraken"} {
		if Synthetic(origin) {
			t.Fatal("a release takes an origin for a simulated book", origin)
		}
	}
}
