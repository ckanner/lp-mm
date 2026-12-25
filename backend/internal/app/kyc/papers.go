package kyc

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// Unreadable is a file that is not what it says, or that this purpose does not
// take.
const Unreadable = "ATTACHMENT_INVALID"

// Shut means that no document is accepted here. Trying again does not help, unlike
// after Unavailable.
const Shut = "UPLOADS_CLOSED"

// Within a day a customer sends at most so many documents of an application, and
// so many for a recovery.
const (
	mostPapers = 60
	mostProofs = 5
)

// starts tells the media types apart by the first bytes of a file.
var starts = map[string]string{"image/jpeg": "\xff\xd8\xff", "image/png": "\x89PNG\r\n\x1a\n", "application/pdf": "%PDF-"}

// readable says whether this build can judge every file that the table admits.
func (m *Matrix) readable() bool {
	return m.Upload.MaxBytes > 0 && len(m.Upload.MediaTypes) > 0 && len(m.Recovery.Attachments) == 1 && m.Recovery.Attachments[0].Slot != "" &&
		!slices.ContainsFunc(m.Upload.MediaTypes, func(name string) bool { return starts[name] == "" })
}

// Upload is one file as the customer sends it. A proof belongs to a recovery and
// can be sent by somebody who cannot sign in completely. The body is gone after
// its use.
type Upload struct {
	ports.Redacted
	Document
	ID, MediaType string
	Proof         bool
	Body          []byte
}

// Terms are what the store has to find, in the same transaction, before it takes
// a document.
type Terms struct {
	Most int // Of this kind within a day.
	// Fits judges the draft that the document belongs to. A proof has none.
	Fits func(Record) bool
}

// Sealed opens the object of one document. The key is made for that object alone.
type Sealed struct {
	ports.Redacted
	Object string
	Key    ports.Secret
}

// Expects judges what is known about an upload before its body has arrived.
func (s Service) Expects(who Customer, in Upload) error {
	m := s.Matrix
	known := m.Individual.Attachments.has(in.Slot) || m.Business.Attachments.has(in.Slot)
	if in.Owner != "" {
		known = m.Business.Owners.Attachments.has(in.Slot) && m.ids.MatchString(in.Owner)
	}
	if in.Proof {
		known = m.Recovery.Attachments.has(in.Slot) && in.Owner == ""
	}
	switch {
	case !known || !m.ids.MatchString(in.ID):
		return Refusal{Code: Invalid}
	case !slices.Contains(m.Upload.MediaTypes, in.MediaType):
		return Refusal{Code: Unreadable}
	case !in.Proof && !who.Verified:
		return Refusal{Code: Unverified}
	case s.Files == nil:
		return Refusal{Code: Shut}
	}
	return nil
}

// Upload keeps one document in quarantine and makes it the current one for its
// purpose. The object is written before its row: whatever goes wrong in between
// leaves an object that nobody knows, and never a row without an object. After an
// unknown outcome the customer sends the same document under the same number, and
// gets the first answer.
func (s Service) Upload(ctx context.Context, who Customer, in Upload) (Paper, error) {
	if err := s.Expects(who, in); err != nil {
		return Paper{}, err
	}
	if len(in.Body) > s.Matrix.Upload.MaxBytes || !bytes.HasPrefix(in.Body, []byte(starts[in.MediaType])) {
		return Paper{}, Refusal{Code: Unreadable}
	}
	sum := sha256.Sum256(in.Body)
	p := Paper{Document: in.Document, ID: in.ID, MediaType: in.MediaType, SHA256: hex.EncodeToString(sum[:]), Size: uint32(len(in.Body))}
	terms := Terms{Most: mostPapers, Fits: func(r Record) bool { return s.fits(r, in.Document) }}
	if in.Proof {
		terms = Terms{Most: mostProofs}
	}
	if old, found, err := s.Store.AdmitPaper(ctx, who, p, terms); err != nil || found {
		return old, err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key) // It never fails.
	as := Sealed{Object: rand.Text(), Key: ports.NewSecret(string(key))}
	if err := s.Files.Put(ctx, docstore.Quarantine, as.Object, seal(as.Key, place(s.Entity, who.UID, p), in.Body)); err != nil {
		s.Report(storeCode(err))
		return Paper{}, Refusal{Code: Unavailable}
	}
	return s.Store.AddPaper(ctx, who, p, terms, as)
}

// fits says whether the draft asks for such a document. Whether it needs one yet
// may still change, so only the application itself decides about that.
func (s Service) fits(r Record, d Document) bool {
	f, err := s.opened(r, nil)
	if err != nil {
		return false
	}
	body, own, _ := s.Matrix.parts(r.Type)
	if d.Owner == "" {
		return body.Attachments.has(d.Slot)
	}
	return own.Attachments.has(d.Slot) && slices.ContainsFunc(f.Form.Owners, func(o Owner) bool { return o.ID == d.Owner })
}

// DropPaper takes a document back. A version that was submitted keeps it.
func (s Service) DropPaper(ctx context.Context, who Customer, id string) error {
	if !s.Matrix.ids.MatchString(id) {
		return Refusal{Code: Invalid}
	}
	return s.Store.DropPaper(ctx, who, id)
}

// storeCode names a failure for the log. It never quotes the store.
func storeCode(err error) string {
	switch {
	case errors.Is(err, docstore.ErrDenied):
		return "DOCUMENT_STORE_DENIED"
	case errors.Is(err, docstore.ErrMissing):
		return "DOCUMENT_STORE_MISSING"
	case errors.Is(err, ports.ErrTimeout):
		return "DOCUMENT_STORE_TIMEOUT"
	}
	return "DOCUMENT_STORE_FAILED"
}

// place is what an object is about. Under the row of another customer, purpose or
// content it does not open.
func place(entity, uid string, p Paper) []byte {
	return []byte(ports.Canonical("octoport-document/v1", entity, uid, p.ID, p.Slot, p.Owner, p.MediaType, p.SHA256).Reveal())
}

func sealer(key ports.Secret) (cipher.AEAD, error) {
	block, err := aes.NewCipher([]byte(key.Reveal()))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Spare is the room behind a file that its sealed form needs in addition.
const Spare = 28

// seal takes the space of the file itself, so that an upload never needs twice
// its size.
func seal(key ports.Secret, place, plain []byte) []byte {
	aead, _ := sealer(key) // 32 bytes always fit.
	return aead.Seal(plain[:0], nil, plain, place)
}

// unseal gives nothing back if a single byte has changed.
func unseal(key ports.Secret, place, sealed []byte) ([]byte, bool) {
	aead, err := sealer(key)
	if err != nil {
		return nil, false
	}
	plain, err := aead.Open(nil, nil, sealed, place)
	return plain, err == nil
}
