package deposits

import (
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Kinds of cases. A person has to look at each of them.
const (
	transferDivergent = "TRANSFER_DIVERGENT"
	screeningDiffers  = "SCREENING_DIVERGENT"
	fakeToken         = "FAKE_TOKEN"
	badLine           = "BAD_LINE"
	mismatchedAnswer  = "MISMATCHED_ANSWER"
	secondSpelling    = "SECOND_SPELLING"
	nativeToCustomer  = "NATIVE_TO_CUSTOMER"
	unregisteredAsset = "UNREGISTERED_ASSET" // At a place of ours that has no pool for it.
	rebooked          = "REBOOKED"
)

// Account is where a provider keeps the money, as registered.
type Account struct{ Provider, Environment, Number string }

// Case is a report that a person has to look at. The evidence is encrypted, and tells
// one report from another: the same one belongs to the same case.
type Case struct {
	ports.Redacted
	Account
	Kind, Subject string
	Transfer      string // The movement on the books that it is about.
	Source        inbox.Source
	Evidence      ports.Secret
}

// report is what the evidence holds. It leaves out where and when a report came from
// and how far the money was, because all of that changes with every repetition.
type report struct {
	Provider string            `json:"provider"`
	Env      string            `json:"env"`
	Account  string            `json:"provider_account"`
	Tx       string            `json:"external_tx_id"`
	Line     uint32            `json:"line_index"`
	Content  map[string]string `json:"content"`
	Risk     string            `json:"risk,omitempty"`
	Status   string            `json:"status,omitempty"`
	At       string            `json:"at,omitempty"`
}

// evidence of a case. The risk belongs to the cases about the risk only, and the rest
// to a line that says something impossible.
func evidence(kind, provider string, t ports.Transfer) ports.Secret {
	out := report{Provider: provider, Env: t.ID.Env, Account: t.ID.ProviderAccount, Tx: ports.TransactionID(t.ID.Network, t.ID.ExternalTxID), Line: t.ID.LineIndex,
		Content: make(map[string]string)}
	for name, value := range inbox.Transfer(provider, t).Content {
		out.Content[name] = value.Reveal()
	}
	if kind == screeningDiffers || kind == badLine {
		out.Risk = string(t.Risk)
	}
	if kind == badLine {
		out.Status, out.At = string(t.Status), t.At.String()
	}
	text, _ := json.Marshal(out) // Texts and a number.
	return ports.NewSecret(string(text))
}
