package recon

import (
	"strconv"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

// These profiles describe sanitized fixtures only. They neither claim vendor
// wire compatibility nor authorize an external connection or a finance signoff.
const (
	SpotA = "BINANCE_SAMPLE"
	SpotB = "BITSTAMP_SAMPLE"
	SpotC = "KRAKEN_SAMPLE"
	FX    = "BROKER_SAMPLE"
)

type Item struct {
	Datum
	EffectiveUS int64
}

// MatchesCut separates a point-in-time position from an earlier event.
// A later collection or a new page header does not refresh a snapshot.
func (i Item) MatchesCut(cutUS int64) bool {
	if i.EffectiveUS < 1 || i.EffectiveUS > cutUS {
		return false
	}
	switch i.Kind {
	case "BALANCE", "BROKER":
		return i.EffectiveUS == cutUS
	default:
		return i.Field != "EXECUTED_US" || i.Value == strconv.FormatInt(i.EffectiveUS, 10)
	}
}

type Page struct {
	Source
	Entity, Actor, Profile, Proof      string
	Previous, Cursor, Amends           string
	Sequence, CutID, CutUS, ObservedUS int64
	Complete                           bool
	Items                              []Item
}

func (p Page) Normalize() (Page, error) {
	if !catalog.ValidSubject(p.Entity) || !catalog.ValidSubject(p.Actor) || !ValidRef(p.Venue) || !ValidRef(p.Account) ||
		!ValidRef(p.Proof) || !ValidRef(p.Cursor) || p.Sequence < 1 || p.CutID < 1 || p.CutUS <= 0 || p.ObservedUS < p.CutUS ||
		p.Cursor == p.Previous || p.Sequence == 1 && p.Previous != "" || p.Sequence > 1 && !ValidRef(p.Previous) ||
		p.Amends != "" && (!p.Complete || !ValidRef(p.Amends)) || p.Profile != SpotA && p.Profile != SpotB && p.Profile != SpotC && p.Profile != FX ||
		len(p.Items) == 0 || len(p.Items) > 1000 {
		return Page{}, ErrInvalid
	}
	out := p
	out.Items = make([]Item, 0, len(p.Items))
	seen := map[Key]Item{}
	for _, raw := range p.Items {
		x, e := raw.Normalize()
		item := Item{x, raw.EffectiveUS}
		if e != nil || !item.MatchesCut(p.CutUS) || (p.Profile == FX && x.Kind == "BALANCE") ||
			(p.Profile != FX && x.Kind == "BROKER") {
			return Page{}, ErrInvalid
		}
		if old, ok := seen[x.Key]; ok {
			if item != old {
				return Page{}, ErrDuplicate
			}
			continue
		}
		seen[x.Key] = item
		out.Items = append(out.Items, item)
	}
	return out, nil
}

type Statement struct {
	Source
	Entity, Cursor string
	CutID          int64
}

func (r Statement) Valid() bool {
	return catalog.ValidSubject(r.Entity) && r.CutID > 0 && ValidRef(r.Venue) && ValidRef(r.Account) && ValidRef(r.Cursor)
}

type StatementStatus struct {
	Source
	Profile, Proof, Cursor, Previous, Amends string
	CutID, CutUS, Sequence, ObservedUS       int64
	Complete                                 bool
}
type Batch struct {
	Entity, Reference, Actor, Owner string
	CutID                           int64
	Statements                      []Cursor
}
