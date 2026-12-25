package kyc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

var checkNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// desk keeps documents in the order of their numbers.
type desk struct {
	papers  []Held
	useless []Held
	proofs  int
	gone    bool // The customer takes the document back during the scan.
	done    []string
	asked   [][]string
	needed  []string
	fail    map[string]error
}

func behind(all []Held, after Held) (Held, bool, error) {
	for _, h := range all {
		if h.ID > after.ID {
			return h, true, nil
		}
	}
	return Held{}, false, nil
}

func (d *desk) NextUnchecked(_ context.Context, after Held) (Held, bool, error) {
	if err := d.fail["next"]; err != nil {
		return Held{}, false, err
	}
	return behind(d.papers, after)
}

func (d *desk) Decide(_ context.Context, h Held, status, by string) (bool, error) {
	if err := d.fail["decide"]; err != nil {
		return false, err
	}
	if d.gone {
		return false, nil
	}
	d.done = append(d.done, h.ID+" "+status+" "+by)
	d.papers = slices.DeleteFunc(slices.Clone(d.papers), func(p Held) bool { return p.ID == h.ID })
	return true, nil
}

func (d *desk) RetireProof(context.Context) (bool, error) {
	d.proofs--
	return d.proofs >= 0, d.fail["retire"]
}

func (d *desk) NextUseless(_ context.Context, after Held) (Held, bool, error) {
	if err := d.fail["useless"]; err != nil {
		return Held{}, false, err
	}
	return behind(d.useless, after)
}

func (d *desk) Purged(_ context.Context, h Held) error {
	d.done = append(d.done, h.ID+" purged")
	if err := d.fail["purged"]; err != nil {
		return err
	}
	d.useless = slices.DeleteFunc(slices.Clone(d.useless), func(u Held) bool { return u.ID == h.ID })
	return nil
}

func (d *desk) Needed(_ context.Context, area docstore.Area, objects []string) ([]string, error) {
	d.asked = append(d.asked, append([]string{string(area)}, objects...))
	return d.needed, d.fail["needed"]
}

// eye is a scanner that knows one harmful text.
type eye struct {
	err  error
	seen int
	look func()
}

func (e *eye) Scan(ctx context.Context, plain []byte) (scan.Report, error) {
	e.seen++
	if _, limited := ctx.Deadline(); !limited {
		return scan.Report{}, errors.New("nobody waits for ever")
	}
	if e.look != nil {
		e.look()
	}
	if e.err != nil {
		return scan.Report{}, e.err
	}
	return scan.Report{Clean: !bytes.Contains(plain, []byte("harmful")), By: "engine/1"}, nil
}

type station struct {
	*Checker
	desk  *desk
	files *shelf
	eye   *eye
	now   time.Time
	said  []string
}

// stationFor has documents numbered from 1, with these contents.
func stationFor(contents ...string) *station {
	s := &station{desk: &desk{fail: map[string]error{}}, files: newShelf(), eye: &eye{}, now: checkNow}
	s.files.entries = func(docstore.Area, string) []docstore.Entry { return nil }
	s.Checker = &Checker{Entity: "issuer", Desk: s.desk, Files: s.files, Scanner: s.eye, Timeout: time.Minute, Idle: time.Second, Now: func() time.Time { return s.now },
		Report: func(code string) { s.said = append(s.said, code) }}
	for i, content := range contents {
		h := Held{UID: "U1", Paper: Paper{ID: fmt.Sprint(i + 1), Document: Document{Slot: "passport"}, SHA256: "ab"}, Sealed: Sealed{Object: fmt.Sprint("O", i+1), Key: ports.NewSecret(strings.Repeat("k", 32))}}
		s.desk.papers = append(s.desk.papers, h)
		s.files.objects["quarantine/"+h.Object] = seal(h.Key, place("issuer", "U1", h.Paper), []byte(content))
	}
	return s
}

func (s *station) expect(t *testing.T, name string, well bool, done, said []string) {
	t.Helper()
	s.desk.done, s.said = nil, nil
	if got := s.round(t.Context()); got != well || !slices.Equal(s.desk.done, done) || !slices.Equal(s.said, said) {
		t.Errorf("%s: %v %v %v", name, got, s.desk.done, s.said)
	}
}

func (s *station) has(names ...string) bool {
	for _, name := range names {
		if _, ok := s.files.objects[name]; !ok {
			return false
		}
	}
	return len(s.files.objects) == len(names)
}

func TestCheck(t *testing.T) {
	s := stationFor("fine", "harmful", "fine too")
	sealed := s.files.objects["quarantine/O1"]
	// Whoever exchanges the object during the scan exchanges nothing that counts.
	s.eye.look = func() { s.files.objects["quarantine/O1"] = []byte("other") }
	s.expect(t, "all", true, []string{"1 CLEAN engine/1", "2 REJECTED engine/1", "3 CLEAN engine/1"}, []string{"DOCUMENT_REJECTED"})
	if !s.has("clean/O1", "clean/O3", "quarantine/O2", "quarantine/O1") || !bytes.Equal(s.files.objects["clean/O1"], sealed) {
		t.Error("wrong objects", len(s.files.objects))
	}
	s.expect(t, "again", true, nil, nil)
	if s.eye.seen != 3 {
		t.Error("scanned again", s.eye.seen)
	}
}

// Nothing leaves quarantine without a verdict, whatever the reason.
func TestNoVerdict(t *testing.T) {
	s := stationFor("fine", "fine")
	s.Scanner = nil
	s.expect(t, "no scanner", true, nil, nil)
	s = stationFor("fine", "fine")
	s.eye.err = scan.ErrUnavailable
	s.expect(t, "scanner away", false, nil, []string{"DOCUMENT_SCANNER_UNAVAILABLE"})
	if s.eye.seen != 1 {
		t.Error("asked for each document", s.eye.seen)
	}
	s.eye.err = nil
	s.expect(t, "scanner back", true, []string{"1 CLEAN engine/1", "2 CLEAN engine/1"}, nil)

	// One document without a verdict does not hold up the next. It rests longer
	// each time.
	s = stationFor("odd")
	s.eye.err = scan.ErrUndecided
	rest := time.Minute
	for range 9 {
		s.expect(t, "undecided", true, nil, []string{"DOCUMENT_UNDECIDED"})
		s.now = s.now.Add(rest - time.Nanosecond)
		s.expect(t, "too early", true, nil, nil)
		s.now, rest = s.now.Add(time.Nanosecond), 2*rest
	}
	s.expect(t, "last", true, nil, []string{"DOCUMENT_UNDECIDED"})
	s.now = s.now.Add(rest)
	s.expect(t, "no longer than that", true, nil, []string{"DOCUMENT_UNDECIDED"})
	if s.now = s.now.Add(rest); !s.has("quarantine/O1") {
		t.Error("left quarantine")
	}
	s.eye.err = nil
	s.expect(t, "decided", true, []string{"1 CLEAN engine/1"}, nil)
	if len(s.unchecked.later) != 1 {
		t.Error("the last round knows it still")
	}
	if s.expect(t, "nothing", true, nil, nil); len(s.unchecked.later) != 0 {
		t.Error("remembers for ever")
	}

	s = stationFor("fine", "fine", "fine", "fine")
	s.files.objects["quarantine/O1"][3] ^= 1
	s.desk.papers[1].Key = ports.Secret{}
	delete(s.files.objects, "quarantine/O3")
	s.expect(t, "damaged", true, []string{"4 CLEAN engine/1"}, []string{"DOCUMENT_DAMAGED", "DOCUMENT_DAMAGED", "DOCUMENT_STORE_MISSING"})
	if s.eye.seen != 1 {
		t.Error("showed the scanner what is damaged")
	}
}

// Each step may fail or be the last one before a crash. The next round goes on.
func TestCheckRepeats(t *testing.T) {
	for name, c := range map[string]struct {
		at, code string
		cause    error
		well     bool     // The next document is worth a try.
		left     []string // Also what a crash at this point leaves.
	}{
		"read":        {"get", "DOCUMENT_STORE_TIMEOUT", ports.ErrTimeout, true, []string{"quarantine/O1"}},
		"clean copy":  {"put clean", "DOCUMENT_STORE_DENIED", docstore.ErrDenied, true, []string{"quarantine/O1"}},
		"result":      {"decide", "DOCUMENT_STORE_FAILED", errors.New("no database"), false, []string{"quarantine/O1", "clean/O1"}},
		"next":        {"next", "DOCUMENT_STORE_FAILED", errors.New("no database"), false, []string{"quarantine/O1"}},
		"old copy":    {"delete quarantine", "DOCUMENT_STORE_FAILED", ports.ErrUpstream, true, []string{"quarantine/O1", "clean/O1"}},
		"not decided": {"gone", "", nil, true, []string{"quarantine/O1", "clean/O1"}},
	} {
		s := stationFor("fine")
		var done []string
		s.files.fail[c.at], s.desk.fail[c.at], s.desk.gone = c.cause, c.cause, c.at == "gone"
		if c.at == "delete quarantine" {
			done = []string{"1 CLEAN engine/1"}
		}
		var said []string
		if c.code != "" {
			said = []string{c.code}
		}
		s.expect(t, name, c.well, done, said)
		if !s.has(c.left...) {
			t.Error(name, len(s.files.objects))
		}
		s.files.fail, s.desk.fail, s.desk.gone, s.now = map[string]error{}, map[string]error{}, false, s.now.Add(time.Minute)
		if done == nil {
			s.expect(t, name+" again", true, []string{"1 CLEAN engine/1"}, nil)
			if !s.has("clean/O1") {
				t.Error(name, "left something behind")
			}
		}
	}
}

// The store fails for one object, or for all. The first holds up no other
// document, and the second is not asked for each of them.
func TestStoreTrouble(t *testing.T) {
	bad := func(s *station, objects ...string) {
		for _, name := range objects {
			s.files.fail["get quarantine/"+name] = docstore.ErrDenied
		}
	}
	reads := func(s *station) (n int) {
		for _, call := range s.files.calls {
			if call == "get quarantine" {
				n++
			}
		}
		return n
	}
	s := stationFor("a", "b", "c")
	bad(s, "O1")
	s.expect(t, "one object", true, []string{"2 CLEAN engine/1", "3 CLEAN engine/1"}, []string{"DOCUMENT_STORE_DENIED"})
	for _, minutes := range []time.Duration{1, 2, 4, 8, 16, 16, 16} {
		s.now = s.now.Add(minutes*time.Minute - time.Nanosecond)
		s.expect(t, "too early", true, nil, nil)
		s.now = s.now.Add(time.Nanosecond)
		s.expect(t, "later", true, nil, []string{"DOCUMENT_STORE_DENIED"})
	}

	// Not in a row.
	s = stationFor("a", "b", "c", "d", "e")
	bad(s, "O1", "O2", "O4")
	s.expect(t, "some", true, []string{"3 CLEAN engine/1", "5 CLEAN engine/1"}, []string{"DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED"})
	// In a row. The next round comes to those behind them.
	s = stationFor("a", "b", "c", "d")
	bad(s, "O1", "O2", "O3")
	s.expect(t, "in front", false, nil, []string{"DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED"})
	s.now = s.now.Add(time.Hour)
	s.expect(t, "behind", true, []string{"4 CLEAN engine/1"}, nil)

	// The whole store is away.
	s = stationFor("a", "b", "c", "d", "e", "f", "g")
	s.files.fail["get"] = ports.ErrTimeout
	three := []string{"DOCUMENT_STORE_TIMEOUT", "DOCUMENT_STORE_TIMEOUT", "DOCUMENT_STORE_TIMEOUT"}
	s.expect(t, "away", false, nil, three)
	s.expect(t, "still away", false, nil, three)
	s.expect(t, "the last one", true, nil, three[:1])
	if s.expect(t, "all of them wait", true, nil, nil); reads(s) != 7 {
		t.Error("asked too often", reads(s))
	}
	delete(s.files.fail, "get")
	s.now = s.now.Add(time.Minute)
	s.round(t.Context())
	if len(s.desk.done) != 7 {
		t.Error("not all of them", s.desk.done)
	}

	// The end of the process is no failure of the store.
	s = stationFor("a", "b")
	s.files.fail["get"] = ports.ErrTimeout
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s.round(ctx); len(s.said) != 0 || reads(s) != 1 {
		t.Error("went on after the end", s.said, reads(s))
	}
}

func TestClear(t *testing.T) {
	s := stationFor("a", "b")
	s.Scanner = nil
	s.desk.useless, s.desk.papers, s.desk.proofs = s.desk.papers, nil, 2
	s.files.objects["clean/O2"], s.files.objects["clean/O9"] = []byte("b"), []byte("c")
	for _, at := range []string{"retire", "useless", "purged"} {
		s.desk.fail[at] = errors.New("no database")
		var done []string
		if at == "purged" {
			done = []string{"1 purged"}
		}
		s.expect(t, at, false, done, []string{"DOCUMENT_STORE_FAILED"})
		delete(s.desk.fail, at)
	}
	s.files.fail["delete clean"] = ports.ErrTimeout
	s.expect(t, "store", true, nil, []string{"DOCUMENT_STORE_TIMEOUT", "DOCUMENT_STORE_TIMEOUT"})
	delete(s.files.fail, "delete clean")
	s.files.fail["delete quarantine/O1"], s.now = docstore.ErrDenied, s.now.Add(time.Minute)
	s.expect(t, "one object", true, []string{"2 purged"}, []string{"DOCUMENT_STORE_DENIED"})
	delete(s.files.fail, "delete quarantine/O1")
	s.now = s.now.Add(2 * time.Minute)
	s.desk.proofs = 2
	s.expect(t, "clear", true, []string{"1 purged"}, nil)
	if !s.has("clean/O9") || s.desk.proofs != -1 {
		t.Error("wrong objects", len(s.files.objects), s.desk.proofs)
	}
}

func TestSweep(t *testing.T) {
	s := stationFor()
	old, young := checkNow.Add(-24*time.Hour-time.Nanosecond), checkNow.Add(-24*time.Hour)
	all := map[docstore.Area][]docstore.Entry{
		docstore.Quarantine: {{Name: "A", At: old}, {Name: "B", At: young}, {Name: "C", At: old}, {Name: "D/E", At: old}, {Name: "F", At: old}},
		docstore.Clean:      {{Name: "A", At: old}, {Name: "G", At: young}},
	}
	s.files.entries = func(area docstore.Area, after string) []docstore.Entry {
		for i, e := range all[area] {
			if e.Name > after {
				return all[area][i:min(i+2, len(all[area]))]
			}
		}
		return nil
	}
	for area, entries := range all {
		for _, e := range entries {
			s.files.objects[string(area)+"/"+e.Name] = []byte("x")
		}
	}
	s.desk.needed = []string{"C"}
	for _, at := range []string{"list clean", "needed"} {
		s.files.fail[at], s.desk.fail[at] = ports.ErrTimeout, ports.ErrTimeout
		s.expect(t, at, false, nil, []string{"DOCUMENT_STORE_TIMEOUT"})
		delete(s.files.fail, at)
		delete(s.desk.fail, at)
		// New documents do not wait longer for that.
		calls := len(s.files.calls)
		s.now = s.now.Add(5*time.Minute - time.Nanosecond)
		if s.expect(t, "soon after "+at, true, nil, nil); len(s.files.calls) != calls {
			t.Error("tried again at once", at)
		}
		s.now, s.nextSweep = checkNow, checkNow
	}
	// The first of them came as far as the objects of the other area.
	s.files.objects["quarantine/A"], s.files.objects["quarantine/F"] = []byte("x"), []byte("x")
	s.desk.asked = nil
	s.expect(t, "sweep", true, nil, nil)
	want := [][]string{{"quarantine", "A"}, {"quarantine", "C"}, {"quarantine", "F"}, {"clean", "A"}}
	if !slices.EqualFunc(s.desk.asked, want, slices.Equal) || !s.has("quarantine/B", "quarantine/C", "quarantine/D/E", "clean/G") {
		t.Error(s.desk.asked, len(s.files.objects))
	}
	calls := len(s.files.calls)
	s.now = s.now.Add(time.Hour - time.Nanosecond)
	if s.expect(t, "within the hour", true, nil, nil); len(s.files.calls) != calls {
		t.Error("swept again")
	}
	s.now = s.now.Add(time.Nanosecond)
	if s.expect(t, "an hour later", true, nil, nil); len(s.files.calls) == calls {
		t.Error("never swept again")
	}
}

// One object that stays holds up neither the others nor the documents that wait.
// Three in a row are a store that is away, and the next try begins behind them.
func TestSweepTrouble(t *testing.T) {
	for _, area := range []docstore.Area{docstore.Quarantine, docstore.Clean} {
		s := stationFor()
		names := []string{"A", "B", "C", "D", "E"}
		s.files.entries = func(at docstore.Area, after string) (out []docstore.Entry) {
			for _, name := range names {
				if _, there := s.files.objects[string(at)+"/"+name]; there && name > after {
					out = append(out, docstore.Entry{Name: name})
				}
			}
			return out
		}
		at := string(area) + "/"
		for _, name := range names {
			s.files.objects[at+name] = []byte("x")
		}
		s.files.fail["delete "+at+"B"] = docstore.ErrDenied
		s.expect(t, "one", true, nil, []string{"DOCUMENT_STORE_DENIED"})
		if !s.has(at + "B") {
			t.Error("kept more than one", len(s.files.objects))
		}
		s.expect(t, "no hurry", true, nil, nil)

		for _, name := range names {
			s.files.objects[at+name] = []byte("x")
		}
		s.files.fail["delete "+at+"A"], s.files.fail["delete "+at+"C"] = docstore.ErrDenied, docstore.ErrDenied
		s.now = s.now.Add(time.Hour)
		denied := []string{"DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_DENIED"}
		s.expect(t, "in a row", false, nil, denied)
		s.expect(t, "meanwhile", true, nil, nil)
		s.now = s.now.Add(5 * time.Minute)
		s.expect(t, "behind them", true, nil, nil)
		if !s.has(at+"A", at+"B", at+"C") {
			t.Error("held up", len(s.files.objects))
		}
	}
}

// A database that knows no object at all is the wrong one.
func TestSweepStops(t *testing.T) {
	for orphans, well := range map[int]bool{200: true, 201: false} {
		s := stationFor()
		s.files.entries = func(area docstore.Area, after string) (out []docstore.Entry) {
			for i := range orphans {
				if name := fmt.Sprintf("%04d", i); area == docstore.Clean && name > after && len(out) < 100 {
					out = append(out, docstore.Entry{Name: name})
				}
			}
			return out
		}
		s.round(t.Context())
		deleted := 0
		for _, call := range s.files.calls {
			if call == "delete clean" {
				deleted++
			}
		}
		if well && (deleted != orphans || len(s.said) != 0) || !well && (deleted != 0 || !slices.Equal(s.said, []string{"DOCUMENT_ORPHANS"})) {
			t.Error(orphans, deleted, s.said)
		}
	}
}

func TestRun(t *testing.T) {
	s := stationFor("fine")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var rests []time.Duration
	s.eye.err = scan.ErrUnavailable
	s.Wait = func(_ context.Context, d time.Duration) {
		switch rests = append(rests, d); len(rests) {
		case 11:
			s.eye.err = nil
		case 13:
			cancel()
		}
	}
	if err := s.Run(ctx); err != nil {
		t.Error(err)
	}
	want := []time.Duration{2, 4, 8, 16, 32, 64, 128, 256, 300, 300, 300, 1, 1}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(rests, want) {
		t.Error(rests)
	}
	// The end of the process is no failure.
	s.said, s.desk.fail["next"] = nil, context.Canceled
	if s.round(ctx); len(s.said) != 0 {
		t.Error(s.said)
	}
}
