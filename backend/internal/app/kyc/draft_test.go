package kyc

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// drawer holds one draft. It answers with what it was given.
type drawer struct {
	record  Record
	at      Standing
	version Version
	err     error
	asked   []string
	wanted  Request
}

func (d *drawer) Draft(_ context.Context, uid string) (Record, error) {
	d.asked = append(d.asked, uid)
	return d.record, d.err
}

func (d *drawer) SaveDraft(_ context.Context, who Customer, r Record) (Record, error) {
	d.asked = append(d.asked, who.UID)
	r.SavedAt = time.Unix(1, 0)
	d.record = r
	return r, d.err
}

func (*drawer) AdmitPaper(context.Context, Customer, Paper, Terms) (Paper, bool, error) {
	panic("not here")
}

func (*drawer) AddPaper(context.Context, Customer, Paper, Terms, Sealed) (Paper, error) {
	panic("not here")
}

func (*drawer) DropPaper(context.Context, Customer, string) error { panic("not here") }

func (d *drawer) Submit(_ context.Context, who Customer, in Request, judge func(Record) (Version, error)) (at Standing, err error) {
	d.asked, d.wanted = append(d.asked, who.UID), in
	if d.version, err = judge(d.record); err == nil {
		at, err = d.at, d.err
	}
	return at, err
}

func (d *drawer) Standing(_ context.Context, uid string) (Standing, error) {
	d.asked = append(d.asked, uid)
	return d.at, d.err
}

var writer = Customer{UID: "U1", Revision: 2, Verified: true}

func refused(t *testing.T, name string, err error, code string, fields ...string) {
	t.Helper()
	var r Refusal
	if !errors.As(err, &r) || r.Code != code || !slices.Equal(r.Fields, fields) {
		t.Errorf("%s: %v", name, err)
	}
}

func TestDraft(t *testing.T) {
	store := &drawer{}
	s := Service{Store: store, Matrix: shared(t)}
	form := Form{Type: Business, Fields: map[string]string{"companyName": "A <b> & 'c'", "website": ""},
		Owners: []Owner{{"3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f", map[string]string{"name": "Pat"}}}}
	saved, err := s.SaveDraft(t.Context(), writer, Change{Base: 4, Schema: 3, Form: form})
	if err != nil || len(saved.ID) < 26 || saved.Revision != 5 || saved.Schema != 3 || !saved.SavedAt.Equal(time.Unix(1, 0)) || !reflect.DeepEqual(saved.Form, form) {
		t.Fatal("not what was typed", err, saved.ID, saved.Revision)
	}
	const content = `{"fields":{"companyName":"A <b> & 'c'","website":""},"owners":[{"id":"3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f","fields":{"name":"Pat"}}]}` + "\n"
	if string(store.record.Content) != content || store.record.Type != Business || store.record.Schema != 3 {
		t.Fatal("another content", string(store.record.Content))
	}
	// What an older version asked for and this one does not is gone. The browser
	// goes on with the current version.
	store.record.Schema, store.record.Content = 2, []byte(`{"fields":{"companyName":"A","fax":"1"},"owners":null}`)
	store.record.Papers = []Paper{{ID: "A1"}}
	read, err := s.ReadDraft(t.Context(), writer)
	if err != nil || read.Schema != 3 || !reflect.DeepEqual(read.Form.Fields, map[string]string{"companyName": "A"}) || len(read.Form.Owners) != 0 || len(read.Papers) != 1 || read.Revision != 5 {
		t.Fatal("wrong draft", err)
	}
	if !slices.Equal(store.asked, []string{"U1", "U1"}) {
		t.Fatal(store.asked)
	}
	for _, shown := range []any{Change{Form: form}, saved, store.record} {
		if text := fmt.Sprintf("%v %+v %#v", shown, shown, shown); strings.Contains(text, "Pat") || strings.Contains(text, "companyName") {
			t.Error("printed", text)
		}
	}
	store.record.Content = []byte("nothing")
	_, err = s.ReadDraft(t.Context(), writer)
	refused(t, "unreadable", err, Unavailable)
	store.err = Refusal{Code: Stale}
	_, err = s.ReadDraft(t.Context(), writer)
	refused(t, "store", err, Stale)
	if err.Error() != "application refused: KYC_STALE" {
		t.Error(err)
	}
}

func TestDraftRefusals(t *testing.T) {
	store := &drawer{}
	s := Service{Store: store, Matrix: shared(t)}
	person := func(fields map[string]string) Change {
		return Change{Schema: 3, Form: Form{Type: Individual, Fields: fields}}
	}
	stranger, old := writer, person(nil)
	stranger.Verified, old.Schema = false, 2
	newer := person(nil)
	newer.Schema = 4
	// Every field at its longest, in a character that takes six bytes when it is
	// sealed: more than an answer could ever repeat.
	longest := func(fields []field) map[string]string {
		out := map[string]string{}
		for _, f := range fields {
			most := s.Matrix.Types[f.Type].Max
			if most == 0 {
				most = s.Matrix.Types["text"].Max
			}
			out[f.ID] = strings.Repeat(string(rune(0x2028)), most)
		}
		return out
	}
	long := Change{Schema: 3, Form: Form{Type: Business, Fields: longest(s.Matrix.Business.Fields)}}
	for i := range 20 {
		long.Form.Owners = append(long.Form.Owners, Owner{fmt.Sprintf("00000000-0000-4000-8000-%012d", i), longest(s.Matrix.Business.Owners.Fields)})
	}
	for _, c := range []struct {
		name   string
		who    Customer
		in     Change
		code   string
		fields []string
	}{
		{"address not verified", stranger, person(nil), Unverified, nil},
		{"older version", writer, old, Stale, nil},
		{"newer version", writer, newer, Stale, nil},
		{"unknown field", writer, person(map[string]string{"X1234567": "x"}), Invalid, []string{"fields"}},
		{"too long", writer, person(map[string]string{"firstName": strings.Repeat("a", 201)}), Invalid, []string{"firstName"}},
		{"too much", writer, long, Invalid, []string{"fields"}},
	} {
		_, err := s.SaveDraft(t.Context(), c.who, c.in)
		refused(t, c.name, err, c.code, c.fields...)
	}
	if len(store.asked) != 0 {
		t.Error("stored a refused draft", store.asked)
	}
	if _, err := s.SaveDraft(t.Context(), writer, person(nil)); err != nil || len(store.asked) != 1 {
		t.Error("an empty draft is one too", err)
	}
}
