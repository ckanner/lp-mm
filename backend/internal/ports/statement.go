package ports

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// TransferID is the identity of one external movement of funds. A webhook and
// a statement line about the same movement carry the same six parts, and one
// chain transaction may contain several lines.
type TransferID struct {
	Env, ProviderAccount, Asset, Network, ExternalTxID string
	LineIndex                                          uint32
}

func (id TransferID) Valid() bool {
	return !slices.Contains([]string{id.Env, id.ProviderAccount, id.Asset, id.Network, id.ExternalTxID}, "")
}

// Key is a fixed-length form. The parts are length-prefixed, so moving a
// character from one part to its neighbour gives another key.
func (id TransferID) Key() string {
	h := sha256.New()
	for _, part := range []string{id.Env, id.ProviderAccount, id.Asset, id.Network, id.ExternalTxID} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	_, _ = fmt.Fprintf(h, "#%d", id.LineIndex)
	return hex.EncodeToString(h.Sum(nil))
}

type TransferKind string

const (
	Deposit      TransferKind = "DEPOSIT"
	Payout       TransferKind = "PAYOUT"
	PayoutReturn TransferKind = "PAYOUT_RETURN" // The bank sent a completed payout back.
	ChannelCost  TransferKind = "CHANNEL_COST"  // A wire fee, or gas in the native asset.
)

type TransferStatus string

const (
	Confirming TransferStatus = "CONFIRMING"
	Booked     TransferStatus = "BOOKED"
)

// Risk is empty until the provider has screened the transfer. An empty value
// must never be read as clear.
type Risk string

const (
	Unscreened Risk = ""
	RiskClear  Risk = "CLEAR"
	RiskHigh   Risk = "HIGH"
)

type Transfer struct {
	ID     TransferID
	Kind   TransferKind
	Status TransferStatus
	// Amount moved on the provider account. Deducted was withheld on the way,
	// so a returned payout of 998 may show 980 and 18.
	Amount, Deducted amount.Decimal
	// PayoutID links a payout, its costs and its return.
	PayoutID string
	// Counterparty is the name on a wire or the sending address on a chain.
	Counterparty string
	// Destination is the virtual account reference or the deposit address.
	Destination string
	// Contract identifies the token on a chain. The caller compares it with
	// its own whitelist: the asset label alone can be forged.
	Contract string
	Risk     Risk
	At       time.Time
}

func (t Transfer) Valid() bool {
	return t.ID.Valid() && Money{t.ID.Asset, t.Amount}.Valid() && t.Amount.Sign() > 0 && Money{t.ID.Asset, t.Deducted}.Valid() &&
		slices.Contains([]TransferKind{Deposit, Payout, PayoutReturn, ChannelCost}, t.Kind) &&
		(t.Status == Confirming || t.Status == Booked) &&
		slices.Contains([]Risk{Unscreened, RiskClear, RiskHigh}, t.Risk) && !t.At.IsZero()
}

// Balance is one account, asset, network and vault. Posted already contains
// Frozen and InTransit. Adding them again would count the same funds twice.
type Balance struct {
	ProviderAccount, Asset, Network, Vault string
	Posted, Frozen, InTransit              amount.Decimal
}

// Cursor is opaque. An empty cursor starts at the oldest line.
type Cursor string

// StatementPage belongs to one cut: its balances and every page reached while
// More is true describe the same instant. Continue from Next later to read
// what was booked after the cut.
type StatementPage struct {
	Balances  []Balance
	Transfers []Transfer
	Next      Cursor
	More      bool
	AsOf      time.Time
}
