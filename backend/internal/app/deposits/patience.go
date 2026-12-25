// Package deposits turns what the providers answer about incoming money into the
// deposits of the customers.
package deposits

import (
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
)

// ErrUnconfigured means that a limit is missing. There is no default for one.
var ErrUnconfigured = errors.New("deposits are not configured")

// ErrUnregistered means that a report names an account that nobody has registered as
// ours. The report has to come again once somebody has.
var ErrUnregistered = errors.New("the account at the provider is not registered")

// Found is what a question about a movement has brought.
type Found uint8

const (
	Unreachable Found = iota // No answer. It says nothing about the movement.
	Missing                  // The provider does not know it, or not yet.
	Foreign                  // The answer is about another movement.
	Pending                  // It is known, and something about it is still open.
	Settled                  // Everything that was asked for has been decided.
)

// Results of a question about a movement.
const (
	Final     = "FINAL"
	NotFound  = "NOT_FOUND" // Nobody at the provider has ever heard of it.
	Mismatch  = "MISMATCH"
	Exhausted = "EXHAUSTED" // It is known, and never came to an end.
	Lost      = "LOST"      // It was known, never came to an end, and is not known any more.
)

// Patience says how often a movement is asked about that nobody here has a record
// of. What is on our books is asked about until it is decided, more and more rarely.
type Patience struct{ pace inbox.Retry }

func NewPatience(pace inbox.Retry) (Patience, error) {
	if !pace.Valid() {
		return Patience{}, ErrUnconfigured
	}
	return Patience{pace}, nil
}

// After gives the result that ends the question, or none and the time to the next
// one. The caller sets Recorded if the answer has just been recorded. What ends here
// without a record is found by the statement, should it exist after all.
func (p Patience) After(q inbox.Question, found Found) (string, time.Duration) {
	last := p.spent(q)
	switch {
	case found == Settled:
		return Final, 0
	case q.Recorded:
	case found == Foreign:
		return Mismatch, 0
	case found == Missing && last:
		return NotFound, 0
	case found == Pending && last:
		return Exhausted, 0
	}
	return "", p.pace.Delay(int(q.Attempt))
}

// spent means that this answer is the last one that anybody waits for. A provider that
// does not answer at all does not count, however often it was asked, and neither does an
// answer after which the books wait for more.
func (p Patience) spent(q inbox.Question) bool { return int(q.Misses)+1 >= p.pace.Limit }

// lost says whether nothing came of the question. Whoever has decided to ask hears of
// it, also if we go on asking because it is on our books.
func (p Patience) lost(q inbox.Question, found Found, result string) bool {
	return result != "" && result != Final || found == Missing && p.spent(q)
}
