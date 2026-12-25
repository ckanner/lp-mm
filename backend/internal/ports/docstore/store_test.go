package docstore

import (
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestCheck(t *testing.T) {
	for _, area := range []Area{Quarantine, Clean} {
		for _, name := range []string{"A", "a-1_B", strings.Repeat("a", 64)} {
			if err := Check(area, name); err != nil {
				t.Error("refused", area, name)
			}
		}
		for _, name := range []string{"", "..", "../a", "a/b", "/a", "a.tmp", "-a", "a\n", "a b", strings.Repeat("a", 65)} {
			if err := Check(area, name); err != ports.ErrInvalid {
				t.Error("accepted", name)
			}
		}
	}
	for _, area := range []Area{"", "CLEAN", "clean/", "other"} {
		if err := Check(area, "a"); err != ports.ErrInvalid {
			t.Error("accepted", area)
		}
	}
}
