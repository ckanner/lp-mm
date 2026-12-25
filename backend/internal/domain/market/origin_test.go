//go:build simulation || integration

package market

import "testing"

func TestSyntheticOrigin(t *testing.T) {
	t.Cleanup(func() { SyntheticOrigin = "" })
	for _, tc := range []struct {
		linked, origin string
		want           bool
	}{{"", "", false}, {"", "fixture", false}, {"fixture", "", false}, {"fixture", "kraken", false}, {"fixture", "fixture", true}} {
		SyntheticOrigin = tc.linked
		if got := Synthetic(tc.origin); got != tc.want {
			t.Errorf("origin %q with %q: %v", tc.origin, tc.linked, got)
		}
	}
}
