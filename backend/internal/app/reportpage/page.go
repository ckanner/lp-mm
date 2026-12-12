// Package reportpage keeps a page inside the browser transport envelope.
package reportpage

import "encoding/json"

// Fit counts whole rows only. Reserve 8 KiB for summary, metadata and cursor.
// The caller advances from the last included row and rejects an oversized
// first row. Failing closed prevents loops and skipped postings.
func Fit[T any](rows []T) (int, bool) {
	remaining := 56 << 10
	for i, row := range rows {
		data, e := json.Marshal(row)
		remaining -= len(data) + 1
		if e != nil || remaining < 0 {
			return i, i > 0 && e == nil
		}
	}
	return len(rows), true
}
