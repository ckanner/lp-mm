//go:build simulation || integration

package postgres

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// Without the harness values not even a test program knows a synthetic origin.
var linkable = []string{"", "fixture"}

func linkOrigin(t *testing.T, name string) {
	t.Helper()
	market.SyntheticOrigin = name
	t.Cleanup(func() { market.SyntheticOrigin = "" })
}
