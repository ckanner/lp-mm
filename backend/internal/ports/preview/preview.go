// Package preview shows one page of a document as a picture. Whoever draws it has
// marked it, and gives back nothing of the document itself.
package preview

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrBusy means that another page is being drawn. A moment later this one can be.
	ErrBusy = errors.New("another page is being drawn")
	// ErrFailed is about the drawing, which took too long or was stopped.
	ErrFailed = errors.New("the page could not be drawn")
)

// Refused says in one word what is wrong with the document or the page. Trying
// again changes nothing.
type Refused string

func (r Refused) Error() string { return "no picture of this page: " + string(r) }

// Sheet is one page, counted from one, and what is written across it.
type Sheet struct {
	Kind      string // The media type.
	Body      []byte
	Page      int
	Staff     string
	At        time.Time
	Operation string
}

type Picture struct {
	PNG   []byte
	Pages int
	// Plain is a page of almost one colour. What was on it may be lost.
	Plain bool
}

type Drawer interface {
	Draw(ctx context.Context, in Sheet) (Picture, error)
}
