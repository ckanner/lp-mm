package kyc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

const (
	paperNo  = "00000000-0000-4000-8000-0000000000a1"
	personNo = "00000000-0000-4000-8000-0000000000b1"
)

var pdf = []byte("%PDF-1.7 synthetic")

// cabinet is a store of rows. It judges only what the terms say.
type cabinet struct {
	drawer
	old     Paper
	found   bool
	refusal error
	terms   Terms
	added   []Held
	dropped []string
}

func (c *cabinet) AdmitPaper(_ context.Context, _ Customer, _ Paper, terms Terms) (Paper, bool, error) {
	c.terms = terms
	return c.old, c.found, c.refusal
}

func (c *cabinet) AddPaper(_ context.Context, who Customer, p Paper, _ Terms, as Sealed) (Paper, error) {
	c.added = append(c.added, Held{UID: who.UID, Paper: p, Sealed: as})
	p.Status = "QUARANTINED"
	return p, c.err
}

func (c *cabinet) DropPaper(_ context.Context, who Customer, id string) error {
	c.dropped = append(c.dropped, who.UID+" "+id)
	return c.err
}

// shelf keeps objects. The first failures are given in advance.
type shelf struct {
	objects map[string][]byte
	fail    map[string]error // By operation, and maybe area and object.
	calls   []string
	entries func(area docstore.Area, after string) []docstore.Entry
}

func newShelf() *shelf { return &shelf{objects: map[string][]byte{}, fail: map[string]error{}} }

func (s *shelf) note(op string, area docstore.Area, name string) (string, error) {
	s.calls = append(s.calls, op+" "+string(area))
	at := string(area) + "/" + name
	return at, errors.Join(s.fail[op], s.fail[op+" "+string(area)], s.fail[op+" "+at])
}

func (s *shelf) Put(_ context.Context, area docstore.Area, name string, sealed []byte) error {
	at, err := s.note("put", area, name)
	if err == nil {
		s.objects[at] = slices.Clone(sealed)
	}
	return err
}

func (s *shelf) Get(_ context.Context, area docstore.Area, name string) ([]byte, error) {
	at, err := s.note("get", area, name)
	if err != nil {
		return nil, err
	}
	if out, ok := s.objects[at]; ok {
		return out, nil
	}
	return nil, docstore.ErrMissing
}

func (s *shelf) Delete(_ context.Context, area docstore.Area, name string) error {
	at, err := s.note("delete", area, name)
	if err == nil {
		delete(s.objects, at)
	}
	return err
}

func (s *shelf) List(_ context.Context, area docstore.Area, after string) ([]docstore.Entry, error) {
	if _, err := s.note("list", area, after); err != nil {
		return nil, err
	}
	return s.entries(area, after), nil
}

func papersFor(t *testing.T) (Service, *cabinet, *shelf, *[]string) {
	t.Helper()
	store, files, said := &cabinet{}, newShelf(), new([]string)
	return Service{Entity: "issuer", Store: store, Matrix: shared(t), Files: files, Report: func(code string) { *said = append(*said, code) }}, store, files, said
}

func TestExpects(t *testing.T) {
	s, _, _, _ := papersFor(t)
	unverified := writer
	unverified.Verified = false
	const image = "image/png"
	for _, c := range []struct {
		name string
		who  Customer
		in   Upload
		code string
	}{
		{"person", writer, Upload{Document: Document{Slot: "passport"}, MediaType: image}, ""},
		{"company", writer, Upload{Document: Document{Slot: "governance"}, MediaType: "image/jpeg"}, ""},
		{"owner", writer, Upload{Document: Document{Slot: "ownerId", Owner: personNo}, MediaType: "application/pdf"}, ""},
		{"proof", unverified, Upload{Document: Document{Slot: "recoveryIdentity"}, MediaType: image, Proof: true}, ""},
		{"unknown slot", writer, Upload{Document: Document{Slot: "selfie"}, MediaType: image}, Invalid},
		{"owner document of nobody", writer, Upload{Document: Document{Slot: "ownerId"}, MediaType: image}, Invalid},
		{"other document of an owner", writer, Upload{Document: Document{Slot: "passport", Owner: personNo}, MediaType: image}, Invalid},
		{"owner without a number", writer, Upload{Document: Document{Slot: "ownerId", Owner: "E12345678"}, MediaType: image}, Invalid},
		// A session of a recovery reaches the route of a proof only.
		{"application as a proof", writer, Upload{Document: Document{Slot: "passport"}, MediaType: image, Proof: true}, Invalid},
		{"proof as an application", writer, Upload{Document: Document{Slot: "recoveryIdentity"}, MediaType: image}, Invalid},
		{"proof of an owner", writer, Upload{Document: Document{Slot: "recoveryIdentity", Owner: personNo}, MediaType: image, Proof: true}, Invalid},
		{"media type", writer, Upload{Document: Document{Slot: "passport"}, MediaType: "image/webp"}, Unreadable},
		{"no media type", writer, Upload{Document: Document{Slot: "passport"}}, Unreadable},
		{"unverified", unverified, Upload{Document: Document{Slot: "passport"}, MediaType: image}, Unverified},
	} {
		c.in.ID = paperNo
		if err := s.Expects(c.who, c.in); c.code == "" {
			if err != nil {
				t.Error(c.name, err)
			}
		} else {
			refused(t, c.name, err, c.code)
		}
		// The number appears in addresses and logs, so it is no number of a document.
		c.in.ID = "E12345678"
		if c.code == "" {
			refused(t, c.name+" with another number", s.Expects(c.who, c.in), Invalid)
		}
	}
	s.Files = nil
	refused(t, "no document store", s.Expects(writer, Upload{Document: Document{Slot: "passport"}, ID: paperNo, MediaType: image}), Unavailable)
}

func TestUpload(t *testing.T) {
	s, store, files, said := papersFor(t)
	in := Upload{Document: Document{Slot: "passport"}, ID: paperNo, MediaType: "application/pdf", Body: slices.Clone(pdf)}
	got, err := s.Upload(t.Context(), writer, in)
	want := Paper{Document: in.Document, ID: paperNo, MediaType: in.MediaType, SHA256: "527a1b04958736151d2dbdd2fd55f1d1236c12edd3bc42226cde6e2e69c738bc", Status: "QUARANTINED", Size: uint32(len(pdf))}
	if err != nil || got != want || len(store.added) != 1 {
		t.Fatal(got, err)
	}
	held := store.added[0]
	sealed := files.objects["quarantine/"+held.Object]
	if len(files.objects) != 1 || len(held.Object) != 26 || len(held.Key.Reveal()) != 32 || bytes.Contains(sealed, []byte("synthetic")) {
		t.Fatal("not sealed", len(files.objects))
	}
	if plain, ok := unseal(held.Key, place("issuer", "U1", held.Paper), sealed); !ok || !bytes.Equal(plain, pdf) {
		t.Error("does not open")
	}
	// The object belongs to this row alone, whoever moves it.
	for name, change := range map[string]func(*Paper){
		"number": func(p *Paper) { p.ID = personNo }, "slot": func(p *Paper) { p.Slot = "wealthProof" }, "owner": func(p *Paper) { p.Owner = personNo },
		"media type": func(p *Paper) { p.MediaType = "image/png" }, "content": func(p *Paper) { p.SHA256 = strings.Repeat("0", 64) },
	} {
		p := held.Paper
		change(&p)
		if plain, ok := unseal(held.Key, place("issuer", "U1", p), sealed); ok || plain != nil {
			t.Error("opens for another", name)
		}
	}
	for _, at := range [][]byte{place("other", "U1", held.Paper), place("issuer", "U2", held.Paper)} {
		if _, ok := unseal(held.Key, at, sealed); ok {
			t.Error("opens for somebody else")
		}
	}
	sealed[len(sealed)-1] ^= 1
	if _, ok := unseal(held.Key, place("issuer", "U1", held.Paper), sealed); ok {
		t.Error("opens after a change")
	}
	if _, ok := unseal(ports.Secret{}, nil, sealed); ok {
		t.Error("opens without a key")
	}
	in.Body = slices.Clone(pdf)
	if _, err = s.Upload(t.Context(), writer, in); err != nil || store.added[1].Object == held.Object || store.added[1].Key == held.Key {
		t.Error("used a key or a name again", err)
	}
	if text := fmt.Sprintf("%v %+v %#v %+v", in, held, held.Sealed, held); strings.Contains(text, "synthetic") || strings.Contains(text, held.Object) {
		t.Error("printed", text)
	}
	if len(*said) != 0 {
		t.Error(*said)
	}
}

// With the spare room behind it a file needs no second copy.
func TestSealInPlace(t *testing.T) {
	key, plain := ports.NewSecret(strings.Repeat("k", 32)), make([]byte, len(pdf), len(pdf)+Spare)
	copy(plain, pdf)
	sealed := seal(key, nil, plain)
	if &sealed[0] != &plain[0] || len(sealed) != cap(plain) {
		t.Error("took more room", len(sealed))
	}
	if got, ok := unseal(key, nil, sealed); !ok || !bytes.Equal(got, pdf) || bytes.Contains(sealed, pdf) {
		t.Error("does not open")
	}
}

func TestUploadRefusals(t *testing.T) {
	s, store, files, said := papersFor(t)
	in := Upload{Document: Document{Slot: "passport"}, ID: paperNo, MediaType: "application/pdf", Body: pdf}
	jpeg, png := []byte("\xff\xd8\xff\xe0"), []byte("\x89PNG\r\n\x1a\nIHDR")
	files.fail["put"] = errors.New("reached the store")
	for name, c := range map[string]struct {
		media string
		body  []byte
		good  bool
	}{
		"jpeg": {"image/jpeg", jpeg, true}, "png": {"image/png", png, true}, "pdf": {"application/pdf", pdf, true},
		"empty": {"image/png", nil, false}, "short": {"image/png", png[:7], false}, "jpeg as png": {"image/png", jpeg, false}, "png as pdf": {"application/pdf", png, false},
		"late start": {"application/pdf", append([]byte("\n"), pdf...), false}, "page": {"application/pdf", []byte("<html>%PDF-"), false},
		"largest": {"application/pdf", append(slices.Clone(pdf), make([]byte, 5<<20-len(pdf))...), true}, "too large": {"application/pdf", append(slices.Clone(pdf), make([]byte, 5<<20-len(pdf)+1)...), false},
	} {
		in.MediaType, in.Body = c.media, c.body
		files.calls = nil
		_, err := s.Upload(t.Context(), writer, in)
		if refused(t, name, err, map[bool]string{true: Unavailable, false: Unreadable}[c.good]); (len(files.calls) == 1) != c.good {
			t.Error(name, files.calls)
		}
	}
	in.MediaType, in.Body = "application/pdf", pdf
	files.calls = nil
	other := in
	other.Slot = "selfie"
	_, err := s.Upload(t.Context(), writer, other)
	refused(t, "unknown slot", err, Invalid)
	// What is there already is not written again, and neither is what is refused.
	store.old, store.found = Paper{ID: paperNo, Status: "CLEAN"}, true
	if got, err := s.Upload(t.Context(), writer, in); err != nil || got != store.old {
		t.Error("another answer", err)
	}
	store.found, store.refusal = false, Refusal{Code: Stale}
	_, err = s.Upload(t.Context(), writer, in)
	refused(t, "store", err, Stale)
	if len(files.calls) != 0 || len(store.added) != 0 {
		t.Error("wrote", files.calls)
	}
	// Without an answer of the store of objects there is no row.
	store.refusal, *said = nil, nil
	codes := map[error]string{docstore.ErrDenied: "DOCUMENT_STORE_DENIED", docstore.ErrMissing: "DOCUMENT_STORE_MISSING", ports.ErrTimeout: "DOCUMENT_STORE_TIMEOUT", ports.ErrUpstream: "DOCUMENT_STORE_FAILED"}
	for cause, code := range codes {
		files.fail["put"] = cause
		_, err = s.Upload(t.Context(), writer, in)
		refused(t, code, err, Unavailable)
		if !slices.Equal(*said, []string{code}) || len(store.added) != 0 {
			t.Error(code, *said, len(store.added))
		}
		*said = nil
	}
	delete(files.fail, "put")
	store.err = Refusal{Code: "RESULT_UNKNOWN"}
	_, err = s.Upload(t.Context(), writer, in)
	refused(t, "outcome of the row", err, "RESULT_UNKNOWN")
}

func TestTerms(t *testing.T) {
	s, store, _, _ := papersFor(t)
	content := func(owners string) []byte { return []byte(`{"fields":{},"owners":[` + owners + `]}`) }
	company, person := Record{Type: Business, Content: content(`{"id":"` + personNo + `","fields":{}}`)}, Record{Type: Individual, Content: content("")}
	for name, c := range map[string]struct {
		d               Document
		company, person bool
	}{
		"company": {Document{Slot: "governance"}, true, false}, "person": {Document{Slot: "passport"}, false, true}, "owner": {Document{Slot: "ownerId", Owner: personNo}, true, false},
		"unlisted owner": {Document{Slot: "ownerId", Owner: paperNo}, false, false},
		// Needed only by some, but the answer that decides may still change.
		"conditional": {Document{Slot: "chinaIdFront"}, false, true},
	} {
		if _, err := s.Upload(t.Context(), writer, Upload{Document: c.d, ID: paperNo, MediaType: "application/pdf", Body: pdf}); err != nil {
			t.Fatal(name, err)
		}
		if store.terms.Most != 60 || store.terms.Fits(company) != c.company || store.terms.Fits(person) != c.person || store.terms.Fits(Record{Type: Business, Content: []byte("?")}) {
			t.Error(name)
		}
	}
	if _, err := s.Upload(t.Context(), writer, Upload{Document: Document{Slot: "recoveryIdentity"}, ID: paperNo, MediaType: "application/pdf", Body: pdf, Proof: true}); err != nil || store.terms.Most != 5 || store.terms.Fits != nil {
		t.Error("proof", err)
	}
	if len(starts) != len(s.Matrix.Upload.MediaTypes) {
		t.Error("a start of a file that nobody may send")
	}
}

func TestDropPaper(t *testing.T) {
	s, store, _, _ := papersFor(t)
	if err := s.DropPaper(t.Context(), writer, paperNo); err != nil || !slices.Equal(store.dropped, []string{"U1 " + paperNo}) {
		t.Error(err, store.dropped)
	}
	refused(t, "number", s.DropPaper(t.Context(), writer, "E12345678"), Invalid)
	store.err = Refusal{Code: Stale}
	refused(t, "store", s.DropPaper(t.Context(), writer, paperNo), Stale)
	if len(store.dropped) != 2 {
		t.Error(store.dropped)
	}
}
