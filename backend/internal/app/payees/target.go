// Package payees keeps the payout targets of the wallet customers. A record is saved
// only for somebody who knows the fund password, has the authenticator and has read a
// letter that names this very target. Whether a bank account or an address belongs to
// anybody is not decided here: a person looks at the first payment.
package payees

import (
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	byABA   = "USD_ABA"
	bySWIFT = "USD_SWIFT"
)

var (
	errTarget = walletauth.Refusal{Code: "TARGET_INVALID"}
	ErrSaved  = walletauth.Refusal{Code: "BENEFICIARY_EXISTS"}
)

// Target is where a customer wants to be paid, as the customer has written it.
type Target struct {
	ports.Redacted
	Rail         string
	Holder, Bank string // Of a bank account only.
	Number       string // The account number or the address.
	Code         string // The routing number or the SWIFT code of the bank.
}

func (t Target) bank() bool { return t.Rail == byABA || t.Rail == bySWIFT }

// Currency is what the rail pays.
func (t Target) Currency() string {
	if t.bank() {
		return "USD"
	}
	return "USDT"
}

// shown ends with the characters that the customer has typed, in the same case: the
// page finds its record by them. A bank account shows four of them.
func (t Target) shown() string {
	if t.bank() {
		return "****" + t.last4()
	}
	return t.Number
}

func (t Target) last4() string { return t.Number[max(len(t.Number)-4, 0):] }

// Checks are what a target has to pass besides the contract.
type Checks struct {
	// Country knows the codes of ISO 3166.
	Country func(code string) bool
	// Contracts holds the USDT contract of each network that this installation pays
	// on. What is sent to the contract itself is lost.
	Contracts map[string]string
}

// pass says nothing about who owns the target. The codec has checked the shape.
func (c Checks) pass(t Target) error {
	switch t.Rail {
	case byABA:
		if !address.ABA(t.Code) {
			return errTarget
		}
	case bySWIFT:
		if len(t.Code) < 6 || !c.Country(t.Code[4:6]) {
			return errTarget
		}
	default:
		if !address.ValidWallet("USDT", t.Rail, t.Number) {
			return errTarget
		}
		contract := c.Contracts[t.Rail]
		if contract == "" {
			return walletauth.ErrUnavailable
		}
		if address.Spelling(t.Rail, t.Number) == address.Spelling(t.Rail, contract) {
			return errTarget
		}
	}
	return nil
}

// Valid tells whether these contracts can be told apart from customers.
func (c Checks) Valid() bool {
	for network, contract := range c.Contracts {
		if !address.ValidWallet("USDT", network, contract) {
			return false
		}
	}
	return c.Country != nil
}

// Content is what is stored under encryption. It repeats the two texts that the
// digests are made of, so that a change of the keys needs nothing else.
type Content struct {
	ports.Redacted
	Label       string
	Target      Target
	Full, Place ports.Secret
}

type sealed struct {
	Label  string `json:"label"`
	Rail   string `json:"rail"`
	Holder string `json:"holder,omitempty"`
	Bank   string `json:"bank,omitempty"`
	Number string `json:"number"`
	Code   string `json:"code,omitempty"`
	Full   string `json:"full"`
	Place  string `json:"place"`
}

func (c Content) Bytes() []byte {
	t := c.Target
	out, _ := json.Marshal(sealed{c.Label, t.Rail, t.Holder, t.Bank, t.Number, t.Code, c.Full.Reveal(), c.Place.Reveal()}) // Texts only.
	return out
}

func ReadContent(raw []byte) (Content, error) {
	var in sealed
	if err := json.Unmarshal(raw, &in); err != nil {
		return Content{}, walletauth.ErrUnavailable // The error could quote the customer.
	}
	return Content{Label: in.Label, Target: Target{Rail: in.Rail, Holder: in.Holder, Bank: in.Bank, Number: in.Number, Code: in.Code},
		Full: ports.NewSecret(in.Full), Place: ports.NewSecret(in.Place)}, nil
}
