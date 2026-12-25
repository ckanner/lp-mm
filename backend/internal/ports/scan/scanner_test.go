package scan

import (
	"strings"
	"testing"
)

func TestLabel(t *testing.T) {
	for said, want := range map[string]string{
		"ClamAV 1.4.3/27500/Tue Dec 23 09:00:00 2025": "ClamAV 1.4.3/27500/Tue Dec 23 09:00:00 2025",
		" /-_.:x": "x", "": "", "...": "", "病毒 a": "a", "a\nb\"c'é(1)": "a_b_c___1_", strings.Repeat("é", 9) + "Z9": "Z9",
		strings.Repeat("a", 300): strings.Repeat("a", 256),
	} {
		if got := Label(said); got != want {
			t.Errorf("%q became %q", said, got)
		}
	}
}
