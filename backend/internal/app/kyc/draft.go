package kyc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// Codes of the shared problem table.
const (
	Invalid     = "INVALID_REQUEST"
	Unverified  = "EMAIL_UNVERIFIED"
	Stale       = "KYC_STALE"
	Unavailable = "UNAVAILABLE"
)

// Refusal names the fields that have to change. It never has a value of one, nor
// a name that the matrix does not know.
type Refusal struct {
	Code   string
	Fields []string
}

func (r Refusal) Error() string { return "application refused: " + r.Code }

// Customer is the one of the session, as it was when the request arrived.
type Customer struct {
	UID      string
	Revision int64 // Of the identity.
	Verified bool
}

// Change replaces the whole draft that has the revision Base. Zero is no draft.
type Change struct {
	ports.Redacted
	Base   int64
	Schema int32
	Form   Form
}

// Draft is what the customer has saved, as far as the current version asks for it.
type Draft struct {
	ports.Redacted
	ID       string
	Revision int64
	Schema   int32
	Form     Form
	Papers   []Paper
	SavedAt  time.Time
}

// Paper describes a document that was sent in. Its bytes are never here.
type Paper struct {
	Document
	ID, MediaType, SHA256, Status string
	Size                          uint32
	SentAt                        time.Time
}

// Record is a draft in the store, which cannot look into its content.
type Record struct {
	ports.Redacted
	ID, Type string
	Revision int64
	Schema   int32
	Content  []byte
	Papers   []Paper
	SavedAt  time.Time
}

// Store keeps one draft for each customer. Save checks in one transaction that
// the customer may still write, that no application is under way, and that the
// draft has the revision before the one of the record. If the draft is that very
// record already, a repeated Save returns it and writes nothing.
type Store interface {
	Draft(ctx context.Context, uid string) (Record, error)
	SaveDraft(context.Context, Customer, Record) (Record, error)
	// AdmitPaper finds the same document under the same number, or refuses what
	// AddPaper would refuse. It changes nothing.
	AdmitPaper(context.Context, Customer, Paper, Terms) (Paper, bool, error)
	// AddPaper asks all of that again and replaces the document that had this
	// purpose. If the document has arrived meanwhile, that one is the answer.
	AddPaper(context.Context, Customer, Paper, Terms, Sealed) (Paper, error)
	DropPaper(ctx context.Context, who Customer, id string) error
	// Submit writes, in one transaction, what the judge makes of the draft, or
	// answers with the refusal of the judge. A request that was accepted before is
	// not judged again: its answer is the version that it made.
	Submit(ctx context.Context, who Customer, in Request, judge func(Record) (Version, error)) (Standing, error)
	Standing(ctx context.Context, uid string) (Standing, error)
}

// Service answers the customer about the own application.
type Service struct {
	Entity string // The legal entity that every document is sealed for.
	Store  Store
	Matrix *Matrix
	// Files is missing where no document store is configured. Then no document is
	// accepted, and everything else works.
	Files docstore.Writer
	// Banking says that this process has a provider of bank accounts.
	Banking bool
	Report  func(code string) // Receives codes only.
	Now     func() time.Time
}

// The answer repeats the content beside a list of documents, and is bounded too.
const mostContent = 240 << 10

func (s Service) ReadDraft(ctx context.Context, who Customer) (Draft, error) {
	r, err := s.Store.Draft(ctx, who.UID)
	return s.opened(r, err)
}

// SaveDraft lets a draft be incomplete. After an unknown outcome the customer may
// send the same change again.
func (s Service) SaveDraft(ctx context.Context, who Customer, c Change) (Draft, error) {
	switch {
	case !who.Verified:
		return Draft{}, Refusal{Code: Unverified}
	case c.Schema != s.Matrix.Version:
		return Draft{}, Refusal{Code: Stale}
	}
	if wrong := s.Matrix.CheckDraft(c.Form); wrong != nil {
		return Draft{}, Refusal{Invalid, wrong}
	}
	content := sealable(c.Form)
	if len(content) > mostContent {
		return Draft{}, Refusal{Invalid, []string{"fields"}}
	}
	r, err := s.Store.SaveDraft(ctx, who, Record{ID: rand.Text(), Type: c.Form.Type, Revision: c.Base + 1, Schema: c.Schema, Content: content})
	return s.opened(r, err)
}

// answers is the sealed text of a form. The type and the version stand beside it.
type answers struct {
	Fields map[string]string `json:"fields"`
	Owners []Owner           `json:"owners"`
}

// sealable writes equal forms in the same way.
func sealable(f Form) []byte {
	return written(answers{f.Fields, f.Owners})
}

func written(v any) []byte {
	var out bytes.Buffer
	text := json.NewEncoder(&out)
	text.SetEscapeHTML(false)
	_ = text.Encode(v) // Strings always fit.
	return out.Bytes()
}

func (s Service) opened(r Record, err error) (Draft, error) {
	if err != nil {
		return Draft{}, err
	}
	var in answers
	if json.Unmarshal(r.Content, &in) != nil {
		return Draft{}, Refusal{Code: Unavailable}
	}
	return Draft{ID: r.ID, Revision: r.Revision, Schema: s.Matrix.Version, Form: s.Matrix.Current(Form{Type: r.Type, Fields: in.Fields, Owners: in.Owners}), Papers: r.Papers, SavedAt: r.SavedAt}, nil
}
