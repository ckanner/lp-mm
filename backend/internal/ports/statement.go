package ports

import (
	"crypto/sha256"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Simulated is the Env of everything a local simulator creates.
const Simulated = "SIMULATED"

// The real chains number a transaction in one of these forms. The simulator has
// numbers of its own, which no chain would accept.
var transactions = map[string]*regexp.Regexp{
	"ERC20": regexp.MustCompile(`^0x[0-9a-f]{64}$`),
	"TRC20": regexp.MustCompile(`^[0-9a-f]{64}$`),
	"SOL":   regexp.MustCompile(`^[1-9A-HJ-NP-Za-km-z]{64,88}$`),
}

// What the tables hold. An adapter refuses everything else, so that one odd line never
// keeps those after it waiting. A bank puts spaces and other signs into its numbers.
var (
	named     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
	numbered  = regexp.MustCompile(`^[!-~]([ -~]{0,254}[!-~])?$`)
	contracts = regexp.MustCompile(`^[A-Za-z0-9]{0,64}$`)
)

// longest is how many bytes the name of a payer may have.
const longest = 4000

// coins of the chains themselves.
var coins = map[string]string{"ERC20": "ETH", "TRC20": "TRX", "SOL": "SOL"}

// TransactionID gives a transaction number its one spelling. ERC20 and TRC20
// numbers are hexadecimal and providers differ in the letter case, which means
// nothing. On SOL the case is part of the number.
func TransactionID(network, id string) string {
	if network == "ERC20" || network == "TRC20" {
		return strings.ToLower(id)
	}
	return id
}

// TransferID is the identity of one external movement of funds. A webhook and
// a statement line about the same movement carry the same six parts, and one
// chain transaction may contain several lines.
type TransferID struct {
	Env, ProviderAccount, Asset, Network, ExternalTxID string
	LineIndex                                          uint32
}

// Lock is the name that everybody takes first who works on this movement for one
// entity. Two spellings of the rail of one wire share it, although they are two
// identities: whoever comes second finds the first one.
func (id TransferID) Lock() string {
	if id.Asset == "USD" {
		id.Network = ""
	}
	return "transfer/" + id.Key()
}

// Valid is where an adapter refuses a number that the chain cannot have issued, and
// whatever cannot be stored.
func (id TransferID) Valid() bool {
	form := transactions[id.Network]
	return !slices.ContainsFunc([]string{id.Env, id.ProviderAccount, id.Asset, id.Network}, func(s string) bool { return !named.MatchString(s) }) &&
		numbered.MatchString(id.ExternalTxID) && id.LineIndex <= math.MaxInt32 &&
		(id.Env == Simulated || form == nil || form.MatchString(TransactionID(id.Network, id.ExternalTxID)))
}

// Key is a fixed-length form. Two spellings of one transaction share it.
func (id TransferID) Key() string {
	return Digest(sha256.Sum256([]byte(Canonical(id.Env, id.ProviderAccount, id.Asset, id.Network, TransactionID(id.Network, id.ExternalTxID), fmt.Sprint(id.LineIndex)).Reveal()))).String()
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
	Counterparty Secret
	// Destination is the virtual account reference or the deposit address, as it
	// was handed out. A chain may name another account that belongs to it, such as
	// the token account on SOL. Only the adapter can translate that.
	Destination string
	// Contract identifies the token on a chain. The caller compares it with
	// its own whitelist: the asset label alone can be forged. The coin of the
	// chain itself has none.
	Contract string
	Risk     Risk
	// Confirmations is what the chain has added on top. It may fall again before
	// the transfer is final. A wire has none.
	Confirmations uint32
	At            time.Time
}

// moves says whether the asset exists on that network. A deposit may carry the label of
// another coin of a chain: that is a forged token, and not a line without a meaning.
func (t Transfer) moves() bool {
	if t.ID.Asset == "USD" {
		return t.ID.Network == "USD_ABA" || t.ID.Network == "USD_SWIFT"
	}
	coin := coins[t.ID.Network]
	return coin != "" && (t.Kind == Deposit || t.ID.Asset == "USDT" || t.ID.Asset == coin)
}

func (t Transfer) Valid() bool {
	return t.ID.Valid() && t.moves() && !slices.ContainsFunc([]string{t.PayoutID, t.Destination}, func(s string) bool { return s != "" && !named.MatchString(s) }) &&
		contracts.MatchString(t.Contract) && len(t.Counterparty.Reveal()) <= longest && utf8.ValidString(t.Counterparty.Reveal()) && Money{t.ID.Asset, t.Amount}.Valid() && t.Amount.Sign() > 0 && Money{t.ID.Asset, t.Deducted}.Valid() &&
		slices.Contains([]TransferKind{Deposit, Payout, PayoutReturn, ChannelCost}, t.Kind) &&
		(t.Status == Confirming || t.Status == Booked) &&
		slices.Contains([]Risk{Unscreened, RiskClear, RiskHigh}, t.Risk) && !t.At.IsZero() && dated(t.At)
}

// dated is a time that the tables and JSON can hold. No such year is real.
func dated(at time.Time) bool { year := at.UTC().Year(); return year > 0 && year < 10000 }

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
