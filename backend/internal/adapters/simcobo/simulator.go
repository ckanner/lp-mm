// Package simcobo is a scripted, in-memory chain custodian. It has no network
// access, creates no usable key and is never a fallback for a missing provider.
package simcobo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

const (
	Provider = "simcobo"
	Account  = "simcobo-vault"
	Hot      = "HOT"
)

// Operation names for FailNext and Calls.
const (
	OpAddress   = "address"
	OpQuery     = simkit.OpQuery
	OpPayout    = simkit.OpPayout
	OpStatement = simkit.OpStatement
	OpTransfer  = simkit.OpTransfer
)

type chain struct{ gas, contract string }

// The published USDT contracts, so that a caller can test its whitelist.
var chains = map[string]chain{
	"ERC20": {"ETH", "0xdAC17F958D2ee523a2206206994597C13D831ec7"},
	"TRC20": {"TRX", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"},
	"SOL":   {"SOL", "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB"},
}

// Stock is the opening hot vault of one network: the token and its gas.
type Stock struct{ Token, Gas amount.Decimal }

type Config struct {
	Now      func() time.Time
	Next     func(kind string) string
	Keys     []ports.WebhookKey
	PageSize int
	Opening  map[string]Stock // By network. A missing network starts empty.
}

type place struct{ customer, network string }

type Simulator struct {
	*simkit.Treasury
	requests  map[string]custody.AddressRequest
	addresses map[place]custody.DepositAddress
	networks  map[string]string // By address.
}

func token(network string) simkit.Pool {
	return simkit.Pool{Asset: "USDT", Network: network, Vault: Hot}
}
func gas(network string) simkit.Pool {
	return simkit.Pool{Asset: chains[network].gas, Network: network, Vault: Hot}
}

func New(cfg Config) (*Simulator, error) {
	core, err := simkit.NewCore(cfg.Now, cfg.Next)
	if err != nil {
		return nil, err
	}
	hooks, err := simkit.NewHooks(core, Provider, cfg.Keys...)
	if err != nil {
		return nil, err
	}
	var opening []simkit.Opening
	for _, n := range custody.Networks() {
		opening = append(opening, simkit.Opening{Pool: token(n), Posted: cfg.Opening[n].Token}, simkit.Opening{Pool: gas(n), Posted: cfg.Opening[n].Gas})
	}
	funds, err := simkit.NewTreasury(hooks, Account, cfg.PageSize, opening...)
	if err != nil {
		return nil, err
	}
	return &Simulator{Treasury: funds, requests: make(map[string]custody.AddressRequest),
		addresses: make(map[place]custody.DepositAddress), networks: make(map[string]string)}, nil
}

// AllocateDepositAddress keeps one address per customer and network. Networks
// are independent, so one can fail while the others succeed.
func (s *Simulator) AllocateDepositAddress(ctx context.Context, in custody.AddressRequest) (custody.DepositAddress, error) {
	if !in.Valid() {
		return custody.DepositAddress{}, ports.ErrInvalid
	}
	var out custody.DepositAddress
	err := s.Call(ctx, OpAddress, func() error {
		if old, used := s.requests[in.RequestID]; used && old != in {
			return ports.ErrConflict
		}
		s.requests[in.RequestID] = in
		at := place{in.CustomerRef, in.Network}
		got, found := s.addresses[at]
		if !found {
			label := sha256.Sum256([]byte(s.NextID("addr")))
			got = custody.DepositAddress{CustomerRef: in.CustomerRef, Asset: in.Asset, Network: in.Network, Address: forge(in.Network, label[:20]), At: s.Now()}
			s.addresses[at], s.networks[got.Address] = got, in.Network
		}
		got.RequestID = in.RequestID
		out = got
		return nil
	})
	if err != nil {
		return custody.DepositAddress{}, err
	}
	return out, nil
}

// marker starts every simulated address. The letter I is outside Base58 and an
// Ethereum address starts with 0x, so no network accepts one, and nobody who
// copies it into a real wallet can lose funds.
const marker = "SIM"

// ValidAddress recognizes an address this simulator hands out. It is the only
// check that accepts one: address.ValidWallet and payouts keep to real formats.
func ValidAddress(network, address string) bool {
	raw, err := hex.DecodeString(strings.TrimPrefix(address, marker+network))
	return chains[network] != (chain{}) && err == nil && len(raw) == 20 && address == forge(network, raw)
}

// alias marks another account of the same owner, such as the token account on SOL.
const alias = "account-of:"

// Alias is how a chain may name the receiver of a transfer to this address. No line
// and no event repeats it: every reader compares with the address that was given out.
func Alias(address string) string { return alias + address }

func forge(network string, raw []byte) string { return marker + network + hex.EncodeToString(raw) }

func (s *Simulator) InitiateCryptoPayout(ctx context.Context, in custody.CryptoPayoutRequest) (custody.PayoutObservation, error) {
	return s.Initiate(ctx, simkit.Intent{PayoutID: in.PayoutID, Network: in.Network, Counterparty: ports.NewSecret(in.Address), Target: in.Target(),
		Pool: token(in.Network), Cost: gas(in.Network), Amount: in.Amount.Value, Content: in, Malformed: !in.Valid()})
}

// Freeze sets the part of one token pool the custodian holds back.
func (s *Simulator) Freeze(network string, value amount.Decimal) error {
	return s.Treasury.Freeze(token(network), value)
}

// Coin is one incoming token transfer. An empty Contract means the published
// one. Set another to imitate a counterfeit token.
type Coin struct {
	Address, From, TxID, Contract string
	Line, Confirmations           uint32
	Amount                        amount.Decimal
	Risk                          ports.Risk
	Confirming                    bool
}

func (s *Simulator) Deliver(c Coin) (ports.TransferID, error) {
	var out ports.TransferID
	err := s.Script(func() (err error) {
		c.Address = strings.TrimPrefix(c.Address, alias)
		network := s.networks[c.Address]
		if c.Contract == "" {
			c.Contract = chains[network].contract
		}
		out, err = s.Receive(simkit.Arrival{Pool: token(network), Network: network, TxID: c.TxID, Line: c.Line, Counterparty: ports.NewSecret(c.From),
			Destination: c.Address, Contract: c.Contract, Amount: c.Amount, Risk: c.Risk, Confirming: c.Confirming, Confirmations: c.Confirmations})
		return err
	})
	return out, err
}

// Confirm books a transfer that was delivered as confirming.
func (s *Simulator) Confirm(id ports.TransferID) error {
	return s.Treasury.Confirm(id, token(id.Network))
}

func (s *Simulator) VerifyWebhook(p ports.SignedPayload) (custody.WebhookEvent, error) {
	f, err := s.Open(p)
	if err != nil {
		return custody.WebhookEvent{Delivery: f.Delivery}, err
	}
	out := custody.WebhookEvent{Delivery: f.Delivery, Kind: f.Kind}
	switch f.Kind {
	case ports.EventPayout:
		out.Payout, err = f.Payout()
	case ports.EventTransfer, ports.EventScreening:
		out.Transfer, err = f.Transfer()
		if (f.Kind == ports.EventScreening) == (out.Transfer.Risk == ports.Unscreened) {
			err = ports.ErrMalformed
		}
	default:
		err = ports.ErrMalformed
	}
	if err != nil {
		return custody.WebhookEvent{Delivery: f.Delivery}, err
	}
	return out, nil
}
