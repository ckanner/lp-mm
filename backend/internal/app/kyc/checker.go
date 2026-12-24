package kyc

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

// The states that a scan ends in.
const (
	Passed   = "CLEAN"
	Harmful  = "REJECTED"
	mostRest = 5 * time.Minute
	// A document that brings no verdict waits longer each time.
	firstRetry = time.Minute
	mostTries  = 9 // From here on about every eight hours.
	// An upload ends long before its object is this old.
	orphanAge  = 24 * time.Hour
	sweepEvery = time.Hour
	// More objects than this without a row are no leftovers of broken uploads.
	mostOrphans = 200
)

var (
	errDamaged = errors.New("the object does not open for its document")
	errOrphans = errors.New("too many objects are unknown to the database")
)

// Held is a document together with what opens its object. The key is missing if
// the vault does not open it.
type Held struct {
	ports.Redacted
	UID string
	Paper
	Sealed
}

// Desk is where the process that checks documents finds its work. Each Next
// goes through the documents in one order, starting behind the given one.
type Desk interface {
	NextUnchecked(ctx context.Context, after Held) (Held, bool, error)
	// Decide keeps the result of a scan once. It reports false if the document was
	// decided or taken back meanwhile.
	Decide(ctx context.Context, h Held, status, by string) (bool, error)
	// RetireProof takes back one identity document that no recovery has used in time.
	RetireProof(ctx context.Context) (bool, error)
	// NextUseless finds a document whose object may go. It is never one that was
	// submitted with an application or a recovery.
	NextUseless(ctx context.Context, after Held) (Held, bool, error)
	Purged(context.Context, Held) error
	// Needed are those of the objects that some document still refers to in this
	// area.
	Needed(ctx context.Context, area docstore.Area, objects []string) ([]string, error)
}

type retry struct {
	tries int
	until time.Time
}

// Checker is the only one that reads documents before a person does. Without a
// scanner every document stays in quarantine, and there is no way around that.
// Any step may be repeated: a crash leaves a document that is checked again, or
// an object that the sweep finds.
type Checker struct {
	Entity  string
	Desk    Desk
	Files   docstore.Keeper
	Scanner scan.Scanner
	Timeout time.Duration // Of one document.
	Idle    time.Duration
	Now     func() time.Time
	Wait    func(context.Context, time.Duration)
	Report  func(code string) // Receives codes only.

	later map[string]retry
	swept time.Time
}

// Run ends with ctx. After a failure it rests longer each time.
func (c *Checker) Run(ctx context.Context) error {
	rest := c.Idle
	for ctx.Err() == nil {
		if rest = min(2*rest, mostRest); c.round(ctx) {
			rest = c.Idle
		}
		c.Wait(ctx, rest)
	}
	return nil
}

// round tries each task, whatever has become of the one before.
func (c *Checker) round(ctx context.Context) (well bool) {
	well = true
	for _, task := range []func(context.Context) error{c.check, c.clear, c.sweep} {
		if err := task(ctx); err != nil && ctx.Err() == nil {
			c.Report(failure(err))
			well = false
		}
	}
	return well
}

func failure(err error) string {
	switch {
	case errors.Is(err, scan.ErrUnavailable):
		return "DOCUMENT_SCANNER_UNAVAILABLE"
	case errors.Is(err, scan.ErrUndecided):
		return "DOCUMENT_UNDECIDED"
	case errors.Is(err, errDamaged):
		return "DOCUMENT_DAMAGED"
	case errors.Is(err, errOrphans):
		return "DOCUMENT_ORPHANS"
	}
	return storeCode(err)
}

// check stops at a failure that the next document would meet as well.
func (c *Checker) check(ctx context.Context) error {
	if c.Scanner == nil {
		return nil
	}
	if c.later == nil {
		c.later = map[string]retry{}
	}
	seen := map[string]bool{}
	var next Held
	for {
		var found bool
		var err error
		if next, found, err = c.Desk.NextUnchecked(ctx, next); err != nil {
			return err
		}
		if !found {
			maps.DeleteFunc(c.later, func(name string, _ retry) bool { return !seen[name] })
			return nil
		}
		name := next.UID + "/" + next.ID
		last := c.later[name]
		seen[name] = true
		if c.Now().Before(last.until) {
			continue
		}
		switch err = c.examine(ctx, next); {
		case errors.Is(err, scan.ErrUndecided), errors.Is(err, errDamaged), errors.Is(err, docstore.ErrMissing):
			c.later[name] = retry{min(last.tries+1, mostTries), c.Now().Add(firstRetry << last.tries)}
			c.Report(failure(err))
		case err != nil:
			return err
		}
	}
}

// examine writes the very bytes that were scanned to the clean area. Nobody can
// exchange the object in between.
func (c *Checker) examine(ctx context.Context, h Held) error {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	sealed, err := c.Files.Get(ctx, docstore.Quarantine, h.Object)
	if err != nil {
		return err
	}
	plain, ok := unseal(h.Key, place(c.Entity, h.UID, h.Paper), sealed)
	if !ok {
		return errDamaged
	}
	report, err := c.Scanner.Scan(ctx, plain)
	if err != nil {
		return err
	}
	if !report.Clean {
		c.Report("DOCUMENT_REJECTED")
		_, err = c.Desk.Decide(ctx, h, Harmful, report.By)
		return err
	}
	if err = c.Files.Put(ctx, docstore.Clean, h.Object, sealed); err != nil {
		return err
	}
	decided, err := c.Desk.Decide(ctx, h, Passed, report.By)
	if err != nil || !decided {
		return err // What was taken back meanwhile is cleared next, in both areas.
	}
	return c.Files.Delete(ctx, docstore.Quarantine, h.Object)
}

// clear removes the objects of documents that nobody needs any more.
func (c *Checker) clear(ctx context.Context) error {
	for again := true; again; {
		var err error
		if again, err = c.Desk.RetireProof(ctx); err != nil {
			return err
		}
	}
	var next Held
	for {
		var found bool
		var err error
		if next, found, err = c.Desk.NextUseless(ctx, next); err != nil || !found {
			return err
		}
		if err = c.discard(ctx, next.Object, docstore.Quarantine, docstore.Clean); err != nil {
			return err
		}
		if err = c.Desk.Purged(ctx, next); err != nil {
			return err
		}
	}
}

func (c *Checker) discard(ctx context.Context, object string, from ...docstore.Area) error {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	for _, area := range from {
		if err := c.Files.Delete(ctx, area, object); err != nil {
			return err
		}
	}
	return nil
}

// sweep finds objects that no document refers to. It knows the whole number
// before it deletes the first one: a wrong database would not know any object.
func (c *Checker) sweep(ctx context.Context) error {
	now := c.Now()
	if now.Before(c.swept.Add(sweepEvery)) {
		return nil
	}
	for _, area := range []docstore.Area{docstore.Quarantine, docstore.Clean} {
		orphans, err := c.orphans(ctx, area, now.Add(-orphanAge))
		if err != nil {
			return err
		}
		if len(orphans) > mostOrphans {
			c.Report(failure(errOrphans))
			continue
		}
		for _, object := range orphans {
			if err = c.discard(ctx, object, area); err != nil {
				return err
			}
		}
	}
	c.swept = now
	return nil
}

func (c *Checker) orphans(ctx context.Context, area docstore.Area, before time.Time) (out []string, _ error) {
	for after := ""; ; {
		all, err := c.list(ctx, area, after)
		if err != nil || len(all) == 0 {
			return out, err
		}
		after = all[len(all)-1].Name
		var old []string
		for _, e := range all {
			// Whatever has another name was not written here.
			if e.At.Before(before) && docstore.Check(area, e.Name) == nil {
				old = append(old, e.Name)
			}
		}
		needed, err := c.Desk.Needed(ctx, area, old)
		if err != nil {
			return nil, err
		}
		out = append(out, slices.DeleteFunc(old, func(name string) bool { return slices.Contains(needed, name) })...)
	}
}

func (c *Checker) list(ctx context.Context, area docstore.Area, after string) ([]docstore.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	return c.Files.List(ctx, area, after)
}
