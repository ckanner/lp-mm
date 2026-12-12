package books

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"strings"
	"unicode"
)

func optional(x *string) string {
	if x == nil {
		return ""
	}
	return *x
}

// All nonempty data cells are text, including apparently numeric keys and
// amounts. No formula escapes: a leading apostrophe and CSV quoting survive
// commas, double quotes, long integers, and spreadsheet formula prefixes.
func CSV(entity, asOf, zone, tab string, rows []Balance) Export {
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	out := csv.NewWriter(&buf)
	out.UseCRLF = true
	// Writing to an in-memory bytes.Buffer cannot return an I/O error.
	_ = out.Write([]string{"entity", "asOf", "zone", "tab", "kind", "ledgerKey", "category", "party", "venue", "currency", "amount", "day",
		"openIn", "openOut", "unallocated", "oldestAt", "ageDays", "limitAsset", "limit", "used", "utilizationPct", "shadowRelease", "shadowState"})
	for _, x := range rows {
		cells := []string{entity, asOf, zone, tab, x.Kind, x.LedgerKey, x.Category, x.Party, x.Venue, x.Currency, x.Amount, x.Day,
			optional(x.OpenIn), optional(x.OpenOut), optional(x.Unallocated), optional(x.OldestAt), optional(x.AgeDays), x.LimitAsset,
			optional(x.Limit), optional(x.Used), optional(x.UtilizationPct), optional(x.ShadowRelease), x.ShadowState}
		for i, c := range cells {
			if c != "" {
				cells[i] = "'" + strings.Map(func(r rune) rune {
					if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
						return ' '
					}
					return r
				}, c)
			}
		}
		_ = out.Write(cells)
	}
	out.Flush()
	hash := sha256.Sum256(buf.Bytes())
	return Export{Filename: "lp-mm-" + tab + ".csv", ContentType: "text/csv; charset=utf-8", SHA256: hex.EncodeToString(hash[:]), Data: buf.Bytes(), Rows: len(rows)}
}
