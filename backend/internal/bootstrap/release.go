//go:build !simulation

package bootstrap

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// A release has no simulated venue, no rehearsal and no fixed price, balance,
// payment or address. This file is all that stands in their place. Each function
// is empty or refuses. The test program has its own version of every one behind
// the tag simulation, mostly in synthetic.go.

type simulatedSites struct{}
type simulatedInput struct{}

func syntheticMode() bool       { return false }
func syntheticName() string     { return "" }
func syntheticStock() [2]string { return [2]string{} }

// Without prices no quote can be given until a real book replaces this one.
func localBook(int64, int64, time.Time) market.Snapshot { return market.Snapshot{} }

func localBootstrap(context.Context, Config, features) error { return errSimulation }

func (simulatedInput) prepareRehearsal() error { return nil }

func (simulatedInput) rehearse(context.Context, localFacts, time.Time) error { return nil }

// Runtime.start has refused the synthetic market before. Should a worker for it
// exist all the same, its first job stops it.
func (simulatedSites) syntheticInventory() localJob {
	return localJob{period: time.Second, work: func(context.Context, time.Time) error { return errSimulation }}
}
