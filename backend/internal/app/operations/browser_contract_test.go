package operations

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

// Round-trip the exact same examples read by the TypeScript decoder. Go's
// decoder alone accepts missing zero values and aliases. Comparing the JSON
// projection catches those changes, including omitted versus null versus [].
func TestOperationsBrowserContract(t *testing.T) {
	raw, err := os.ReadFile("../../../../web/test/fixtures/operations.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples map[string]json.RawMessage
	if err = json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	extra, err := os.ReadFile("../../../../web/test/fixtures/operations-new.json")
	if err != nil || json.Unmarshal(extra, &examples) != nil {
		t.Fatal("system fixtures")
	}
	for _, name := range []string{"registry", "registry-commands", "board-commands", "policyboard", "rule-details", "finance-commands", "books", "journal-links", "reconboard"} {
		raw, e := os.ReadFile("../../../../web/test/fixtures/" + name + ".json")
		if e != nil || json.Unmarshal(raw, &examples) != nil {
			t.Fatal(name)
		}
	}
	var setup map[string]json.RawMessage
	setupRaw, err := os.ReadFile("../../../../web/test/fixtures/pair-setup.json")
	if err != nil || json.Unmarshal(setupRaw, &setup) != nil {
		t.Fatal("setup fixtures")
	}
	for k, v := range setup {
		examples["setup."+k] = v
	}
	var history map[string]json.RawMessage
	historyRaw, err := os.ReadFile("../../../../web/test/fixtures/rule-history.json")
	if err != nil || json.Unmarshal(historyRaw, &history) != nil || len(history) != 4 {
		t.Fatal("rule history fixtures")
	}
	for k, body := range history {
		examples["record."+k] = body
	}
	var customers map[string]json.RawMessage
	customersRaw, err := os.ReadFile("../../../../web/test/fixtures/wallet-review.json")
	if err != nil || json.Unmarshal(customersRaw, &customers) != nil {
		t.Fatal("wallet fixtures")
	}
	for k, body := range customers {
		examples["wallet."+k] = body
	}
	var policies map[string]json.RawMessage
	policiesRaw, err := os.ReadFile("../../../../web/test/fixtures/wallet-policy.json")
	if err != nil || json.Unmarshal(policiesRaw, &policies) != nil {
		t.Fatal("policy fixtures")
	}
	for k, body := range policies {
		examples["policy."+k] = body
	}
	check, err := os.ReadFile("../../../../web/test/fixtures/checkup.json")
	if err != nil {
		t.Fatal(err)
	}
	examples["checkup"] = check
	orphan, err := os.ReadFile("../../../../web/test/fixtures/missing-obligation.json")
	if err != nil {
		t.Fatal(err)
	}
	examples["missingObligation"] = orphan
	// The download hashes here are CSV comparison vectors, not HTTP envelopes.
	for _, k := range []string{"balancesExport", "settlementExport", "feesExport"} {
		delete(examples, k)
	}
	models := map[string]any{
		"wallet.customers":          &WalletCustomerPage{},
		"wallet.application":        &WalletApplication{},
		"wallet.suspended":          &WalletApplication{},
		"wallet.decision":           &WalletDecision{},
		"wallet.proposal":           &WalletDecision{},
		"wallet.consent":            &WalletDecision{},
		"wallet.approval":           &WalletDecision{},
		"wallet.decided":            &Receipt{},
		"wallet.proposed":           &Receipt{},
		"wallet.recoveries":         &WalletRecoveryPage{},
		"wallet.recovery":           &WalletRecovery{},
		"wallet.released":           &WalletRecovery{},
		"wallet.agreement":          &RecoveryDecision{},
		"wallet.refusal":            &RecoveryDecision{},
		"wallet.agreed":             &Receipt{},
		"wallet.expired":            &Receipt{},
		"policy.policies":           &WalletPolicyPage{},
		"policy.proposals":          &WalletProposalPage{},
		"policy.policyProposal":     &PolicyProposal{},
		"policy.policyDecision":     &PolicyDecision{},
		"policy.policyStop":         &PolicyStop{},
		"policy.proposed":           &Receipt{},
		"policy.published":          &Receipt{},
		"policy.stopped":            &Receipt{},
		"wallet.fieldView":          &FieldView{},
		"wallet.fieldLook":          &FieldLook{},
		"wallet.fieldAgain":         &FieldLook{},
		"wallet.paperView":          &PaperView{},
		"wallet.proofView":          &PaperView{},
		"wallet.paperAgain":         &Receipt{},
		"setup.change":              &board.Change{},
		"setup.receipt":             &Receipt{},
		"setup.page":                &board.Page{Items: &[]board.Rule{}},
		"setup.history":             &RuleHistory{},
		"record.SCHEDULE":           &RuleHistory{},
		"record.RATING":             &RuleHistory{},
		"record.QUOTE_TEMPLATE":     &RuleHistory{},
		"record.LEGACY_UNAVAILABLE": &RuleHistory{},
		"SCHEDULE":                  &board.Page{Items: &[]board.Rule{}},
		"RATING":                    &board.Page{Items: &[]board.Rule{}},
		"QUOTE_TEMPLATE":            &board.Page{Items: &[]board.Rule{}},
		"missingObligation":         &reconboard.Line{},
		"difference":                &reconboard.Page{},
		"full":                      &reconboard.Page{},
		"matchedZero":               &reconboard.Page{},
		"missing":                   &reconboard.Page{},
		"unmapped":                  &reconboard.Page{},
		"reopened":                  &reconboard.Page{},
		"verified":                  &reconboard.Page{},
		"journals":                  &books.JournalPage{},
		"journal":                   &books.Journal{},
		"cashJournal":               &books.Journal{},
		"first":                     &books.Journal{},
		"last":                      &books.Journal{},
		"balances":                  &books.BalancePage{},
		"settlementPartial":         &books.BalancePage{},
		"settlement":                &books.BalancePage{},
		"fees":                      &books.BalancePage{},
		"balanceExport":             &BalanceExport{},
		"bankEntry":                 &reconboard.BankEntry{},
		"verification":              &reconboard.Verification{},
		"active-pairs":              &board.Page{Items: &[]board.Pair{}}, "rules": &board.Page{Items: &[]board.Rule{}}, "venue-status": &board.Page{Items: &[]board.Venue{}},
		"checkup": &checkup.Report{}, "ruleChange": &board.Change{}, "halt": &board.Halt{}, "restore": &board.Restore{}, "resume": &board.Resume{},
		"dictionaries": &registry.Page{Items: &[]registry.Dictionary{}}, "externals": &registry.Page{Items: &[]registry.External{}}, "accounts": &registry.Page{Items: &[]registry.Account{}}, "recipients": &registry.Page{Items: &[]registry.Recipient{}},
		"dictionaryChange": &registry.DictionaryChange{}, "accountChange": &registry.AccountChange{}, "externalChange": &registry.ExternalChange{}, "recipientChange": &registry.RecipientChange{}, "reveal": &registry.Reveal{},
		"context": &DeskContext{}, "staff": &StaffPage{}, "staffChange": &StaffChange{}, "staffChanged": &Receipt{}, "auditLog": &AuditLog{}, "tradeAudit": &AuditLog{}, "health": &HealthSnapshot{},
		"users": &CustomerPage{}, "userChange": &UserChange{}, "userChanged": &Receipt{}, "limitLowered": &Receipt{},
		"catalogue": &Catalogue{}, "audit": &Audit{}, "batches": &BatchPage{}, "batch": &Batch{},
		"cashPage": &CashPage{}, "capacity": &PartyCapacity{}, "obligation": &Obligation{},
		"risk": &Risk{}, "trace": &Trace{}, "reviewCase": &ReviewCase{},
		"change": &Change{}, "cashEvent": &CashEvent{}, "reversal": &Reversal{},
		"followup": &Followup{}, "review": &Review{}, "allocation": &Allocation{},
		"changed": &Receipt{}, "posted": &Receipt{}, "followed": &Receipt{},
		"reviewed": &Receipt{Current: &ReviewCase{}}, "allocated": &Receipt{Current: &Obligation{}},
		"endedCase": &ReviewCase{}, "hedgeResume": &HedgeResume{}, "resumed": &Receipt{Current: &ReviewCase{}},
		"issue": &struct {
			Failure
			RequestID string `json:"requestId"`
		}{},
	}
	if len(models) != len(examples) {
		t.Fatalf("DTO 数量 %d，样例 %d", len(models), len(examples))
	}
	for name, target := range models {
		t.Run(name, func(t *testing.T) {
			original := examples[name]
			decoder := json.NewDecoder(bytes.NewReader(original))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(target); err != nil {
				t.Fatal(err)
			}
			actual, err := json.Marshal(target)
			if err != nil {
				t.Fatal(err)
			}
			var before, after any
			if err := json.Unmarshal(original, &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(actual, &after); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Errorf("字段、类型或空值约定与浏览器不符，实际 %s", actual)
			}
		})
	}
}
