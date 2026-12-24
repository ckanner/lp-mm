// Package scan asks whether a document carries anything harmful. Only a report
// is an answer. Every error means that nobody knows, and never that it is fine.
package scan

import (
	"context"
	"errors"
	"strings"
)

var (
	// ErrUnavailable is about the scanner. The next document would meet it too.
	ErrUnavailable = errors.New("the scanner cannot be used")
	// ErrUndecided is about this document: the scanner took it and gave no verdict.
	ErrUndecided = errors.New("the scanner gave no verdict")
)

// Report is kept with the document. By names the engine and its signatures, and
// what it found.
type Report struct {
	Clean bool
	By    string
}

// Label makes what an engine says about itself fit for the record. An engine that
// says nothing has no label.
func Label(said string) string {
	out := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" _.:/-", c) {
			return c
		}
		return '_'
	}, said)
	out = strings.TrimLeft(out, " _.:/-")
	return out[:min(len(out), 256)]
}

type Scanner interface {
	Scan(ctx context.Context, plain []byte) (Report, error)
}
