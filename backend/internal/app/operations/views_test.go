package operations

import (
	"testing"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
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
