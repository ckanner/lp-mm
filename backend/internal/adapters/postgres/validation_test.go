package postgres

import (
	"strings"
	"testing"
)

func TestPositiveDecimal(t *testing.T) {
	for _, bad := range []string{"", "-1", "+1", "0", "0.00", "0.0000000000000000001", "01", "1.", "1e-1", " 1", "1\n", "NaN", "Inf", "１", "1.２", strings.Repeat("1", 39), strings.Repeat("1", 21) + "." + strings.Repeat("2", 18)} {
		if validAmount(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{"1", "0.000000000000000001", "1.000", strings.Repeat("9", 38), strings.Repeat("9", 20) + "." + strings.Repeat("1", 18)} {
		if !validAmount(good) {
			t.Errorf("rejected %q", good)
		}
	}
}
