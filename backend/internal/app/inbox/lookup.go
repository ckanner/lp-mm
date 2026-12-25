package inbox

import (
	"context"
	"errors"
	"strconv"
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
	// Transfer is the identity behind that key, which the provider has to be asked
	// for. It is empty for anything but a movement.
	Transfer ports.TransferID
	// Recorded means that the platform has a record of its own about it. Those
	// are asked about first, and there is always room for them.
	Recorded bool
}

// ErrTaken means that somebody else has the question by now. Nothing of the answer
// may stay.
var ErrTaken = errors.New("the question belongs to somebody else")

// Question is a Lookup that the caller has for a while. Owner and Attempt prove that
// it is still his when he answers. Until only says how long that lasts.
type Question struct {
	Lookup
	ID      int64
	Owner   string
	Attempt int32 // Which question about it this is.
	Misses  int32 // How many of the earlier ones were answered without the last word.
	Until   time.Time
	Cases   []int64 // Whose decision was to ask, and which open again if nothing comes of it.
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

// Moved reads the identity of a movement out of its event. A rule gets it only after
// it has been found complete.
func Moved(e Event) (ports.TransferID, error) {
	line, err := strconv.ParseUint(e.Detail["line_index"], 10, 31)
	return ports.TransferID{Env: e.Detail["env"], ProviderAccount: e.Detail["provider_account"], Asset: e.Detail["asset"], Network: e.Detail["network"],
		ExternalTxID: e.Detail["external_tx_id"], LineIndex: uint32(line)}, err
}

// about names the question behind an event. The subject has it at its end. A
// screening is asked about together with its transfer. A movement needs all of its
// identity, in this environment, or it cannot be asked for.
func (l Listener[T]) about(e Event) (Lookup, bool) {
	_, rest, _ := strings.Cut(e.Fact.Subject, ":")
	number, named := strings.CutPrefix(rest, e.Key.Provider+":")
	q := Lookup{Provider: e.Key.Provider, Environment: l.Environment, Kind: e.Kind, Reference: number}
	if e.Kind == ports.EventTransfer || e.Kind == ports.EventScreening {
		id, err := Moved(e)
		q.Kind, q.Transfer = ports.EventTransfer, id
		named = named && err == nil && id.Env == l.Environment && id.Valid() && id.Key() == number
	}
	return q, named && storable.MatchString(number)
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
