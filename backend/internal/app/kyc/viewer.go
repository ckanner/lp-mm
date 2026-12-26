package kyc

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

// Why somebody gets no picture although the look is on record. What is wrong with
// the document itself has a code of its own, see documentCodes.
const (
	PreviewBusy   = "PREVIEW_BUSY"
	PreviewFailed = "PREVIEW_FAILED"
	DocumentAway  = "DOCUMENT_UNAVAILABLE" // The store does not give it out, or it is another one.
	NoSuchPage    = "NO_SUCH_PAGE"
)

// The customer has to send another document for each of these.
const (
	DocumentLocked   = "DOCUMENT_ENCRYPTED"
	DocumentBroken   = "DOCUMENT_UNREADABLE"
	DocumentLong     = "DOCUMENT_TOO_MANY_PAGES"
	DocumentTooLarge = "DOCUMENT_TOO_LARGE"
)

var documentCodes = map[preview.Refused]string{
	"ENCRYPTED": DocumentLocked, "DAMAGED": DocumentBroken, "TOO_MANY_PAGES": DocumentLong, "TOO_LARGE": DocumentTooLarge, "NO_SUCH_PAGE": NoSuchPage,
}

// readPaper opens a document that has passed the scan. It gives nothing back if it
// is not the one that was scanned.
func readPaper(ctx context.Context, files docstore.Reader, entity string, held Held) ([]byte, error) {
	sealed, err := files.Get(ctx, docstore.Clean, held.Object)
	if err != nil {
		return nil, err
	}
	plain, ok := unseal(held.Key, place(entity, held.UID, held.Paper), sealed)
	if !ok {
		return nil, errDamaged
	}
	return plain, nil
}

// Viewer shows one page of a document to somebody whose look is on record.
type Viewer struct {
	Entity string
	Files  docstore.Reader
	Drawer preview.Drawer
	// Turn has room for one. Two documents at a time are too much for the memory.
	Turn chan struct{}
	// Wait is for the turn, and Timeout for reading and drawing. Together they leave
	// some time for the rest of the request.
	Wait, Timeout time.Duration
	Now           func() time.Time
	// Shown records that the page was drawn, and how many there are.
	Shown func(ctx context.Context, view int64, pages int) error
	// Report receives a code and the number of the look. It hears nothing of a page
	// that only had to wait.
	Report func(ctx context.Context, code, operation string)
}

// Look is what the record says, with the document.
type Look struct {
	Held
	View             int64
	Page             int
	Staff, Operation string
}

// Page gives the marked picture only after the record says that it was drawn.
func (v *Viewer) Page(ctx context.Context, in Look) (preview.Picture, error) {
	out, err := v.draw(ctx, in)
	if err == nil {
		if err = v.Shown(ctx, in.View, out.Pages); err != nil {
			return preview.Picture{}, err
		}
		return out, nil
	}
	if ctx.Err() != nil { // The request is over, whatever became of the page.
		return preview.Picture{}, ctx.Err()
	}
	if errors.Is(err, preview.ErrBusy) {
		return preview.Picture{}, Refusal{Code: PreviewBusy}
	}
	code := viewCode(err)
	v.Report(ctx, code, in.Operation)
	return preview.Picture{}, Refusal{Code: code}
}

func (v *Viewer) draw(ctx context.Context, in Look) (preview.Picture, error) {
	turn, stop := context.WithTimeout(ctx, v.Wait)
	defer stop()
	select {
	case v.Turn <- struct{}{}:
		defer func() { <-v.Turn }()
	case <-turn.Done():
		return preview.Picture{}, preview.ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, v.Timeout)
	defer cancel()
	plain, err := readPaper(ctx, v.Files, v.Entity, in.Held)
	if err != nil {
		return preview.Picture{}, stored(err)
	}
	defer clear(plain)
	return v.Drawer.Draw(ctx, preview.Sheet{Kind: in.MediaType, Body: plain, Page: in.Page, Staff: in.Staff, At: v.Now(), Operation: in.Operation})
}

func viewCode(err error) string {
	var refused preview.Refused
	switch {
	case errors.Is(err, errStore):
		return DocumentAway
	case errors.As(err, &refused) && documentCodes[refused] != "":
		return documentCodes[refused]
	}
	return PreviewFailed
}
