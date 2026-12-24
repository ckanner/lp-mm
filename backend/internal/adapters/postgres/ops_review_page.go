package postgres

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	wire "encoding/json/v2"
	"maps"
	"strconv"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

const reviewTake = 50

// The HTTP codec uses JSON v2. Measure the whole response including the
// receipt envelope and cursor, never an estimate based on the number of fills.
func reviewDelivery(actor ops.Operator, q ops.Query, data any) (any, error) {
	receipt, archive := data.(ops.Receipt)
	_, live := data.(ops.ReviewCase)
	if !live && (!archive || receipt.Audit == nil || receipt.Audit.Kind != "EXTERNAL_REVIEW" && receipt.Audit.Kind != hedgeResume) {
		if q.Resource == "operations" && q.Cursor != "" {
			return nil, opInvalid()
		}
		return data, nil
	}
	source, current := "LIVE", data
	if archive {
		source, current = "RECEIPT", receipt.Current
	}
	raw, err := wire.Marshal(data)
	if err != nil {
		return nil, ErrInvalid
	}
	if len(raw) <= 64<<10 {
		if q.Cursor != "" {
			return nil, opError("VERSION_CONFLICT")
		}
		return data, nil
	}
	rows, err := reviewArrays(current)
	if err != nil {
		return nil, err
	}
	page := ops.ReviewPage{
		Source: source, Snapshot: reviewSnapshot(actor, source, raw),
		BookedCount: rows.booked, PreviewCount: rows.pending,
	}
	total := max(rows.booked, rows.pending)
	if q.Cursor != "" {
		value, _, _ := strings.Cut(strings.TrimPrefix(q.Cursor, source[:1]+".F1."), ".")
		offset, e := strconv.ParseInt(value, 10, 32)
		if e != nil || offset <= 0 || int(offset) >= total || reviewCursor(page, int(offset)) != q.Cursor {
			return nil, opError("VERSION_CONFLICT")
		}
		page.Offset = int(offset)
	}
	for page.Take = min(reviewTake, total-page.Offset); page.Take > 0; page.Take-- {
		end := page.Offset + page.Take
		if end < total {
			page.NextCursor = reviewCursor(page, end)
		}
		body := rows.slice(page)
		if archive {
			receipt.Current = body
			body = receipt
		}
		buf, _ := wire.Marshal(body) // same encodable values, only two shorter arrays
		if len(buf) <= batchMaxBytes {
			return body, nil
		}
	}
	// POST mismatches are represented by a small 409 at the HTTP boundary.
	// Even an unrenderable historic result must keep that outcome.
	if archive && q.Resource == "" && receipt.Status == "EXECUTION_MISMATCH" {
		return data, nil
	}
	return nil, opError("REPORT_TOO_LARGE")
}

// First POSTs contain typed cases. JSONB replays contain maps in a different
// key order. Normalize both without interpreting decimal strings as numbers.
// A live read gets a fresh query time; the archived time is part of history.
func reviewSnapshot(actor ops.Operator, source string, raw []byte) string {
	var value map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&value) // successful server marshal
	if source == "LIVE" {
		delete(value, "asOf")
	}
	normalized, _ := json.Marshal([]any{"ops/review/v1", source, actor.Entity, actor.Actor, actor.Revision, value})
	sum := sha256.Sum256(normalized)
	return hex.EncodeToString(sum[:])
}

func reviewCursor(p ops.ReviewPage, next int) string {
	prefix := p.Source[:1] + ".F1." + strconv.Itoa(next) + "."
	sum := sha256.Sum256([]byte(prefix + p.Snapshot))
	return prefix + hex.EncodeToString(sum[:])
}

type reviewRows struct {
	booked, pending int
	slice           func(ops.ReviewPage) any
}

func reviewPart[T any](a []T, p ops.ReviewPage) []T {
	return a[min(p.Offset, len(a)):min(p.Offset+p.Take, len(a))]
}

func reviewArrays(current any) (reviewRows, error) {
	if c, ok := current.(ops.ReviewCase); ok {
		pending := 0
		if c.Preview != nil {
			pending = len(c.Preview.Fills)
		}
		return reviewRows{len(c.Fills), pending, func(p ops.ReviewPage) any {
			out := c
			out.Page, out.Fills = &p, reviewPart(c.Fills, p)
			if c.Preview != nil {
				preview := *c.Preview
				preview.Fills = reviewPart(preview.Fills, p)
				out.Preview = &preview
			}
			return out
		}}, nil
	}

	// Preserve the recorded shape, particularly absent clientId and preview
	// in legacy receipts. A typed round trip would invent those fields.
	c, _ := current.(map[string]any)
	booked, ok := c["fills"].([]any)
	if !ok {
		return reviewRows{}, ErrInvalid
	}
	preview, _ := c["preview"].(map[string]any)
	pending, ok := preview["fills"].([]any)
	if c["preview"] != nil && !ok {
		return reviewRows{}, ErrInvalid
	}
	return reviewRows{len(booked), len(pending), func(p ops.ReviewPage) any {
		out := maps.Clone(c)
		out["page"], out["fills"] = p, reviewPart(booked, p)
		if preview != nil {
			before := maps.Clone(preview)
			before["fills"] = reviewPart(pending, p)
			out["preview"] = before
		}
		return out
	}}, nil
}
