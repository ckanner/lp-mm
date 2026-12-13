//go:build integration && pgrestart

package integration

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Query traces carry only category and duration. SQL text, bind values,
// account identity and venue request data never enter pressure evidence.
type pressureQueryKey struct{}
type pressureQueryStats struct {
	before                      time.Time
	category                    string
	calls                       int
	total, quota, risk, longest int64
}
type pressureTracer struct{}

func (pressureTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	s, _ := ctx.Value(pressureQueryKey{}).(*pressureQueryStats)
	if s == nil {
		return ctx
	}
	s.before = time.Now()
	s.category = ""
	if raw, ok := strings.CutPrefix(q.SQL, "-- name: "); ok {
		name, _, _ := strings.Cut(raw, " ")
		switch name {
		case "LockBudget", "LockCapacity":
			s.category = "budget"
		case "LockRiskBook", "LockRiskPosition", "LockHedgeSource", "LockTradingStock":
			s.category = "risk"
		}
	}
	return ctx
}
func (pressureTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	s, _ := ctx.Value(pressureQueryKey{}).(*pressureQueryStats)
	if s == nil {
		return
	}
	ns := time.Since(s.before).Nanoseconds()
	s.calls++
	s.total += ns
	s.longest = max(s.longest, ns)
	switch s.category {
	case "budget":
		s.quota += ns
	case "risk":
		s.risk += ns
	}
}
func (s *pressureQueryStats) annotate(r pressureRow) {
	r["sql_calls"], r["sql_ns"], r["budget_ns"], r["risk_ns"], r["longest_sql_ns"] = s.calls, s.total, s.quota, s.risk, s.longest
}

// Sample only test-client backend IDs on a separate observer connection.
// A lock sample establishes contention. No elapsed interval is labelled
// "lock time" by extrapolating intermittent observations.
type pressureObservation struct {
	at                     int64
	pid                    int32
	lock, io, quoteBlocker bool
}

func (p *pressureRun) observeCustomers() func([]pressureAnswer) {
	var orderPIDs, quotePIDs []int32
	for _, c := range p.customers {
		orderPIDs = append(orderPIDs, int32(c.PgConn().PID()))
	}
	for _, c := range p.pool {
		quotePIDs = append(quotePIDs, int32(c.PgConn().PID()))
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	var samples []pressureObservation
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-p.ctx.Done():
				done <- p.ctx.Err()
				return
			case <-ticker.C:
			}
			observed := p.now()
			rows, err := p.observer.Query(p.ctx, `SELECT pid,coalesce(wait_event_type='Lock',false),coalesce(wait_event_type='IO',false),
     pg_blocking_pids(pid) && $2::int[] FROM pg_stat_activity WHERE pid=ANY($1::int[]) AND state='active'`, orderPIDs, quotePIDs)
			if err != nil {
				done <- err
				return
			}
			for rows.Next() {
				o := pressureObservation{at: observed}
				if err = rows.Scan(&o.pid, &o.lock, &o.io, &o.quoteBlocker); err != nil {
					rows.Close()
					done <- err
					return
				}
				samples = append(samples, o)
			}
			if err = rows.Err(); err != nil {
				done <- err
				return
			}
		}
	}()
	return func(trades []pressureAnswer) {
		close(stop)
		if err := <-done; err != nil {
			p.t.Errorf("customer lock observer: %v", err)
		}
		for _, r := range trades {
			var n, l, io, q int
			for _, o := range samples {
				if o.pid != r.pid || o.at < r.row["start_ns"].(int64) || o.at > r.row["done_ns"].(int64) {
					continue
				}
				n++
				if o.lock {
					l++
				}
				if o.io {
					io++
				}
				if o.quoteBlocker {
					q++
				}
			}
			r.row["samples"], r.row["locks"], r.row["io"], r.row["quote_blockers"] = n, l, io, q
		}
	}
}
