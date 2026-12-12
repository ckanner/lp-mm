// Package statement reads only in-memory, redacted CSV samples for rehearsals.
// Real provider schemas and signatures must be certified separately.
package statement

import (
	"bytes"
	"encoding/csv"
	"io"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

var headers = map[string][]string{
	recon.SpotA: {"record", "symbol", "id", "field", "value", "time_us"},
	recon.SpotC: {"kind", "asset", "reference", "field", "value", "effective_us"},
	recon.SpotB: {"time_us", "id", "type", "pair", "attribute", "value"},
	recon.FX:    {"asof_us", "kind", "reference", "currency", "field", "amount"},
}

// Read takes routing, cutoff and provenance from trusted orchestration. The
// sample cannot change the entity, account, page cursor or actor.
func Read(data []byte, meta recon.Page) (recon.Page, error) {
	if len(data) > 2<<20 || !utf8.Valid(data) || len(meta.Items) != 0 {
		return recon.Page{}, recon.ErrInvalid
	}
	rd := csv.NewReader(bytes.NewReader(data))
	rd.FieldsPerRecord = 6
	cols, e := rd.Read()
	if e != nil || !slices.Equal(cols, headers[meta.Profile]) {
		return recon.Page{}, recon.ErrInvalid
	}
	for {
		row, e := rd.Read()
		if e == io.EOF {
			break
		}
		if e != nil || len(meta.Items) >= 1000 {
			return recon.Page{}, recon.ErrInvalid
		}
		kind, asset, id, field, value, when := row[0], row[1], row[2], row[3], row[4], row[5]
		switch meta.Profile {
		case recon.SpotB:
			kind, asset, id, field, value, when = row[2], row[3], row[1], row[4], row[5], row[0]
		case recon.FX:
			kind, asset, id, field, value, when = row[1], row[3], row[2], row[4], row[5], row[0]
		}
		ts, e := strconv.ParseInt(when, 10, 64)
		if e != nil || when != strconv.FormatInt(ts, 10) {
			return recon.Page{}, recon.ErrInvalid
		}
		key := recon.Key{Kind: kind, Asset: asset, Reference: id, Field: field}
		meta.Items = append(meta.Items, recon.Item{Datum: recon.Datum{Key: key, Value: value}, EffectiveUS: ts})
	}
	return meta.Normalize()
}
