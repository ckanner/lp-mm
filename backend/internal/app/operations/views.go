package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

// FieldView asks for one section of an application in full. OwnerID names one owner
// of a business, and Reference the case that somebody looks for.
type FieldView struct {
	OperationID   string `json:"operationId"`
	ApplicationID string `json:"applicationId"`
	Version       string `json:"version"`
	OwnerID       string `json:"ownerId"`
	Section       string `json:"section"`
	Reference     string `json:"reference"`
}

// PaperView asks for one page of a document, either of a version of an application
// or for a request for recovery.
type PaperView struct {
	OperationID   string `json:"operationId"`
	ApplicationID string `json:"applicationId"`
	Version       string `json:"version"`
	RecoveryID    string `json:"recoveryId"`
	AttachmentID  string `json:"attachmentId"`
	Page          string `json:"page"`
	Reference     string `json:"reference"`
}

const (
	viewPrefix = "WALLET_VIEW_"
	viewFields = viewPrefix + "FIELDS"
	viewPaper  = viewPrefix + "PAPER"
)

func (c FieldView) CommandID() string { return c.OperationID }

// Valid says whether the request is complete. What it names may still be missing.
func (c FieldView) Valid() bool {
	return id.ValidID(c.OperationID) && id.ValidID(c.ApplicationID) && c.At() > 0 && (c.OwnerID == "" || id.ValidID(c.OwnerID)) && id.ValidID(c.Section) && id.ValidID(c.Reference)
}

// At is the version.
func (c FieldView) At() int64 { return count(c.Version) }

// Intent has nothing in it that is personal.
func (c FieldView) Intent(entity string) WalletIntent {
	return viewIntent(c.OperationID, viewFields, c.Reference, entity, c.ApplicationID, c.Version, c.OwnerID, c.Section)
}

func (c PaperView) CommandID() string { return c.OperationID }

// Valid says whether the request is complete and about one thing only.
func (c PaperView) Valid() bool {
	application := id.ValidID(c.ApplicationID) && c.At() > 0 && c.RecoveryID == ""
	recovery := id.ValidID(c.RecoveryID) && c.ApplicationID+c.Version == ""
	return id.ValidID(c.OperationID) && (application || recovery) && id.ValidID(c.AttachmentID) && c.Number() > 0 && id.ValidID(c.Reference)
}

// At is the version, or nothing for a recovery.
func (c PaperView) At() int64 { return count(c.Version) }

// Number is the page, counted from one.
func (c PaperView) Number() int {
	n := count(c.Page)
	if n > 1000 {
		return 0
	}
	return int(n)
}

// Intent has nothing in it that is personal.
func (c PaperView) Intent(entity string) WalletIntent {
	return viewIntent(c.OperationID, viewPaper, c.Reference, entity, c.ApplicationID, c.Version, c.RecoveryID, c.AttachmentID, c.Page)
}

func viewIntent(operation, action, reference string, what ...string) WalletIntent {
	fixed, _ := json.Marshal(append(what, reference)) // Strings always fit.
	sum := sha256.Sum256(fixed)
	return WalletIntent{operation, action, reference, hex.EncodeToString(sum[:])}
}

// ViewTime is how long the page keeps what somebody has looked at.
const ViewTime = 2 * time.Minute

// FieldLook is the answer. Without a disclosure the number was used before, and
// whoever wants to look again takes another one.
type FieldLook struct {
	Receipt    Receipt          `json:"receipt"`
	Disclosure *FieldDisclosure `json:"disclosure,omitempty"`
}

// FieldDisclosure is one section in full. It is for one look, and nobody keeps it.
type FieldDisclosure struct {
	Section   string       `json:"section"`
	OwnerID   string       `json:"ownerId"`
	Fields    []PlainField `json:"fields"`
	ExpiresAt string       `json:"expiresAt"`
}
type PlainField struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

// PaperLook is what the console needs to show the page. It stays in the process.
// Without a document the number was used before. View is its record, for when the
// page was drawn.
type PaperLook struct {
	Receipt Receipt   `json:"-"`
	View    int64     `json:"-"`
	Paper   *kyc.Held `json:"-"`
}

// PaperPage is the marked picture of one page and what belongs to it. It is not JSON.
type PaperPage struct {
	PNG       []byte `json:"-"`
	Pages     int    `json:"-"`
	Plain     bool   `json:"-"`
	ExpiresAt string `json:"-"`
}

// Runner answers one request of the console.
type Runner = func(context.Context, id.Request, id.Rules, authn.Ticket, Request) (any, error)

// PageOpener draws the page of a look that is on record.
type PageOpener interface {
	Page(ctx context.Context, in kyc.Look) (preview.Picture, error)
}

// WithPages draws the page that somebody may see. Only the marked picture goes on.
func WithPages(run Runner, pages PageOpener, now func() time.Time) Runner {
	return func(ctx context.Context, r id.Request, rules id.Rules, t authn.Ticket, in Request) (any, error) {
		out, err := run(ctx, r, rules, t, in)
		look, ok := out.(PaperLook)
		if err != nil || !ok || look.Paper == nil {
			return out, err
		}
		c, _ := in.Command.(PaperView)
		got, err := pages.Page(ctx, kyc.Look{Held: *look.Paper, View: look.View, Page: c.Number(), Staff: look.Receipt.Audit.Actor, Operation: c.OperationID})
		var refused kyc.Refusal
		if errors.As(err, &refused) {
			return nil, &Failure{OperationID: c.OperationID, Code: refused.Code}
		}
		if err != nil {
			return nil, err
		}
		return PaperPage{PNG: got.PNG, Pages: got.Pages, Plain: got.Plain, ExpiresAt: now().Add(ViewTime).UTC().Format("2006-01-02T15:04:05.000Z")}, nil
	}
}

// Whether documents can be shown here at all.
const (
	PreviewReady       = "READY"
	PreviewUnavailable = "UNAVAILABLE"
)

// PageOf is how the records name a page.
func PageOf(attachment string, page int) string { return attachment + ":" + strconv.Itoa(page) }
