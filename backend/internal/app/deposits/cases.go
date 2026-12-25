package deposits

import (
	"crypto/sha256"
	"encoding/json"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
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
	Final         *Confirmed // Why a contradicting report is final, if it is.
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
	// Asked is the movement that an answer about another one was meant for.
	Asked *ports.TransferID `json:"asked,omitempty"`
}

// evidence of a case. The risk belongs to the cases about the risk only, and the rest
// to a line that says something impossible or an answer to another question.
func evidence(kind, provider string, t ports.Transfer, asked ports.TransferID) ports.Secret {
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
	if kind == mismatchedAnswer {
		out.Asked = &asked
	}
	text, _ := json.Marshal(out) // Texts and a number.
	return ports.NewSecret(string(text))
}

// report opens the evidence. Without a movement it is a line as it came, and says
// nothing that anybody here can read.
func (c Case) report() (out report, ok bool) {
	return out, c.Transfer != "" && json.Unmarshal([]byte(c.Evidence.Reveal()), &out) == nil
}

// movement is the one that the case is about.
func (c Case) movement() (ports.TransferID, bool) {
	r, ok := c.report()
	if r.Asked != nil {
		return *r.Asked, ok
	}
	return ports.TransferID{Env: r.Env, ProviderAccount: r.Account, Asset: r.Content["asset"], Network: r.Content["network"], ExternalTxID: r.Tx, LineIndex: r.Line}, ok
}

// What two people can decide. RECHECK asks the provider once more, and only the
// answer to that counts.
const (
	keep        = "KEEP"
	adopt       = "ADOPT"
	confirmRisk = "CONFIRM_RISK"
	recheck     = "RECHECK"
	dismiss     = "DISMISS"
)

func (c Case) choices() []string {
	switch c.Kind {
	case transferDivergent:
		return []string{keep, adopt}
	case screeningDiffers:
		return []string{keep, confirmRisk}
	case fakeToken, badLine, mismatchedAnswer, secondSpelling, nativeToCustomer, unregisteredAsset, rebooked:
		return []string{recheck, dismiss}
	}
	return nil // Payments have rules of their own.
}

// Record is a deposit with its movement as they are on the books.
type Record struct {
	ports.Transfer
	Deposit string // Empty if there is none.
	Status  Status
	Adopted bool // Another report has replaced it once already.
}

// Replacement is what an adopted report changes in a record. Was is what it was
// before, for the case.
type Replacement struct {
	ports.Redacted
	Amount     amount.Decimal // Zero if it stays.
	Payer, Was ports.Secret   // Without a payer the known one stays.
}

// replacement compares the report with the record. It may replace the amount and the
// payer, and nothing else. On hold the amount is booked already, and what the customer
// can use is corrected by a reversal only.
func (c Case) replacement(known Record) (out Replacement, err error) {
	r, ok := c.report()
	if !ok || known.Deposit == "" || known.Adopted || !slices.Contains([]Status{Observed, Confirming, KYTPending, Hold}, known.Status) {
		return out, ErrRefused
	}
	changed := false
	for name, old := range inbox.Transfer(c.Provider, known.Transfer).Content {
		value := r.Content[name]
		switch {
		case value == "" || value == old.Reveal():
			continue
		case name == "amount" && known.Status != Hold:
			out.Amount, err = amount.Parse(value, 18)
		case name == "counterparty":
			out.Payer = ports.NewSecret(value)
		default:
			return out, ErrRefused
		}
		changed = true
	}
	if !changed || err != nil {
		return out, ErrRefused
	}
	was, _ := json.Marshal(map[string]string{"amount": known.Amount.String(), "counterparty": known.Counterparty.Reveal()}) // Texts.
	out.Was = ports.NewSecret(string(was))
	return out, nil
}

// digest of everything that a decision was made on. It holds no personal data.
func digest(basis string) []byte {
	sum := sha256.Sum256([]byte(basis))
	return sum[:]
}
