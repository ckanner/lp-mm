//go:build simulation || integration

package marketdata_test

import "github.com/ckanner/lp-mm/backend/internal/domain/market"

func init() { market.SyntheticOrigin = "fixture" }
