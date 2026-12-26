package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	issuer     = "issuer"
	symbol     = "BTC/USDT"
	enrollment = "local-importer"
	worker     = "executor-1" // The one execution node. It is stored with every stop and resume, and operations sees it.
)

func feed() market.Source { return market.Source{Venue: "alpha", Pair: symbol} }

// hedgeAccount is the account at that venue from which the institutions are
// hedged. A hedger for conversions needs an account of its own.
const hedgeAccount = "demo"

func tradingDesk() hedge.Scope {
	return hedge.Scope{Entity: issuer, Desk: risk.TradingDesk, Accounts: []hedge.Account{{Venue: feed().Venue, Name: hedgeAccount}}}
}

func fixed(literal string) amount.Decimal {
	// Only literals internal to this package. Invalid values fail subsequent
	// domain validation and cannot become an external rate.
	x, _ := amount.ParsePositive(literal, amount.MaxScale)
	return x
}

type localFacts interface {
	ClockUS(context.Context) (int64, error)
	venueFacts
	localReconFacts
	localReversalFacts
	VerifyMovement(context.Context, mv.Verification) (postgres.Result, error)
	CaptureRecon(context.Context, recon.Capture) (recon.Cut, error)
	RunRecon(context.Context, recon.Request) (recon.Report, error)
	PutIdentity(context.Context, id.Request, string, postgres.IdentityChange) (postgres.Result, error)
	ChangeExecution(context.Context, hedge.Command) (hedge.Control, error)
	OpenAccount(context.Context, postgres.Account) (postgres.Result, error)
	Post(context.Context, postgres.Journal) (postgres.Result, error)
	ObserveStock(context.Context, postgres.Stock, int64) (postgres.Result, error)
	OpenClient(context.Context, ops.Operator, postgres.ClientOpening) (postgres.ClientAccounts, error)
	PutBudget(context.Context, postgres.BudgetEdit, any) (postgres.Result, error)
	PutSource(context.Context, market.Source, market.Policy, int64, string) (postgres.Result, error)
	PutInstrument(context.Context, catalog.Key, catalog.Product, int64, string) (postgres.Result, error)
	PutTradingPolicy(context.Context, catalog.Key, string, orders.Policy, int64, string) (postgres.Result, error)
	ApplyRegistry(context.Context, ops.Operator, registry.Prepared) (registry.Result, error)
	ApprovePolicyBoard(context.Context, board.Approval) (postgres.Result, error)
	ApprovePolicyChoices(context.Context, postgres.PolicyChoices) (postgres.Result, error)
	CaptureBoardResume(context.Context, string, int64) (board.ResumeCut, error)
	ApproveBoardResume(context.Context, board.ResumeProof) (postgres.Result, error)
}

type demoUser struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Secret   string `json:"totpSha256Base32"`
}
type localScenario struct {
	simulatedInput
	sizes      deskSizes
	dollars    bool // the venue has a USDT/USD market
	opening    []postgres.Stock
	client     postgres.ClientAccounts
	auth       *password.Vault
	protector  *registry.Protector
	writer     string
	approval   board.Approval
	identities []postgres.IdentityChange
	directory  []registry.Prepared
}

func secret() []byte {
	raw := make([]byte, 32)
	rand.Read(raw)
	return raw
}

func profiles() []id.Profile {
	customer := id.Account{ID: "client", Name: "演示客户"}
	all := []id.Account{customer, {ID: "internal", Name: "演示内部账户", Internal: true}}
	read := []string{"OPS_CONTEXT", "CONFIG_READ", "HEALTH_READ", "RISK_READ", "STAFF_READ", "AUDIT_READ", "REGISTRY_READ", "BENEFICIARY_READ",
		"CASH_READ", "RECON_READ", "SETTLEMENT_READ", "EXTERNAL_READ", "CHECKS_READ", "BALANCE_READ", "JOURNAL_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}
	return []id.Profile{
		{Organization: issuer, Principal: "buyer", Role: id.Customer, Account: customer.ID, Accounts: []id.Account{customer}},
		{Organization: issuer, Principal: "viewer", Role: id.CustomerReader, Account: customer.ID, Accounts: []id.Account{customer}},
		{Organization: issuer, Principal: "dealer", Role: id.Trader, Accounts: all, Grants: []string{"RISK_READ"}},
		{Organization: issuer, Principal: "observer", Role: id.OpsReader, Grants: read},
		{Organization: issuer, Principal: "finance", Role: id.Operator, TradingLead: true, Accounts: all,
			Grants: append(read, "HEALTH_DETAIL", "RULE_MANAGE", "BALANCE_EXPORT", ops.ResourceID(issuer, "GLOBAL_BPS", "client", "client", symbol))},
	}
}

func newScenario(at time.Time, venue string, authKey, bankKey []byte, extra ...registry.Command) (*localScenario, error) {
	defer clear(authKey)
	defer clear(bankKey)
	auth, err := password.New(authKey, 4)
	if err != nil {
		return nil, err
	}
	protector, err := registry.NewProtector("local", bankKey)
	if err != nil {
		return nil, err
	}
	x := &localScenario{auth: auth, protector: protector, writer: rand.Text(), approval: localApproval(at), opening: balances(), sizes: demoSizes}
	return x, x.prepare(append(localDirectory(venue), extra...))
}

// walletStaff has the logins of the people who look after the wallet customers.
// It stands beside users.json, which names one person for each role.
const walletStaff = "wallet-staff.json"

// staffProfiles are two people who review applications, because some of that
// takes two, and one who only sees the list. Two more decide about the policies of
// withdrawals, one can only stop them, and one only reads. All of them are made up.
func staffProfiles() []id.Profile {
	person := func(name string, role id.Role, grant string) id.Profile {
		return id.Profile{Organization: issuer, Principal: name, Role: role, Grants: []string{"OPS_CONTEXT", "HEALTH_READ", "BALANCE_READ", grant}}
	}
	return []id.Profile{person("compliance-a", id.Operator, id.WalletCompliance), person("compliance-b", id.Operator, id.WalletCompliance), person("wallet-viewer", id.OpsReader, id.WalletCustomers),
		person("policy-a", id.Operator, id.WalletPolicies), person("policy-b", id.Operator, id.WalletPolicies), person("wallet-duty", id.Operator, id.WalletStops), person("payout-viewer", id.OpsReader, id.WalletPayoutsRead)}
}

// Argon2 and enrollment run before a database transaction is acquired.
// Generated passwords and OTP material go only to the protected handoff file.
func (x *localScenario) enroll(root string, accounts []id.Profile) error {
	return x.enrollAs(filepath.Join(root, "users.json"), accounts, func(p id.Profile) string { return string(p.Role) })
}

func (x *localScenario) enrollStaff(root string) error {
	return x.enrollAs(filepath.Join(root, walletStaff), staffProfiles(), func(p id.Profile) string { return p.Principal })
}

func (x *localScenario) enrollAs(path string, accounts []id.Profile, name func(id.Profile) string) error {
	users := map[string]demoUser{}
	for _, p := range accounts {
		pass, seed := rand.Text(), secret()
		c, err := x.auth.Enroll(p.Organization, p.Principal, pass, seed)
		encoded := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seed)
		clear(seed)
		if err != nil {
			return err
		}
		x.identities = append(x.identities, postgres.IdentityChange{Profile: p, Credential: c, Enabled: true})
		users[name(p)] = demoUser{p.Principal, pass, encoded}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	return errors.Join(encoder.Encode(users), file.Close())
}

func localDirectory(venue string) []registry.Command {
	edit := func(ref string) registry.Edit {
		return registry.Edit{OperationID: "create-" + ref, Action: "CREATE", ExpectedVersion: "0", Reason: "一次性本地演示", Proof: "demo-" + ref}
	}
	var commands []registry.Command
	for _, r := range [][2]string{{"ENTITY", issuer}, {"VENUE", "alpha"}, {"CURRENCY", "BTC"}, {"CURRENCY", "USDT"}, {"CURRENCY", "USD"}} {
		commands = append(commands, registry.DictionaryChange{Edit: edit(r[1]), Kind: r[0], Code: r[1], Name: r[1]})
	}
	return append(commands, registry.ExternalChange{Edit: edit("venue"), ID: "alpha-demo", Kind: "CEX", Name: venue, Provider: "alpha", AccountAlias: "demo", Assets: []string{"BTC", "USDT"}})
}
func (x *localScenario) prepare(commands []registry.Command) error {
	for _, cmd := range commands {
		p, err := registry.Prepare(issuer, x.writer, x.protector, cmd)
		if err != nil {
			return err
		}
		x.directory = append(x.directory, p)
	}
	return nil
}

// deskSizes bound one customer order and the house position. Every amount is a
// configured ceiling in USD or BTC, never a price or a balance.
type deskSizes struct {
	single, exposure, gross, loss string
	position                      string
	tiers                         [3]string
}

var demoSizes = deskSizes{single: "500000", exposure: "200000", gross: "300000", loss: "1000", position: "2", tiers: [3]string{"0.05", "0.1", "0.2"}}

// The testnet account sends at most one small order at a time, which its grant
// caps. The desk stays within what a few of those orders can hedge. 待甲方回签。
var testnetSizes = deskSizes{single: "500", exposure: "5000", gross: "10000", loss: "250", position: "0.05", tiers: [3]string{"0.0002", "0.0005", "0.001"}}

func (x *localScenario) resize(s deskSizes) {
	x.sizes = s
	l := &x.approval.Limits[0]
	l.LongLimit, l.ShortLimit, l.LongUSD, l.ShortUSD, l.MaxGrossUSD, l.MaxLossUSD = s.position, s.position, s.exposure, s.exposure, s.gross, s.loss
}

// A quantity tier is valued this far above the observed ask before it meets the
// single order limit. The signed approval carries it. 待甲方回签。
const tierBuffer = "500"

// The entire authority is ephemeral and deliberately has no remote venue or
// reusable credential. BG05 validates the binding like any other import.
func localApproval(at time.Time) board.Approval {
	return board.Approval{Entity: issuer, Proof: "local-demo-only", Verifier: enrollment, FromUS: at.Add(-time.Minute).UnixMicro(), UntilUS: at.Add(time.Hour).UnixMicro(),
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01", Marks: []board.Mark{{Pair: symbol, BufferBPS: tierBuffer}},
		Choices: map[string][]string{ops.ResourceID(issuer, "GLOBAL_BPS", "client", "client", symbol): {"10", "20"}},
		Limits: []board.Limit{{Instrument: symbol, LongBand: "0", ShortBand: "0", LongLimit: demoSizes.position, ShortLimit: demoSizes.position, LongUSD: demoSizes.exposure, ShortUSD: demoSizes.exposure,
			Minimum: "0.0001", MaxGrossUSD: demoSizes.gross, MaxLossUSD: demoSizes.loss, NormalTolerance: "0.01", ForcedTolerance: "0.02", MaxExcessMS: "10000", LongWaitMS: "0", ShortWaitMS: "0"}},
		Sources: []board.Source{{Venue: "alpha", Account: "demo", Inventory: "inventory", ExternalID: "alpha-demo", Instrument: symbol, SpecUS: at.UnixMicro(), Revision: 1,
			Enabled: "true", FeeRate: "0", FeeBasis: "QUOTE", TTLMS: "60000", Schedule: "normal",
			Schedules: map[string]market.Policy{"normal": {Enabled: true, TTL: time.Minute, Hours: catalog.Calendar{Always: true}, MaxLevels: 5}}}},
	}
}

func (x *localScenario) snapshot(session int64) desk.Inputs {
	from, until := time.UnixMicro(x.approval.FromUS).UTC(), time.UnixMicro(x.approval.UntilUS).UTC()
	c, _, _ := x.approval.Limits[0].Control(issuer, 1)
	// Only the harness carries a book of its own. In every other build these
	// prices are empty, which refuses a quote until a real book replaces them.
	book := localBook(session, 1, from)
	mark, _ := orders.BookMark(book)
	return desk.Inputs{
		Live:         map[market.Source]int64{feed(): session},
		Observations: map[string]catalog.Observation{"USDT": {Entity: issuer, Asset: "USDT", Source: "observed", At: from, Until: until, InventoryKnown: true, Inventory: balances()[1].Available, Price: book.Peg.Bid, High: book.Peg.Ask, Origin: book.Peg.Sources, Version: 1}},
		Controls:     map[string]orders.Control{symbol: {At: from, Until: until, USDPerBase: mark, USDPerQuote: book.Peg.Ask, Config: c}},
	}
}

// hedgeInput prices one hedge decision. The base, the loss and the portfolio
// all use the same book. Without a USDT/USD range that is still live there is
// no decision. A book outlives its range, so the range needs its own check, and
// the decision repeats it with the clock of the database.
func hedgeInput(c risk.Config, book market.Snapshot, now time.Time) (postgres.HedgeRequest, bool) {
	mark, ok := orders.BookMark(book)
	if !ok || !now.Before(book.Peg.Until) {
		return postgres.HedgeRequest{}, false
	}
	stable, _ := orders.BookMark(orders.DollarBook(book))
	return postgres.HedgeRequest{PricedUntil: book.Peg.Until, Marks: map[string]risk.Mark{symbol: mark, market.StableDollar: stable},
		Risk: risk.Input{Config: c, Bid: book.Bids[0].Price, Ask: book.Asks[0].Price, USDPerBase: mark, USDPerQuote: book.Peg.Ask, VenueAvailable: true}}, true
}

func initialHoldings(ctx context.Context, f localFacts, rows []postgres.Stock) error {
	ledgers := [][4]string{
		{"inventory", "VENUE", "alpha", "demo"}, {"desk", "TRADING", issuer, "main"}, {"expense", "FEE", issuer, "main"}, {"capital", "EQUITY", issuer, "main"},
	}
	for _, asset := range rows {
		for _, row := range ledgers {
			a := postgres.Account{Entity: issuer, Key: row[0], Category: row[1], Owner: row[2], Subaccount: row[3], Currency: asset.Asset}
			if _, err := f.OpenAccount(ctx, a); err != nil {
				return err
			}
		}
		// Nothing is posted for a balance that no account has reported.
		if asset.Available.Sign() == 0 {
			continue
		}
		qty := asset.Available.String()
		j := postgres.Journal{Entity: issuer, Kind: "OPENING", Reference: "local-" + asset.Asset, Purpose: "local-demo", Actor: enrollment,
			Lines: []postgres.Entry{{Account: "inventory", Currency: asset.Asset, Side: "D", Amount: qty}, {Account: "capital", Currency: asset.Asset, Side: "C", Amount: qty}}}
		if _, err := f.Post(ctx, j); err != nil {
			return err
		}
	}
	return nil
}

func (x *localScenario) terms(ctx context.Context, f localFacts) error {
	global := capacity.Global{Currency: "USD", Zone: "Asia/Hong_Kong", Single: x.sizes.single, Day: "500000"}
	edit := postgres.BudgetEdit{Entity: issuer, Actor: enrollment}
	if _, err := f.PutBudget(ctx, edit, global); err != nil {
		return err
	}
	if _, err := f.PutSource(ctx, feed(), x.approval.Sources[0].Market(), 0, enrollment); err != nil {
		return err
	}
	if x.dollars {
		if _, err := f.PutSource(ctx, dollarFeed(), dollarPolicy(), 0, enrollment); err != nil {
			return err
		}
	}
	for _, party := range []string{"client", "internal"} {
		if err := x.openParty(ctx, f, party); err != nil {
			return err
		}
	}
	return nil
}

// Provision exactly one test party without reinitializing shared market,
// funding, rules, send permissions or existing customer accounts.
func (x *localScenario) openParty(ctx context.Context, f localFacts, party string) error {
	edit := postgres.BudgetEdit{Entity: issuer, Actor: enrollment, Institution: party}
	credit := capacity.Policy{Mode: capacity.Credit, Currency: "USD", CreditLine: "200000", Absolute: "200000", Near: "200000", FromUS: x.approval.FromUS, UntilUS: x.approval.UntilUS}
	// This ephemeral importer is not enrolled as a login. Give it only
	// this customer's initial rule and account provisioning grants.
	importer := ops.Operator{Entity: issuer, Actor: "local-opening", Revision: 1, Role: "operator", TradingLead: true,
		AllParties: true, AllAccounts: true, Grants: []string{"OPS_CONTEXT", "CONFIG_READ", "RULE_MANAGE",
			"REGISTRY_READ", "ACCOUNT_MANAGE", ops.ResourceID(issuer, "CREDIT_LIMIT", party, "", "")}}
	accounts, err := f.OpenClient(ctx, importer, postgres.ClientOpening{Entity: issuer, Party: party,
		Proof: "demo-opening-" + party, Verifier: enrollment, Assets: []string{"BTC", "USDT"}, Policy: credit})
	if err != nil {
		return err
	}
	if party == "client" {
		x.client = accounts
	}
	if _, err = f.PutBudget(ctx, edit, capacity.Direction{Asset: "BTC", Long: "3", Short: "2", Threshold: "1"}); err != nil {
		return err
	}
	product := catalog.Product{Enabled: true, PrecisionSet: true, Spot: symbol, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	k := catalog.Key{Entity: issuer, Institution: party, Pair: symbol}
	if _, err := f.PutInstrument(ctx, k, product, 0, enrollment); err != nil {
		return err
	}
	policy := orders.Policy{ClientAccount: accounts.Settlement, TradingAccount: "desk", GlobalBPS: "10", ManualBPS: "30", LongUSD: x.sizes.exposure, ShortUSD: x.sizes.exposure, TTL: 30 * time.Second, SettleWithin: 24 * time.Hour,
		Tiers:  []orders.Tier{{Through: x.sizes.tiers[0], ExtraBPS: "0"}, {Through: x.sizes.tiers[1], ExtraBPS: "0"}, {Through: x.sizes.tiers[2], ExtraBPS: "0"}},
		Routes: []orders.Route{{Venue: feed().Venue, Pair: symbol, Account: "demo", Inventory: "inventory"}}}
	if _, err := f.PutTradingPolicy(ctx, k, k.Institution, policy, 0, enrollment); err != nil {
		return err
	}

	return nil
}

func (x *localScenario) putIdentities(ctx context.Context, f localFacts) error {
	for _, change := range x.identities {
		req := id.Request{Surface: id.Operations, Organization: issuer, RequestID: rand.Text(), Address: "127.0.0.1"}
		if _, err := f.PutIdentity(ctx, req, enrollment, change); err != nil {
			return err
		}
	}
	return nil
}

func (x *localScenario) seed(ctx context.Context, f localFacts) error {
	if err := x.putIdentities(ctx, f); err != nil {
		return err
	}
	if err := initialHoldings(ctx, f, x.opening); err != nil {
		return err
	}
	actor := ops.Operator{Entity: issuer, Actor: enrollment, Role: "operator", Revision: 1, AllParties: true, AllAccounts: true, Grants: []string{"REGISTRY_READ", "DICTIONARY_MANAGE", "EXTERNAL_MANAGE"}}
	// A customer recipient must bind to the party opened by terms in this transaction.
	var recipients []registry.Prepared
	for _, command := range x.directory {
		if command.Action() == "RECIPIENT_MANAGE" {
			recipients = append(recipients, command)
			continue
		}
		if _, err := f.ApplyRegistry(ctx, actor, command); err != nil {
			return err
		}
	}
	if err := x.terms(ctx, f); err != nil {
		return err
	}
	for _, command := range recipients {
		actor.Grants = []string{"REGISTRY_READ", "BENEFICIARY_READ", "RECIPIENT_MANAGE"}
		if _, err := f.ApplyRegistry(ctx, actor, command); err != nil {
			return err
		}
	}
	if _, err := f.ApprovePolicyBoard(ctx, x.approval); err != nil {
		return err
	}
	_, err := f.ChangeExecution(ctx, hedge.Command{Entity: issuer, ID: "initialize", Actor: enrollment, Writer: x.writer, CanResume: true, Reconciled: true, Required: []string{worker}})
	return err
}

// Keep report application and cancellation out of the material interface.
// Only the independently authorized operator may review an imported proof.
type venueFacts interface {
	LookupOrder(context.Context, orders.Scope, string) (orders.Receipt, error)
	LockPosition(context.Context, risk.Key) (risk.Position, error)
	ReserveHedge(context.Context, postgres.HedgeRequest) (postgres.HedgeResult, error)
	ExternalReview(context.Context, string, string) (postgres.ExternalSnapshot, error)
	VerifyExternal(context.Context, string, string, string, string, venue.Evidence, []venue.Fill) (postgres.Result, error)
	ReadBalances(context.Context, ops.Operator, books.BalanceQuery) (books.BalancePage, error)
}

// The private reader may supply authenticated material. Only a separately
// authorized operator can explain the discrepancy through the existing API.
type localReconFacts interface {
	TrustReconScope(context.Context, reconboard.SignedScope) (postgres.Result, error)
	TrustReconCorrection(context.Context, reconboard.Correction) (postgres.Result, error)
}

// This importer can supply proof but cannot post, allocate, or reverse.
// Operator actions must go through the normal authenticated operations site.
type localReversalFacts interface {
	ReadOperations(context.Context, ops.Operator, ops.Query) (any, error)
	ReadJournal(context.Context, ops.Operator, string) (books.Journal, error)
	VerifyMovementCorrection(context.Context, string, string, string, string) (postgres.Result, error)
}

func localChannel(code string) registry.DictionaryChange {
	return registry.DictionaryChange{Edit: registry.Edit{OperationID: "local-" + code, Action: "CREATE", ExpectedVersion: "0", Reason: "初始化渠道", Proof: "local-" + code},
		Kind: "CHANNEL", Code: code, Name: code, ChannelType: "CHAIN"}
}
