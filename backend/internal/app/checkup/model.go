// Package checkup evaluates a single, sanitized configuration snapshot.
// An inspection is read-only and never authorizes a switch or payment.
package checkup

import (
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"time"
)

var (
	ErrInvalid      = errors.New("invalid configuration snapshot")
	ErrNotCandidate = errors.New("not a configured, disabled fiat")
)

type Profile struct {
	Buffers    map[string]string `json:"buffers"`
	Venues     []Venue           `json:"venues"`
	Routes     []Source          `json:"routes"`
	Limits     []Limit           `json:"limits"`
	AnchorRate string            `json:"anchorRate"`
	DepegLower string            `json:"depegLower"`
	DepegUpper string            `json:"depegUpper"`
}
type Venue struct {
	Venue   string `json:"venue"`
	Enabled bool   `json:"enabled"`
	FeeRate string `json:"feeRate"`
}
type Source struct {
	Venue      string `json:"venue"`
	Instrument string `json:"instrument"`
	Enabled    bool   `json:"enabled"`
	Available  bool   `json:"available"`
	SpecAt     string `json:"specAt"`
	FeeRate    string `json:"feeRate,omitempty"`
}
type Limit struct {
	Instrument string `json:"instrument"`
	Enabled    bool   `json:"enabled"`
	LongBand   string `json:"longBand"`
	ShortBand  string `json:"shortBand"`
	LongLimit  string `json:"longLimit"`
	ShortLimit string `json:"shortLimit"`
}

// AnchorTerms is the small subset of the signed runtime used by guardQuote.
// It can differ from the current directory and legacy diagnostic projections.
type AnchorTerms struct {
	Rate, Lower, Upper string
	BankCurrencies     []string
}

type Snapshot struct {
	// Only the identity of a route that fails book decoding is retained.
	// Include it in the revision so a recovery cannot reuse an old cursor.
	InvalidBooks             BookFailures `json:",omitempty"`
	Single, Currency         string
	RegistryRevision         int64
	Entity, SettingsRevision string
	Profile                  Profile
	ApprovedAnchor           AnchorTerms
	Customers                []Customer
	Products                 []Product
	Policies                 []Policy
	Externals                []External
	Fiats                    []Fiat
}
type Customer struct {
	Party, Limit string
	Revision     int64
	Recipient    bool
}
type Product struct {
	Party, Pair, Spot, FX, Settlement, Rate, Lower, Upper string
	Revision                                              int64
	Enabled, PermitAnchor                                 bool
}
type Policy struct {
	MissingAccounts                          bool
	Tiers                                    []orders.Tier
	Valuation                                capacity.Valuation
	Party, Subject, Pair, PairBPS, GlobalBPS string
	Revision                                 int64
	CustomerBPS                              map[string]string
	Routes                                   []Route
}
type Route struct {
	Venue, Pair, Account, Inventory string
	Disabled                        bool
}

// Trading checks a spot inventory registration before loading the book.
// Broker limits are read after decoding. Keep the distinction per product.
type BookFailure struct {
	Route Route
	Stock bool
}
type BookFailures []BookFailure

func (invalid BookFailures) Rejects(r Route, spot bool) bool {
	for _, f := range invalid {
		if f.Route == r && (!spot || f.Stock) {
			return true
		}
	}
	return false
}

type External struct {
	ID, Kind, Provider, Alias string
	Enabled                   bool
	Revision                  int64
	Accounts                  []Binding
}
type Binding struct {
	Role, Category, Owner, Subaccount, Currency, Key string
	Active                                           bool
	Revision                                         int64
}
type Fiat struct {
	Currency string
	Revision int64
	Enabled  bool
}

type Location struct {
	Section    string `json:"section"`
	ResourceID string `json:"resourceId"`
	Party      string `json:"party,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Pair       string `json:"pair,omitempty"`
	Venue      string `json:"venue,omitempty"`
	Instrument string `json:"instrument,omitempty"`
	Currency   string `json:"currency,omitempty"`
}
type Finding struct {
	ID          string `json:"id"`
	Severity    string `json:"severity"`
	Code        string `json:"code"`
	Description string `json:"description"`
	Revision    string `json:"revision"`
	AsOf        string `json:"asOf"`
	Location
}
type Step struct {
	Section string `json:"section"`
	Label   string `json:"label"`
}
type Guide struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Steps []Step `json:"steps"`
}
type Report struct {
	SimulatedCurrency string    `json:"simulatedCurrency"`
	Candidates        []string  `json:"candidates"`
	Revision          string    `json:"revision"`
	SettingsRevision  string    `json:"settingsRevision"`
	AsOf              string    `json:"asOf"`
	Complete          bool      `json:"complete"`
	Red               int       `json:"red"`
	Yellow            int       `json:"yellow"`
	Items             []Finding `json:"items"`
	NextCursor        string    `json:"nextCursor"`
	Guides            []Guide   `json:"guides"`
}

// Input time is kept outside the versioned snapshot so a refresh that only
// advances the clock retains the same configuration fingerprint.
type Input struct {
	Snapshot
	// Prices is the observed dollar price per base asset at the cut. It moves
	// with the market, so it is not part of the configuration either.
	Prices            map[string]amount.Decimal
	AsOf              time.Time
	SimulatedCurrency string
}

func (s Snapshot) revision() string { return fingerprint(s) }
