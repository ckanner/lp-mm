package pageimage

import "testing"

func TestReason(t *testing.T) {
	if got := Damaged.Error(); got != "no picture of this page: DAMAGED" {
		t.Error(got)
	}
}
