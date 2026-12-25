package kyc

import (
	"context"
	"errors"
	"fmt"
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
	// The store fails for one object, or for all. Nobody should wait for long once
	// it is back, and it is not asked for each document while it is away.
	mostAway = 4 // From here on every 16 minutes.
	mostLost = 3 // In a row.
	// An upload ends long before its object is this old.
	orphanAge  = 24 * time.Hour
	sweepEvery = time.Hour
	// More objects than this without a row are no leftovers of broken uploads.
	mostOrphans = 200
)

var (
	errDamaged = errors.New("the object does not open for its document")
	errOrphans = errors.New("too many objects are unknown to the database")
	errStore   = errors.New("the document store failed")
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

// line is what one task remembers of its documents. A round that the store has
// ended goes on behind the last document, so that nothing holds up the rest.
type line struct {
	from  Held
	later map[string]retry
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

	unchecked, useless, lostNew, lostClean line
	nextSweep                              time.Time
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

func (c *Checker) check(ctx context.Context) error {
	if c.Scanner == nil {
		return nil
	}
	return c.walk(ctx, &c.unchecked, c.Desk.NextUnchecked, c.examine)
}

// walk puts off a document that fails alone, and stops at a failure that the next
// one would meet as well.
func (c *Checker) walk(ctx context.Context, l *line, find func(context.Context, Held) (Held, bool, error), work func(context.Context, Held) error) error {
	if l.later == nil {
		l.later = map[string]retry{}
	}
	seen, whole, lost := map[string]bool{}, l.from.ID == "", 0
	for next := l.from; ; {
		var found bool
		var err error
		if next, found, err = find(ctx, next); err != nil {
			return err
		}
		if !found {
			if whole {
				maps.DeleteFunc(l.later, func(name string, _ retry) bool { return !seen[name] })
			}
			l.from = Held{}
			return nil
		}
		name := next.UID + "/" + next.ID
		last := l.later[name]
		seen[name] = true
		if c.Now().Before(last.until) {
			continue
		}
		most := mostTries
		switch err = work(ctx, next); {
		case err == nil:
			lost = 0
			continue
		case ctx.Err() != nil:
			return err
		case errors.Is(err, errStore):
			most = mostAway
			lost++
		case errors.Is(err, scan.ErrUndecided), errors.Is(err, errDamaged):
			lost = 0
		default:
			return err
		}
		tries := min(last.tries, most)
		l.later[name] = retry{tries + 1, c.Now().Add(firstRetry << tries)}
		if lost == mostLost {
			l.from = next
			return err
		}
		c.Report(failure(err))
	}
}

// stored marks what the store itself has answered.
func stored(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errStore, err)
}

// examine writes the very bytes that were scanned to the clean area. Nobody can
// exchange the object in between.
func (c *Checker) examine(ctx context.Context, h Held) error {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	sealed, err := c.Files.Get(ctx, docstore.Quarantine, h.Object)
	if err != nil {
		return stored(err)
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
		return stored(err)
	}
	decided, err := c.Desk.Decide(ctx, h, Passed, report.By)
	if err != nil || !decided {
		return err // What was taken back meanwhile is cleared next, in both areas.
	}
	return stored(c.Files.Delete(ctx, docstore.Quarantine, h.Object))
}

// clear removes the objects of documents that nobody needs any more.
func (c *Checker) clear(ctx context.Context) error {
	for again := true; again; {
		var err error
		if again, err = c.Desk.RetireProof(ctx); err != nil {
			return err
		}
	}
	return c.walk(ctx, &c.useless, c.Desk.NextUseless, func(ctx context.Context, h Held) error {
		if err := c.discard(ctx, h.Object, docstore.Quarantine, docstore.Clean); err != nil {
			return stored(err)
		}
		return c.Desk.Purged(ctx, h)
	})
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
	if now.Before(c.nextSweep) {
		return nil
	}
	// What fails here must not slow down the rounds that check documents.
	c.nextSweep = now.Add(mostRest)
	for _, lost := range []struct {
		area docstore.Area
		line *line
	}{{docstore.Quarantine, &c.lostNew}, {docstore.Clean, &c.lostClean}} {
		orphans, err := c.orphans(ctx, lost.area, now.Add(-orphanAge))
		if err != nil {
			return err
		}
		if len(orphans) > mostOrphans {
			c.Report(failure(errOrphans))
			continue
		}
		if err = c.walk(ctx, lost.line, func(_ context.Context, after Held) (Held, bool, error) {
			at := slices.IndexFunc(orphans, func(name string) bool { return name > after.ID })
			if at < 0 {
				return Held{}, false, nil
			}
			return Held{Paper: Paper{ID: orphans[at]}}, true, nil
		}, func(ctx context.Context, h Held) error { return stored(c.discard(ctx, h.ID, lost.area)) }); err != nil {
			return err
		}
	}
	c.nextSweep = now.Add(sweepEvery)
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
