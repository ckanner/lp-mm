package cex

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// encoding/json matches Go fields case-insensitively and otherwise accepts
// duplicate object keys. Never silently prefer a later ID, amount or status.
// Allow additive fields on REST responses, but reject mixed snapshot/delta frames.
func decode(data []byte, dst any, strict bool) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	typed := json.NewDecoder(bytes.NewReader(data))
	if strict {
		typed.DisallowUnknownFields()
	}
	if typed.Decode(dst) != nil {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return distinct(d, true)
}

// Decode walked the entire, size-bounded value first; Token sees valid JSON.
func distinct(d *json.Decoder, fold bool) bool {
	token, _ := d.Token()
	open, ok := token.(json.Delim)
	if !ok {
		return true
	}
	var seen map[string]bool
	if open == '{' {
		seen = make(map[string]bool)
	}
	for d.More() {
		if seen != nil {
			key, _ := d.Token()
			// The wire contract uses ASCII property names. Case folding in
			// encoding/json also aliases some non-ASCII letters to ASCII.
			// Reject these before comparing normalized keys.
			field := key.(string)
			for _, r := range field {
				if r > 127 {
					return false
				}
			}
			name := field
			if fold {
				name = strings.ToLower(field)
			}
			if seen[name] {
				return false
			}
			seen[name] = true
		}
		if !distinct(d, fold) {
			return false
		}
	}
	_, _ = d.Token()
	return true
}
