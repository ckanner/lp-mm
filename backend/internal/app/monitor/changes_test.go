package monitor

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

var entity = strings.Repeat("d", 64)
var first = strings.Repeat("1", 64)
var second = strings.Repeat("2", 64)
var third = strings.Repeat("3", 64)

func sample(at int64, items ...Fact) Frame {
	current := Frame{Entity: entity, AtUS: at, Active: []Fact{}, Locks: []Fact{}}
	for _, item := range items {
		item.AtUS = at
		current.Active = append(current.Active, item)
	}
	return current
}

func step(t *testing.T, s State, f Frame, want Changes) State {
	t.Helper()
	next, d, e := s.Advance(f)
	if e != nil || d.Opened == nil || d.Cleared == nil || d.Historical == nil || !slices.Equal(d.Opened, want.Opened) || !slices.Equal(d.Cleared, want.Cleared) || !slices.Equal(d.Historical, want.Historical) {
		t.Fatal("wrong monitor change", d, e)
	}
	return next
}
func TestMonitorEpisodes(t *testing.T) {
	a, b := Fact{"USD_LIMIT", first, 10}, Fact{"USD_LIMIT", second, 10}
	start := sample(10, a, b)
	s := step(t, State{}, start, Changes{Opened: []Fact{a, b}})
	start.Active[0].Code = "HALTED"
	step(t, s, sample(10, a, b), Changes{})
	// A duplicate delivery of a frame is safe, and retrying the same
	// transition from its prior checkpoint produces the same openings.
	r := sample(11, b)
	n := step(t, s, r, Changes{Cleared: []Fact{a}})
	step(t, s, r, Changes{Cleared: []Fact{a}})
	again := a
	again.AtUS = 12
	x := step(t, n, sample(12, b, a), Changes{Opened: []Fact{again}})
	step(t, x, sample(13), Changes{Cleared: []Fact{b, again}})
}
func TestMonitorLocks(t *testing.T) {
	lock := Fact{"LOGIN_LOCK", first, 10}
	past := Fact{"LOGIN_LOCK", second, 3}
	seen := sample(10, lock)
	seen.Locks = []Fact{past}
	s := step(t, State{}, seen, Changes{Opened: []Fact{lock}, Historical: []Fact{past}})
	seen.Locks[0].AtUS = 8
	// No overlapping history is required in the first poll. Once a lock
	// was visible, a later event cannot date its occurrence after that cut.
	closedEarly := step(t, s, sample(11), Changes{Cleared: []Fact{lock}})
	contradiction := sample(12)
	contradiction.Locks = []Fact{{"LOGIN_LOCK", first, 11}}
	for _, original := range []State{s, closedEarly} {
		if next, changes, err := original.Advance(contradiction); err != ErrObservation || !reflect.DeepEqual(next, original) || !reflect.DeepEqual(changes, Changes{}) {
			t.Fatal("accepted lock occurrence later than the first observation")
		}
	}
	corrected := sample(13)
	corrected.Locks = []Fact{{"LOGIN_LOCK", first, 10}}
	step(t, closedEarly, corrected, Changes{})
	// The inclusive history catches up after an active login lock. An
	// immutable occurrence in both sources still generates only one alert.
	same := sample(11, lock)
	prior := Fact{"LOGIN_LOCK", first, 9}
	same.Locks = []Fact{past, prior}
	n := step(t, s, same, Changes{})
	step(t, n, same, Changes{})
	step(t, s, same, Changes{})
	closed := sample(12)
	closed.Locks = same.Locks
	x := step(t, n, closed, Changes{Cleared: []Fact{lock}})
	y := step(t, x, sample(13), Changes{})
	fresh := Fact{"LOGIN_LOCK", third, 14}
	repeat := sample(14, fresh)
	repeat.Locks = []Fact{past, prior, fresh}
	step(t, y, repeat, Changes{Opened: []Fact{fresh}})
	step(t, State{}, closed, Changes{Historical: closed.Locks})
}

func TestMonitorReject(t *testing.T) {
	a := Fact{"NEAR_LIMIT", first, 11}
	lock := Fact{"LOGIN_LOCK", second, 9}
	start := sample(11, a)
	start.Locks = []Fact{lock}
	s := step(t, State{}, start, Changes{Opened: []Fact{a}, Historical: []Fact{lock}})
	check := func(f Frame) {
		t.Helper()
		next, d, e := s.Advance(f)
		if e != ErrObservation || !reflect.DeepEqual(s, next) || !reflect.DeepEqual(d, Changes{}) {
			t.Fatal("accepted invalid observation", f, d, e)
		}
	}
	check(Frame{})
	check(sample(0))
	check(sample(10, a))
	check(sample(11))
	check(sample(11, a))
	check(sample(12, a, a))
	check(sample(12, Fact{"HALTED", first, 12}))
	check(sample(12, lock))
	check(sample(12, Fact{"OTHER", third, 12}))
	check(sample(12, Fact{"USD_LIMIT", strings.ToUpper(entity), 12}))
	check(sample(12, Fact{"USD_LIMIT", "bad", 12}))
	f := sample(12, a)
	f.Active[0].AtUS--
	check(f)
	empty := sample(12)
	empty.Entity = third
	check(empty)
	empty = sample(12)
	empty.Locks = nil
	check(empty)
	empty = sample(12)
	empty.Active = nil
	check(empty)
	for _, history := range [][]Fact{
		{lock, lock},
		{a},
		{{"LOGIN_LOCK", "x", 9}},
		{{"LOGIN_LOCK", third, 0}},
		{{"LOGIN_LOCK", third, 13}},
		{{"LOGIN_LOCK", second, 8}},
		{{"LOGIN_LOCK", first, 11}},
		{{"LOGIN_LOCK", third, 10}, {"LOGIN_LOCK", second, 7}},
	} {
		bad := sample(12)
		bad.Locks = history
		check(bad)
	}
	collision := sample(12, Fact{"HALTED", third, 12})
	collision.Locks = []Fact{{"LOGIN_LOCK", third, 12}}
	check(collision)
	// A rejected observation must not leak a partially accepted occurrence.
	next := sample(13, a)
	next.Locks = []Fact{{"LOGIN_LOCK", third, 10}, lock}
	step(t, s, next, Changes{Historical: next.Locks[:1]})
}
