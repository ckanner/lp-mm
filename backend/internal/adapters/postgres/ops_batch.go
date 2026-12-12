package postgres

import (
	"context"
	"encoding/json"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// Leave room for the cursor and for serialisation overhead below the browser's
// 64 KiB ceiling. encoding/json also escapes HTML, unlike the wire encoder.
const batchMaxBytes = 56 << 10

func encodedSize(v any) int {
	buff, _ := json.Marshal(v)
	return len(buff)
}

// Both the original POST and a later GET see the same note. A historic
// receipt may also include every earlier note, which belongs on a paged read.
func fitNoteReceipt(r *ops.Receipt) error {
	if encodedSize(r) <= batchMaxBytes {
		return nil
	}
	if r.Finding == nil || len(r.Finding.Notes) == 0 || r.Audit == nil {
		return ErrInvalid
	}
	last := r.Finding.Notes[len(r.Finding.Notes)-1]
	if last.Actor != r.Audit.Actor || last.OperationID != r.OperationID || r.Audit.ResourceID != r.Finding.ID {
		return ErrInvalid
	}
	r.Finding.Notes = []ops.Note{last}
	if encodedSize(r) > batchMaxBytes {
		return ErrInvalid
	}
	return nil
}

func (f *Facts) opReportPage(ctx context.Context, s ops.Operator, q ops.Query) (ops.Batch, error) {
	if !s.Has("RECON_READ") || !s.EntityWide() {
		return ops.Batch{}, opForbidden()
	}
	size, err := q.PageSize()
	if err != nil || opID(q.ID, "B-") == 0 {
		return ops.Batch{}, opInvalid()
	}
	batch, err := f.opReport(ctx, s, q.ID)
	if err != nil {
		return ops.Batch{}, opPublicError(err)
	}
	return batchPage(s, q, size, batch)
}

// Every cut, cursor and finding is immutable. The only changes are extra
// notes, which increment the finding version. Never continue on a new set.
func batchPage(s ops.Operator, q ops.Query, size int32, full ops.Batch) (ops.Batch, error) {
	page := ops.Batch{Summary: full.Summary, Findings: []ops.Finding{}, Cursors: []ops.Cursor{}}
	versions := []string{s.Entity, s.Actor, opNumber(s.Revision), full.ID, q.FindingID, opNumber(int64(size))}
	total := len(full.Cursors)
	for _, line := range full.Findings {
		versions = append(versions, line.ID, line.Version)
		total += max(1, len(line.Notes))
	}
	if q.FindingID != "" {
		idx := opID(q.FindingID, "D-"+strings.TrimPrefix(full.ID, "B-")+"-")
		if idx == 0 {
			return ops.Batch{}, opInvalid()
		}
		if idx > int64(len(full.Findings)) || full.Findings[idx-1].ID != q.FindingID {
			return ops.Batch{}, opMissing()
		}
		full.Cursors = nil
		full.Findings = full.Findings[idx-1 : idx]
		total = max(1, len(full.Findings[0].Notes))
	}
	stamp := cashReference("batch", versions...)
	cursor := func(pos int) string {
		return opNumber(int64(pos)) + "." + cashReference("at", stamp, opNumber(int64(pos)))[3:]
	}
	start := 0
	if q.Cursor != "" {
		raw, _, _ := strings.Cut(q.Cursor, ".")
		pos := opID(raw, "")
		if pos == 0 || pos >= int64(total) || cursor(int(pos)) != q.Cursor {
			return ops.Batch{}, opError("VERSION_CONFLICT")
		}
		start = int(pos)
	}
	used, offset, bytes := 0, 0, encodedSize(page)
	endPage := func() (ops.Batch, error) {
		if used == 0 {
			return ops.Batch{}, opError("REPORT_TOO_LARGE")
		}
		page.NextCursor = cursor(offset)
		return page, nil
	}
	fits := func(n int) bool {
		// All tokens, field values and reasons are bounded by the writer.
		if used == int(size) || bytes+n+1 > batchMaxBytes {
			return false
		}
		bytes += n + 1
		offset++
		used++
		return true
	}
	for _, source := range full.Cursors {
		if offset < start {
			offset++
			continue
		}
		if !fits(encodedSize(source)) {
			return endPage()
		}
		page.Cursors = append(page.Cursors, source)
	}
	for _, line := range full.Findings {
		notes := line.Notes
		n := max(1, len(notes))
		if offset+n <= start {
			offset += n
			continue
		}
		skip := max(0, start-offset)
		offset += skip
		line.Notes = []ops.Note{}
		for i := skip; i < n; i++ {
			cost := 0
			if i == skip {
				cost = encodedSize(line)
			}
			if len(notes) > 0 {
				cost += encodedSize(notes[len(notes)-1-i])
			}
			if !fits(cost) {
				return endPage()
			}
			if i == skip {
				page.Findings = append(page.Findings, line)
			}
			if len(notes) > 0 {
				dst := &page.Findings[len(page.Findings)-1]
				dst.Notes = append(dst.Notes, notes[len(notes)-1-i])
			}
		}
	}
	return page, nil
}
