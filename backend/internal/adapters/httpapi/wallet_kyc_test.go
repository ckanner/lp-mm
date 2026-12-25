package httpapi

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
)

func (k *clerk) ReadDraft(_ context.Context, who kyc.Customer) (kyc.Draft, error) {
	k.filler = who
	return k.draft, k.note("read draft", auth.Origin{})
}

func (k *clerk) SaveDraft(_ context.Context, who kyc.Customer, in kyc.Change) (kyc.Draft, error) {
	k.filler, k.typed = who, in
	return k.draft, k.note("save draft", auth.Origin{})
}

func (k *clerk) Submit(_ context.Context, who kyc.Customer, in kyc.Request) (kyc.Progress, error) {
	k.filler, k.order = who, in
	return k.far, k.note("submit", auth.Origin{})
}

func (k *clerk) ReadProgress(_ context.Context, who kyc.Customer) (kyc.Progress, error) {
	k.filler = who
	return k.far, k.note("progress", auth.Origin{})
}

const ownerNo = "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f"

var draftBody = &wallet.KycDraftRequest{BaseRevision: "4", ApplicantType: "BUSINESS", SchemaVersion: 3, Fields: map[string]string{"fundsSource": "the wealth"},
	Owners: []*wallet.KycOwner{{OwnerId: ownerNo, Fields: map[string]string{"name": "the owner"}}}}

func TestWalletDraft(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	form := kyc.Form{Type: "BUSINESS", Fields: map[string]string{"fundsSource": "the wealth"}, Owners: []kyc.Owner{{ID: ownerNo, Fields: map[string]string{"name": "the owner"}}}}
	k.draft = kyc.Draft{ID: "P1", Revision: 5, Schema: 3, Form: form, SavedAt: walletNow,
		Papers: []kyc.Paper{{Document: kyc.Document{Slot: "ownerId", Owner: ownerNo}, ID: "A1", MediaType: "image/png", SHA256: "ab", Status: "CLEAN", Size: 7, SentAt: walletNow}}}
	want := &wallet.KycDraft{ApplicationId: "P1", Revision: "5", ApplicantType: "BUSINESS", SchemaVersion: 3, Fields: draftBody.Fields, Owners: draftBody.Owners, SavedAt: "2026-01-02T03:04:05.678Z",
		Attachments: []*wallet.KycAttachment{{AttachmentId: "A1", Slot: "ownerId", OwnerId: ownerNo, MediaType: "image/png", Size: 7, Sha256: "ab", ScanStatus: "CLEAN", UploadedAt: "2026-01-02T03:04:05.678Z"}}}
	for route, body := range map[string]proto.Message{readDraftRoute: nil, saveDraftRoute: draftBody} {
		k.filler = kyc.Customer{}
		got := c.call(route, body)
		var seen wallet.KycDraft
		if err := protojson.Unmarshal([]byte(got.body), &seen); err != nil || got.status != 200 || got.cookie != "" || !proto.Equal(&seen, want) || k.filler != (kyc.Customer{UID: "U1", Revision: 3, Verified: true}) {
			t.Error(route, got.status, err, k.filler)
		}
	}
	if !reflect.DeepEqual(k.typed, kyc.Change{Base: 4, Schema: 3, Form: form}) {
		t.Error("another draft arrived")
	}
	// A version from far beyond never turns into a small one.
	c.call(saveDraftRoute, &wallet.KycDraftRequest{BaseRevision: "0", SchemaVersion: 1<<32 - 1})
	if k.typed.Schema != 1<<31-1 || k.typed.Base != 0 {
		t.Error("wrong version", k.typed.Schema)
	}
	k.calls = nil
	c.expect("revision", c.call(saveDraftRoute, &wallet.KycDraftRequest{BaseRevision: "99999999999999999999"}), 400, "INVALID_REQUEST")
	k.scope = "RECOVERY"
	c.expect("recovery session", c.call(readDraftRoute, nil), 403, "FORBIDDEN")
	if k.scope = "FULL"; len(k.calls) != 0 {
		t.Error("asked for a request that nobody may make", k.calls)
	}
	// Whatever has to change is named, and only that.
	k.err = fmt.Errorf("wrapped: %w", kyc.Refusal{Code: kyc.Invalid, Fields: []string{"profile", "owners"}})
	c.expect("refused", c.call(saveDraftRoute, draftBody), 400, "INVALID_REQUEST profile,owners")
}

func TestWalletSubmit(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	body := &wallet.KycSubmitRequest{ClientSubmissionId: "S1", ApplicationId: "P1", Revision: "4"}
	answers := func(name string, want *wallet.KycProgress) {
		t.Helper()
		for route, in := range map[string]proto.Message{submitRoute: body, progressRoute: nil} {
			k.filler = kyc.Customer{}
			got := c.call(route, in)
			var seen wallet.KycProgress
			if err := protojson.Unmarshal([]byte(got.body), &seen); err != nil || got.status != 200 || !proto.Equal(&seen, want) || k.filler != (kyc.Customer{UID: "U1", Revision: 3, Verified: true}) {
				t.Error(name, route, got, err)
			}
		}
	}
	k.far = kyc.Progress{Standing: kyc.Standing{ID: "P1", Type: "BUSINESS", Status: "REJECTED_KYC_VENDOR", Reason: "Send it again.", Version: 2, SubmittedAt: walletNow, Again: true},
		Stages: []kyc.Stage{{Name: "INTERNAL", Status: "APPROVED", DecidedAt: walletNow}, {Name: "PROVISIONING", Status: "WAITING"}}}
	at := "2026-01-02T03:04:05.678Z"
	answers("rejected", &wallet.KycProgress{ApplicationId: "P1", Version: 2, ApplicantType: "BUSINESS", Status: "REJECTED_KYC_VENDOR", RejectionReason: new("Send it again."), SubmittedAt: &at, CanResubmit: true,
		Stages: []*wallet.KycStage{{Stage: "INTERNAL", Status: "APPROVED", DecidedAt: &at}, {Stage: "PROVISIONING", Status: "WAITING"}}})
	if k.order != (kyc.Request{Key: "S1", ID: "P1", Revision: 4}) {
		t.Error("another request arrived", k.order)
	}
	// Nothing is invented for a customer who has not submitted yet.
	k.far = kyc.Progress{Standing: kyc.Standing{Status: "UNSUBMITTED"}, Banking: true}
	answers("unsubmitted", &wallet.KycProgress{Status: "UNSUBMITTED", BankingOpen: true})

	k.calls = nil
	c.expect("revision", c.call(submitRoute, &wallet.KycSubmitRequest{Revision: "99999999999999999999"}), 400, "INVALID_REQUEST")
	k.scope = "RECOVERY"
	c.expect("recovery session", c.call(submitRoute, body), 403, "FORBIDDEN")
	c.expect("recovery session reads", c.call(progressRoute, nil), 403, "FORBIDDEN")
	if k.scope = "FULL"; len(k.calls) != 0 {
		t.Error("asked for a request that nobody may make", k.calls)
	}
	k.err = kyc.Refusal{Code: kyc.Pending, Fields: []string{"attachments.passport"}}
	c.expect("refused", c.call(submitRoute, body), 503, "ATTACHMENT_PENDING attachments.passport")
	c.expect("refused read", c.call(progressRoute, nil), 503, "ATTACHMENT_PENDING attachments.passport")
}
