package deposits

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Rules lets messages about money at one of our places cause a question, and nothing
// else. Of those that are not on the books at most room are open at one provider. A
// screening asks about its movement.
func Rules[T Books](room int) (map[ports.EventKind]inbox.Rule[T], error) {
	if room <= 0 {
		return nil, ErrUnconfigured
	}
	rule := inbox.Rule[T]{Room: room, Knows: standing[T], Lock: func(e inbox.Event) string {
		id, _ := inbox.Moved(e) // Complete, or nobody would ask.
		return id.Lock()
	}}
	return map[ports.EventKind]inbox.Rule[T]{ports.EventTransfer: rule, ports.EventScreening: rule}, nil
}

// standing knows an account that is registered, and in it what is on the books or
// arrives at an address, a virtual account or a place of ours. The statement finds
// everything else.
func standing[T Books](ctx context.Context, tx T, e inbox.Event) (inbox.Standing, error) {
	id, _ := inbox.Moved(e)
	known, err := tx.Listing(ctx, e.Key.Provider, id)
	if err != nil || !known.Registered {
		return inbox.Stranger, err
	}
	if known.Asked || known.Listed && !known.Done {
		return inbox.Recorded, nil
	}
	if known.Listed {
		return inbox.Expected, nil // Something new about it can wait behind the open ones.
	}
	place, err := tx.Place(ctx, e.Key.Provider, id, e.Detail["destination"])
	if err != nil || !place.Ours && place.Account == "" {
		return inbox.Stranger, err
	}
	return inbox.Expected, nil
}
