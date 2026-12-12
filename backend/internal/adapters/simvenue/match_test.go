package simvenue

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func TestInvalidConstantCannotSilentlyBecomeZero(t *testing.T) {
	defer func() {
		if got := recover(); got != amount.ErrSyntax {
			t.Fatalf("fixture did not stop on bad literal: %v", got)
		}
	}()
	exact(amount.Parse("NaN", 0))
}
