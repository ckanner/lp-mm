package operations

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

func TestFieldView(t *testing.T) {
	good := FieldView{OperationID: "look-1", ApplicationID: "APP1", Version: "2", Section: "NAME", Reference: "CASE-1"}
	want := good.Intent("issuer")
	if !good.Valid() || good.At() != 2 || good.CommandID() != "look-1" || want.CommandID() != "look-1" || want.Action() != "WALLET_VIEW_FIELDS" || want.Reason() != "CASE-1" || want.ReadGrant() != id.WalletCompliance || len(want.Fingerprint()) != 64 {
		t.Fatal(want)
	}
	owner := good
	if owner.OwnerID = "O1"; !owner.Valid() {
		t.Error("refused an owner")
	}
	for name, c := range map[string]struct {
		change func(*FieldView)
		valid  bool
	}{
		"application": {func(c *FieldView) { c.ApplicationID = "APP2" }, true}, "version": {func(c *FieldView) { c.Version = "3" }, true}, "owner": {func(c *FieldView) { c.OwnerID = "O1" }, true},
		"section": {func(c *FieldView) { c.Section = "ADDRESS" }, true}, "case": {func(c *FieldView) { c.Reference = "CASE-2" }, true}, "shifted": {func(c *FieldView) { c.OwnerID, c.Section = "NAME", "" }, false},
		"no application": {func(c *FieldView) { c.ApplicationID = "" }, false}, "no version": {func(c *FieldView) { c.Version = "02" }, false}, "an odd owner": {func(c *FieldView) { c.OwnerID = "a b" }, false},
		"no section": {func(c *FieldView) { c.Section = "" }, false}, "no case": {func(c *FieldView) { c.Reference = "" }, false},
	} {
		other := good
		c.change(&other)
		if other.Valid() != c.valid || other.Intent("issuer").Fingerprint() == want.Fingerprint() {
			t.Error(name)
		}
	}
	if good.OperationID = ""; good.Valid() || good.Intent("issuer").Fingerprint() != want.Fingerprint() || good.Intent("other").Fingerprint() == want.Fingerprint() {
		t.Error("another number")
	}
}

func TestPaperView(t *testing.T) {
	good := PaperView{OperationID: "look-1", ApplicationID: "APP1", Version: "2", AttachmentID: "D1", Page: "12", Reference: "CASE-1"}
	want := good.Intent("issuer")
	if !good.Valid() || good.At() != 2 || good.Number() != 12 || good.CommandID() != "look-1" || want.CommandID() != "look-1" || want.Action() != "WALLET_VIEW_PAPER" || want.Reason() != "CASE-1" || PageOf("D1", 12) != "D1:12" {
		t.Fatal(want)
	}
	recovery := PaperView{OperationID: "look-1", RecoveryID: "REC1", AttachmentID: "D1", Page: "1", Reference: "CASE-1"}
	if !recovery.Valid() || recovery.At() != 0 {
		t.Error("refused a recovery")
	}
	for name, c := range map[string]struct {
		change func(*PaperView)
		valid  bool
	}{
		"application": {func(c *PaperView) { c.ApplicationID = "APP2" }, true}, "version": {func(c *PaperView) { c.Version = "3" }, true}, "document": {func(c *PaperView) { c.AttachmentID = "D2" }, true}, "page": {func(c *PaperView) { c.Page = "1" }, true},
		"case": {func(c *PaperView) { c.Reference = "CASE-2" }, true}, "the last page": {func(c *PaperView) { c.Page = "1000" }, true}, "a page too far": {func(c *PaperView) { c.Page = "1001" }, false}, "no page": {func(c *PaperView) { c.Page = "0" }, false},
		"no version": {func(c *PaperView) { c.Version = "" }, false}, "no application": {func(c *PaperView) { c.ApplicationID = "" }, false}, "both": {func(c *PaperView) { c.RecoveryID = "REC1" }, false},
		"a recovery": {func(c *PaperView) { *c = recovery }, true}, "a recovery with a version": {func(c *PaperView) { *c = recovery; c.Version = "2" }, false}, "a recovery of an application": {func(c *PaperView) { *c = recovery; c.ApplicationID = "APP1" }, false},
		"nothing": {func(c *PaperView) { c.ApplicationID, c.Version = "", "" }, false}, "no document": {func(c *PaperView) { c.AttachmentID = "" }, false}, "no case": {func(c *PaperView) { c.Reference = "" }, false},
	} {
		other := good
		c.change(&other)
		if other.Valid() != c.valid || other.Intent("issuer").Fingerprint() == want.Fingerprint() {
			t.Error(name)
		}
	}
	if good.OperationID = ""; good.Valid() {
		t.Error("no number")
	}
}

type opener func(kyc.Look) (preview.Picture, error)

func (o opener) Page(_ context.Context, in kyc.Look) (preview.Picture, error) { return o(in) }

func TestWithPages(t *testing.T) {
	broken := errors.New("broken")
	command := PaperView{OperationID: "look-1", AttachmentID: "D1", Page: "2"}
	look := PaperLook{Receipt: Receipt{OperationID: "look-1", Audit: &Audit{Actor: "ops-1"}}, View: 9, Paper: &kyc.Held{UID: "U1"}}
	again := look
	again.Paper = nil
	page := PaperPage{PNG: []byte("marked"), Pages: 3, Plain: true, ExpiresAt: "2026-12-25T00:02:00.007Z"}
	for name, c := range map[string]struct {
		out       any
		err, draw error
		want      any
		wrong     error
		drawn     bool
	}{
		"a page":            {out: look, want: page, drawn: true},
		"used before":       {out: again, want: again},
		"something else":    {out: "risk", want: "risk"},
		"refused":           {err: broken, wrong: broken},
		"a refusal and all": {out: look, err: broken, want: look, wrong: broken},
		"no such page":      {out: look, draw: kyc.Refusal{Code: "NO_SUCH_PAGE"}, wrong: &Failure{OperationID: "look-1", Code: "NO_SUCH_PAGE"}, drawn: true},
		"not on record":     {out: look, draw: broken, wrong: broken, drawn: true},
	} {
		drawn := false
		run := WithPages(func(_ context.Context, r id.Request, _ id.Rules, _ authn.Ticket, in Request) (any, error) {
			if r.RequestID != "R1" || in.Command != command {
				t.Error(name, "another request")
			}
			return c.out, c.err
		}, opener(func(in kyc.Look) (preview.Picture, error) {
			drawn = true
			if want := (kyc.Look{Held: *look.Paper, View: 9, Page: 2, Staff: "ops-1", Operation: "look-1"}); !reflect.DeepEqual(in, want) {
				t.Error(name, "another look")
			}
			if c.draw != nil {
				return preview.Picture{}, c.draw
			}
			return preview.Picture{PNG: []byte("marked"), Pages: 3, Plain: true}, nil
		}), func() time.Time { return time.Date(2026, 12, 25, 8, 0, 0, 7e6, time.FixedZone("", 8*3600)) })
		out, err := run(t.Context(), id.Request{RequestID: "R1"}, id.Rules{}, authn.Ticket{}, Request{Command: command})
		if !reflect.DeepEqual(out, c.want) || !reflect.DeepEqual(err, c.wrong) || drawn != c.drawn {
			t.Errorf("%s: %v", name, err)
		}
	}
}
