package inbox

import (
	"context"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Gap is the least time between two questions about the same thing that messages
// have caused, by the clock of the database. The first message is asked about at
// once. It is an engineering value and no number of any provider: a storm of
// messages costs six questions a minute for one thing.
const Gap = 10 * time.Second

// Lookup is a question to a provider: what has become of this one thing? A message
// only causes the question. The answer to it, or a line of a statement, is what
// moves money or a customer. Whoever holds the key of the messages can therefore
// make the platform ask, and nothing else.
type Lookup struct {
	Provider, Environment string
	Kind                  ports.EventKind
	// Reference is the number at the end of the subject: the request of a review,
	// our number of a payout, the provider's number of an account, or the key of
	// a transfer.
	Reference string
	// Recorded means that the platform has a record of its own about it. Those
	// are asked about first, and there is always room for them.
	Recorded bool
}

// Standing says what the platform knows about the thing that a message names.
type Standing uint8

const (
	// Stranger is a number that nobody here has heard of. It is not asked about,
	// or whoever invents numbers would keep the platform busy.
	Stranger Standing = iota
	Expected          // It may concern us, for example a payment to one of our addresses.
	Recorded          // There is a record of it.
	// Ended is a record that nobody asks about any more. The rule has marked it,
	// so that it is counted until a person has looked.
	Ended
)

// Rule is what the business says about one kind of message.
type Rule[T Facts] struct {
	// Lock names what this event shares with every other transaction about the
	// same business record, such as a query, a statement line or a decision. All
	// of them take that lock before anything else. Without a name the event is
	// about a stranger.
	Lock func(Event) string
	// Knows runs under the lock. It may read, lock and mark records, and may not
	// write down anything that the message says.
	Knows func(context.Context, T, Event) (Standing, error)
	// Room is how many questions about Expected things may be open at one
	// provider. What does not fit in is found by the statement later.
	Room int
}

// Listener takes the messages of one environment. A kind without a rule concerns
// nobody here.
type Listener[T Facts] struct {
	Environment string
	Rules       map[ports.EventKind]Rule[T]
}

func (l Listener[T]) usable() bool {
	for kind, r := range l.Rules {
		if kind == ports.EventUnreadable || r.Lock == nil || r.Knows == nil || r.Room < 0 {
			return false
		}
	}
	return storable.MatchString(l.Environment) && len(l.Rules) > 0
}

// about names the question behind an event. The subject has it at its end.
func (l Listener[T]) about(e Event) (Lookup, bool) {
	_, rest, _ := strings.Cut(e.Fact.Subject, ":")
	number, named := strings.CutPrefix(rest, e.Key.Provider+":")
	return Lookup{Provider: e.Key.Provider, Environment: l.Environment, Kind: e.Kind, Reference: number}, named && storable.MatchString(number)
}

// hear turns a message into a question. Nothing that it says is kept but the
// event itself. Every new event counts, also one that says the same as another.
func (l Listener[T]) hear(ctx context.Context, tx T, e Event) (Result, error) {
	stranger := Result{Disposition: UnknownReference}
	rule, wanted := l.Rules[e.Kind]
	ask, named := l.about(e)
	if !wanted || !named {
		return stranger, nil
	}
	lock := rule.Lock(e)
	if lock == "" {
		return stranger, nil
	}
	if err := tx.Guard(ctx, lock); err != nil {
		return Result{}, err
	}
	standing, err := rule.Knows(ctx, tx, e)
	if err != nil {
		return Result{}, err
	}
	if standing == Stranger {
		return stranger, nil
	}
	if standing == Ended {
		return Result{Disposition: Unasked, Reference: ask.Reference}, nil
	}
	ask.Recorded = standing == Recorded
	noted, err := tx.Trigger(ctx, ask, rule.Room)
	if err != nil {
		return Result{}, err
	}
	if !noted {
		return Result{Disposition: Overloaded}, nil
	}
	return Result{Disposition: Triggered, Reference: ask.Reference}, nil
}
