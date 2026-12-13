package simvenue_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
)

func TestWriteClockFence(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	for _, c := range []struct {
		name  string
		delta time.Duration
		stop  bool
		want  error
	}{
		{"last-valid", -time.Microsecond, false, nil},
		{"at-cut", 0, false, context.DeadlineExceeded},
		{"past-cut", time.Microsecond, false, context.DeadlineExceeded},
		{"canceled", -time.Microsecond, true, context.Canceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			cfg := simvenue.Fixture(50)
			cfg.Start = deadline.Add(-time.Second)
			count := 0
			cfg.Now = func() time.Time {
				count++
				if count == 1 {
					return cfg.Start
				}
				if count == 2 && c.stop {
					cancel()
				}
				return deadline.Add(c.delta).Add(time.Duration(count-2) * time.Microsecond)
			}
			s := start(t, cfg)
			o := order(cfg)
			_, err := s.SendOnce(ctx, o)
			if !errors.Is(err, c.want) {
				t.Fatal("wrong send outcome", err)
			}
			events := s.Trace()
			if c.want == nil {
				if len(events) < 2 || events[1] != s.LastWrite() || events[1].Kind != "WRITE" || events[1].At != deadline.Add(c.delta) || events[1].Key != o.Key || s.Stats().Writes != 1 {
					t.Fatal("wrong write time")
				}
				return
			}
			samples := count
			after := balances(t, s)
			if samples != 2 || len(events) != 1 || s.LastWrite() != (simvenue.Event{}) || s.Stats().Sends != 1 || s.Stats().Writes != 0 || cfg.BaseBalance != after[0].Available || cfg.QuoteBalance != after[1].Available || after[0].Frozen.Sign() != 0 || after[1].Frozen.Sign() != 0 {
				t.Fatal("expired or canceled send affected the venue")
			}
		})
	}
}
