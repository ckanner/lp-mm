package deposits

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	ownUnmatched      = "OWN_PLACE_UNMATCHED" // On hold for nobody, and the place is ours.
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
	Final         *Confirmed // Why a contradicting report was final the last time, if it was.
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

// The table takes 64 KiB of evidence. A line that cannot be stored as it is keeps the
// start of every value, and one that nobody could read the start of itself.
const longestValue, longestLine = 600, 60000

// clip leaves the rest to a digest, so that two lines that differ there only are still two.
func clip(s string, most int) string {
	if len(s) <= most {
		return s
	}
	return fmt.Sprintf("%s... %d bytes %x", s[:most], len(s), sha256.Sum256([]byte(s)))
}

// evidence of a case. The risk belongs to the cases about the risk only, and the rest
// to a line that says something impossible or an answer to another question.
func evidence(kind, provider string, t ports.Transfer, asked ports.TransferID) ports.Secret {
	short := func(s string) string { return s }
	if !t.Valid() {
		short = func(s string) string { return clip(s, longestValue) }
	}
	out := report{Provider: provider, Env: short(t.ID.Env), Account: short(t.ID.ProviderAccount), Tx: short(ports.TransactionID(t.ID.Network, t.ID.ExternalTxID)), Line: t.ID.LineIndex,
		Content: make(map[string]string)}
	for name, value := range inbox.Transfer(provider, t).Content {
		out.Content[name] = short(value.Reveal())
	}
	if kind == screeningDiffers || kind == badLine {
		out.Risk = short(string(t.Risk))
	}
	if kind == badLine {
		out.Status, out.At = short(string(t.Status)), t.At.String()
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

// lock is what whoever works on the case takes first: the lock of the movement, or that
// of the lines that nobody could read, see Refuse.
func (c Case) lock() string {
	if about, known := c.movement(); known {
		return about.Lock()
	}
	return c.Subject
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
	case fakeToken, badLine, mismatchedAnswer, secondSpelling, nativeToCustomer, unregisteredAsset, rebooked, ownUnmatched:
		return []string{recheck, dismiss}
	}
	return nil // Payments have rules of their own.
}

// Record is a movement as it is on the books, with its deposit.
type Record struct {
	ports.Transfer
	Deposit string // Empty if there is none.
	Status  Status
	Adopted bool // Another report has replaced it once already.
	Final   bool // The provider has called it final.
}

// Replacement is what an adopted report changes in a record. Was is what it was
// before, for the case.
type Replacement struct {
	ports.Redacted
	Amount     amount.Decimal  // Zero if it stays.
	Deducted   *amount.Decimal // Nil if it stays.
	Payer, Was ports.Secret    // Without a payer the known one stays.
}

// replacement compares the report with the record. It may replace the amount and the
// payer, and nothing else. On hold the amount is booked already, and what the customer
// can use is corrected by a reversal only. Money that no customer has a deposit for may
// also have been withheld in another amount.
func (c Case) replacement(known Record) (out Replacement, err error) {
	r, ok := c.report()
	if !ok || known.ID == (ports.TransferID{}) || known.Adopted || known.Deposit != "" && !slices.Contains([]Status{Observed, Confirming, KYTPending, Hold}, known.Status) {
		return out, ErrRefused
	}
	was := map[string]string{"amount": known.Amount.String(), "counterparty": known.Counterparty.Reveal()}
	changed := false
	for name, old := range inbox.Transfer(c.Provider, known.Transfer).Content {
		value := r.Content[name]
		switch {
		case value == "" || value == old.Reveal():
			continue
		case name == "amount" && known.Status != Hold:
			out.Amount, err = amount.Parse(value, 18)
		case name == "deducted" && known.Deposit == "":
			var less amount.Decimal
			less, err = amount.Parse(value, 18)
			out.Deducted, was[name] = &less, known.Deducted.String()
		case name == "counterparty":
			out.Payer = ports.NewSecret(value)
		default:
			return out, ErrRefused
		}
		if err != nil {
			return Replacement{}, ErrRefused
		}
		changed = true
	}
	if !changed {
		return out, ErrRefused
	}
	text, _ := json.Marshal(was) // Texts.
	out.Was = ports.NewSecret(string(text))
	return out, nil
}

// digest of everything that a decision was made on. It holds no personal data.
func digest(basis string) []byte {
	sum := sha256.Sum256([]byte(basis))
	return sum[:]
}
