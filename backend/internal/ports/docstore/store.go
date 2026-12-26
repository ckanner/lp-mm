// Package docstore keeps sealed identity documents as plain objects. It sees
// neither a key nor a customer. Whether a document has passed the scan is
// recorded in the database alone, so the two can never disagree.
package docstore

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	ErrMissing = errors.New("no such object")
	// ErrDenied is about the configuration: the store knows the caller, or its
	// signature, but does not serve it.
	ErrDenied = errors.New("the document store refused this identity")
)

// Area is where an object lies. Whoever faces the public writes to the first one
// only, and whoever reviews an application reads from the second one only.
type Area string

const (
	Quarantine Area = "quarantine"
	Clean      Area = "clean"
)

// Writer is all that the public side of the wallet holds. After an error other
// than ports.ErrInvalid the object may be there. Nobody will ask for it, and the
// cleaning finds it.
type Writer interface {
	Put(ctx context.Context, area Area, name string, sealed []byte) error
}

// Reader is all that the console of the operator holds. Its identity at the store
// opens the clean area only.
type Reader interface {
	Get(ctx context.Context, area Area, name string) ([]byte, error)
}

// Keeper belongs to the process that checks documents. Putting the same name
// again replaces the object, and deleting what is not there succeeds.
type Keeper interface {
	Writer
	Reader
	Delete(ctx context.Context, area Area, name string) error
	// List returns the next objects in the order of their names. None means that
	// there are no more.
	List(ctx context.Context, area Area, after string) ([]Entry, error)
}

type Entry struct {
	Name string
	At   time.Time // When it was last written, by the clock of the store.
}

var name = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")

// Check refuses an object that no caller here would ever have written.
func Check(area Area, object string) error {
	if area != Quarantine && area != Clean || !name.MatchString(object) {
		return ports.ErrInvalid
	}
	return nil
}
