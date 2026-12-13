package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	wire "encoding/json/v2"
	"math"
	"strconv"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

const traceTake = 400

// Only the read clock is new on each GET. A changed fill, journal, proof,
// permission, or review note must invalidate every earlier continuation.
func traceSnapshot(s ops.Operator, reference string, full ops.Trace) string {
	full.AsOf, full.Revision, full.ServerTime, full.ExpiresAt = "", "", "", ""
	raw, _ := json.Marshal([]any{
		"ops/trace/v1", s.Entity, s.Actor, s.Revision, reference,
		s.Has("EXTERNAL_READ"), s.Has("CASH_READ"), s.Has("RECON_READ"), full,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func traceCursor(snapshot string, offset int) string {
	prefix := "T.F1." + strconv.Itoa(offset) + "."
	sum := sha256.Sum256([]byte(prefix + snapshot))
	return prefix + hex.EncodeToString(sum[:])
}

func traceCounts(t ops.Trace) ops.TracePage {
	p := ops.TracePage{EntryCount: len(t.Entries), EvidenceCount: len(t.Evidence)}
	p.Total = p.EntryCount + p.EvidenceCount
	for _, leg := range t.Legs {
		p.OrderCount += len(leg.External)
		for _, order := range leg.External {
			p.FillCount += len(order.Fills)
			p.Total += max(1, len(order.Fills))
		}
	}
	return p
}

func tracePage(t ops.Trace, snapshot, cursor string) (ops.Trace, error) {
	p := traceCounts(t)
	p.Snapshot = snapshot
	if cursor != "" {
		n, _, _ := strings.Cut(strings.TrimPrefix(cursor, "T.F1."), ".")
		pos, err := strconv.ParseInt(n, 10, 32)
		if err != nil || pos <= 0 || int(pos) >= p.Total || traceCursor(snapshot, int(pos)) != cursor {
			return ops.Trace{}, opError("VERSION_CONFLICT")
		}
		p.Offset = int(pos)
	}
	return fitTrace(t, p)
}

// Measure the whole response. Metadata and an external header repeated
// across a boundary consume space too. Never drop an indivisible row.
func fitTrace(t ops.Trace, p ops.TracePage) (ops.Trace, error) {
	if p.Total > math.MaxInt32 {
		return ops.Trace{}, opError("REPORT_TOO_LARGE")
	}
	var best ops.Trace
	low, high := 1, min(traceTake, p.Total-p.Offset)
	for low <= high {
		p.Take = (low + high) / 2
		part := traceWindow(t, p)
		raw, _ := wire.Marshal(part) // validated full trace plus typed counters and hex
		if len(raw) <= batchMaxBytes {
			best = part
			low = p.Take + 1
		} else {
			high = p.Take - 1
		}
	}
	if best.Page == nil {
		return ops.Trace{}, opError("REPORT_TOO_LARGE")
	}
	return best, nil
}

func traceWindow(t ops.Trace, p ops.TracePage) ops.Trace {
	end := p.Offset + p.Take
	if end < p.Total {
		p.NextCursor = traceCursor(p.Snapshot, end)
	}
	part := t
	part.Page = &p
	part.Legs = make([]ops.Leg, len(t.Legs))
	pos := 0
	for i, leg := range t.Legs {
		part.Legs[i] = leg
		part.Legs[i].External = []ops.External{}
		for _, order := range leg.External {
			next := pos + max(1, len(order.Fills))
			if pos < end && next > p.Offset {
				order.Fills = tracePart(order.Fills, pos, p.Offset, end)
				part.Legs[i].External = append(part.Legs[i].External, order)
			}
			pos = next
		}
	}
	part.Entries = tracePart(t.Entries, pos, p.Offset, end)
	part.Evidence = tracePart(t.Evidence, pos+len(t.Entries), p.Offset, end)
	return part
}

// Intersect the requested half-open window with one group of facts.
func tracePart[T any](rows []T, start, offset, end int) []T {
	first := min(len(rows), max(0, offset-start))
	last := min(len(rows), max(0, end-start))
	return rows[first:last]
}
