package preview

import "testing"

func TestRefused(t *testing.T) {
	if got := Refused("DAMAGED").Error(); got != "no picture of this page: DAMAGED" {
		t.Error(got)
	}
}
