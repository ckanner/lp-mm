package bootstrap

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base32"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

var errStep = errors.New("injected local failure")

type seedTrace struct {
	venueFacts
	localReconFacts
	localReversalFacts
	t         *testing.T
	orderMu   sync.Mutex
	failAt    int
	order     []string
	posted    map[string]string
	stocks    []postgres.Stock
	expected  []int64
	books     []market.Snapshot
	due       bool
	ttl       time.Duration // One minute unless a test says otherwise.
	authority board.Approval
	// The USDT/USD market of the testnet. It is no step of the institutions.
	coins  []market.Snapshot
	opened func() (int64, error)
}

func (s *seedTrace) step(name string) error {
	// Live market and inventory callbacks append to the trace concurrently.
	s.orderMu.Lock()
	defer s.orderMu.Unlock()
	s.order = append(s.order, name)
	if s.failAt == len(s.order) {
		return errStep
	}
	return nil
}
func (s *seedTrace) PutIdentity(_ context.Context, r id.Request, actor string, v postgres.IdentityChange) (postgres.Result, error) {
	if !v.Profile.Valid() || actor != enrollment || v.Expected != 0 || !v.Enabled || !v.Credential.Valid() || !r.Valid() || r.Surface != id.Operations {
		s.t.Fatal("identity")
	}
	return postgres.Result{}, s.step("identity")
}
func (s *seedTrace) ChangeExecution(_ context.Context, c hedge.Command) (hedge.Control, error) {
	if !c.CanResume || !c.Reconciled || c.Halt || c.Writer == "" || !slices.Equal(c.Required, []string{worker}) {
		s.t.Fatal("unauthorized control")
	}
	return hedge.Control{}, s.step("control")
}
func (s *seedTrace) OpenAccount(_ context.Context, a postgres.Account) (postgres.Result, error) {
	if a.Entity != issuer || a.Category == "CLIENT" || a.Currency != "BTC" && a.Currency != "USDT" {
		s.t.Fatal("ledger")
	}
	return postgres.Result{}, s.step("account")
}
func (s *seedTrace) Post(_ context.Context, j postgres.Journal) (postgres.Result, error) {
	a, b := j.Lines[0], j.Lines[1]
	if j.Entity != issuer || len(j.Lines) != 2 || a.Currency != b.Currency || a.Side != "D" || b.Side != "C" || a.Account != "inventory" || b.Account != "capital" || a.Amount != b.Amount {
		s.t.Fatal("unbalanced")
	}
	if s.posted == nil {
		s.posted = map[string]string{}
	}
	s.posted[a.Currency] = a.Amount
	return postgres.Result{}, s.step("opening")
}
func (s *seedTrace) ObserveStock(_ context.Context, v postgres.Stock, n int64) (postgres.Result, error) {
	s.stocks = append(s.stocks, v)
	s.expected = append(s.expected, n)
	return postgres.Result{}, s.step("stock")
}
func (s *seedTrace) OpenClient(_ context.Context, op ops.Operator, x postgres.ClientOpening) (postgres.ClientAccounts, error) {
	want := []string{"OPS_CONTEXT", "CONFIG_READ", "RULE_MANAGE", "REGISTRY_READ", "ACCOUNT_MANAGE",
		ops.ResourceID(issuer, "CREDIT_LIMIT", x.Party, "", "")}
	if x.Entity != issuer || x.Party != "client" && x.Party != "internal" || x.Verifier != enrollment ||
		x.Proof != "demo-opening-"+x.Party || !slices.Equal(x.Assets, []string{"BTC", "USDT"}) ||
		x.Policy.Mode != capacity.Credit || x.Policy.Validate() != nil || x.Policy.CreditLine != "200000" ||
		op.Entity != x.Entity || op.Actor != "local-opening" || op.Actor == x.Verifier || !op.EntityWide() ||
		!op.CanWrite(want[len(want)-1]) || !slices.Equal(op.Grants, want) {
		s.t.Fatal("opening scope or authority")
	}
	return postgres.ClientAccounts{Settlement: "posted-" + x.Party, Unallocated: "pending-" + x.Party}, s.step("client-" + x.Party)
}
func (s *seedTrace) PutBudget(_ context.Context, b postgres.BudgetEdit, rule any) (postgres.Result, error) {
	_, duplicate := rule.(capacity.Policy)
	if duplicate || b.Entity != issuer || b.Actor != enrollment || b.Expected != 0 {
		s.t.Fatal("budget")
	}
	return postgres.Result{}, s.step("budget")
}
func (s *seedTrace) PutSource(_ context.Context, k market.Source, p market.Policy, n int64, a string) (postgres.Result, error) {
	if k == dollarFeed() {
		if !p.Valid() || p.TTL != 5*time.Second || p.MaxLevels != 20 || !p.Hours.Always || n != 0 || a != enrollment {
			s.t.Fatal("dollar source", p)
		}
		return postgres.Result{}, s.step("dollars")
	}
	if k != feed() || !p.Valid() || p.TTL != cmp.Or(s.ttl, time.Minute) || n != 0 || a != enrollment {
		s.t.Fatal("source")
	}
	return postgres.Result{}, s.step("source")
}
func (s *seedTrace) PutInstrument(_ context.Context, k catalog.Key, p catalog.Product, n int64, a string) (postgres.Result, error) {
	if k.Entity != issuer || k.Pair != symbol || p.Spot != symbol || !p.PrecisionSet || !p.Enabled || n != 0 || a != enrollment {
		s.t.Fatal("instrument")
	}
	return postgres.Result{}, s.step("instrument")
}
func (s *seedTrace) PutTradingPolicy(_ context.Context, k catalog.Key, subject string, p orders.Policy, n int64, a string) (postgres.Result, error) {
	if k.Institution != subject || p.TradingAccount != "desk" || p.GlobalBPS != "10" || p.ClientAccount != "posted-"+subject || a != enrollment || n != 0 {
		s.t.Fatal("trading scope")
	}
	return postgres.Result{}, s.step("terms")
}
func (s *seedTrace) ApplyRegistry(_ context.Context, op ops.Operator, p registry.Prepared) (registry.Result, error) {
	if !op.EntityWide() || !op.Has(p.ReadGrant()) || !op.CanWrite(p.Action()) || p.Entity() != issuer {
		s.t.Fatal("unbound registry")
	}
	return registry.Result{}, s.step("registry")
}
func (s *seedTrace) ApprovePolicyBoard(_ context.Context, b board.Approval) (postgres.Result, error) {
	s.authority = b
	return postgres.Result{}, s.step("authority")
}
func localExample(t *testing.T) *localScenario {
	t.Helper()
	a, b := secret(), secret()
	x, e := newScenario(time.Now().UTC(), "fixture", a, b)
	checkLocal(t, e)
	if !bytes.Equal(a, make([]byte, 32)) || !bytes.Equal(b, make([]byte, 32)) {
		t.Fatal("wrapping keys not cleared")
	}
	return x
}

func TestLocalEnrollment(t *testing.T) {
	if _, e := newScenario(time.Now(), "fixture", secret(), nil); e == nil {
		t.Fatal("no bank key")
	}
	x, y := localExample(t), localExample(t)
	if x.writer == "" || x.writer == y.writer {
		t.Fatal("shared writer")
	}
	if e := x.enroll(t.TempDir(), []id.Profile{{}}); e == nil {
		t.Fatal("bad identity")
	}
	if e := x.prepare([]registry.Command{registry.DictionaryChange{}}); e == nil {
		t.Fatal("bad registry command")
	}
	dir := t.TempDir()
	checkLocal(t, x.enroll(dir, profiles()))
	path := filepath.Join(dir, "users.json")
	st, e := os.Stat(path)
	checkLocal(t, e)
	if st.Mode().Perm() != 0600 {
		t.Fatal("credentials readable by other users")
	}
	raw, e := os.ReadFile(path)
	checkLocal(t, e)
	var users map[id.Role]demoUser
	checkLocal(t, json.Unmarshal(raw, &users))
	if len(users) != 5 || len(x.identities) != len(users) {
		t.Fatal("unexpected profiles")
	}
	seen := map[string]bool{}
	for _, change := range x.identities {
		p := change.Profile
		u := users[p.Role]
		seed, e := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Secret)
		checkLocal(t, e)
		if !p.Valid() || p.Principal == "local-opening" || p.Principal == enrollment || p.Principal != u.Username || len(u.Password) < 20 || len(seed) != 32 || seen[u.Password] || seen[u.Secret] || p.TradingLead != (p.Role == id.Operator) {
			t.Fatal("invalid or repeated credential")
		}
		for _, grant := range []string{"BALANCE_READ", "JOURNAL_READ", "RECON_READ", "CASH_READ", "REGISTRY_READ", "OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"} {
			if slices.Contains(p.Grants, grant) != (p.Role == id.Operator || p.Role == id.OpsReader) {
				t.Fatal("incorrect reporting scope", p.Role, grant)
			}
		}
		if slices.Contains(p.Grants, "BALANCE_EXPORT") != (p.Role == id.Operator) {
			t.Fatal("incorrect export role", p.Role)
		}
		for _, grant := range []string{"CASH_REGISTER", "CASH_REVERSE", "BANK_REVEAL", "RECON_BANK", "RECON_VERIFY", "ACCOUNT_MANAGE",
			ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", ""), ops.ResourceID(issuer, "CREDIT_LIMIT", "internal", "", "")} {
			if slices.Contains(p.Grants, grant) {
				t.Fatal("unexpected financial authority", p.Role, grant)
			}
		}
		seen[u.Password], seen[u.Secret] = true, true
	}
	if !errors.Is(x.enroll(dir, nil), os.ErrExist) {
		t.Fatal("credentials overwritten")
	}
	now, e := os.ReadFile(path)
	checkLocal(t, e)
	if !bytes.Equal(raw, now) {
		t.Fatal("modified existing credentials")
	}
}

func TestLocalSeedEveryFailure(t *testing.T) {
	x := localExample(t)
	checkLocal(t, x.enroll(t.TempDir(), profiles()))
	x.opening[0].Available, x.opening[1].Available = fixed("2"), fixed("200000")
	trace := &seedTrace{t: t}
	checkLocal(t, x.seed(t.Context(), trace))
	if len(trace.order) != 33 || !slices.Contains(trace.order, "client-client") || !slices.Contains(trace.order, "client-internal") || trace.order[len(trace.order)-2] != "authority" || trace.order[len(trace.order)-1] != "control" || trace.posted["BTC"] != "2" || trace.posted["USDT"] != "200000" {
		t.Fatalf("initial sequence %v", trace.order)
	}
	a := trace.authority
	at := time.Now().UnixMicro()
	r := board.Runtime{Approval: a, Revision: 1, Actor: enrollment, ChangedUS: at, ImportedUS: at}
	if !r.Valid(at) || r.Active(issuer, a.UntilUS) || r.Proof != "local-demo-only" || len(a.Sources) != 1 || a.Sources[0].ExternalID != "alpha-demo" {
		t.Fatal("approval or expiry")
	}
	for index := range trace.order {
		candidate := &seedTrace{t: t, failAt: index + 1}
		if !errors.Is(x.seed(t.Context(), candidate), errStep) || !slices.Equal(candidate.order, trace.order[:index+1]) {
			t.Fatalf("failure at %d was ignored", index)
		}
	}
}

// A recipient names a customer, who exists only once the terms are written. Only
// then is it registered, with rights that nothing else gets.
func TestSeedRecipientsLast(t *testing.T) {
	x := localExample(t)
	checkLocal(t, x.prepare([]registry.Command{registry.RecipientChange{
		Edit: registry.Edit{OperationID: "local-recipient", Action: "CREATE", ExpectedVersion: "0", Reason: "合成已核收款方", Proof: "local-wallet"},
		ID:   "wallet", OwnerKind: "CUSTOMER", Party: "client", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN",
		Address: "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"}}))
	// First in the list, so the order comes from the seed and not from here.
	x.directory = append(x.directory[len(x.directory)-1:], x.directory[:len(x.directory)-1]...)
	s := &materialSeed{&seedTrace{t: t}}
	checkLocal(t, x.seed(t.Context(), s))
	if n := len(s.order); !slices.Equal(s.order[n-3:], []string{"wallet", "authority", "control"}) {
		t.Fatal("registered too early", s.order)
	}
	failed := &materialSeed{&seedTrace{t: t, failAt: len(s.order) - 2}}
	if !errors.Is(x.seed(t.Context(), failed), errStep) || !slices.Equal(failed.order, s.order[:len(s.order)-2]) {
		t.Fatal("continued without the recipient", failed.order)
	}
}

// The fixture deliberately uses different posting keys for the customer and
// the internal account. A generic suspense account must not work here.
type materialSeed struct{ *seedTrace }

func (s *materialSeed) ApplyRegistry(ctx context.Context, op ops.Operator, p registry.Prepared) (registry.Result, error) {
	if p.Action() != "RECIPIENT_MANAGE" {
		if op.Has("BENEFICIARY_READ") || op.Has("RECIPIENT_MANAGE") {
			s.t.Fatal("recipient authority leaked into master data")
		}
		return s.seedTrace.ApplyRegistry(ctx, op, p)
	}
	if !slices.Contains(s.order, "client-client") || !slices.Equal(op.Grants, []string{"REGISTRY_READ", "BENEFICIARY_READ", "RECIPIENT_MANAGE"}) ||
		op.Actor != enrollment || !op.EntityWide() || p.TargetRef() == "" || p.CommandID() != "local-recipient" {
		s.t.Fatal("wallet must be registered by the authorized importer after opening")
	}
	return registry.Result{}, s.step("wallet")
}

func (s *seedTrace) VerifyMovement(_ context.Context, v mv.Verification) (postgres.Result, error) {
	if _, e := v.Seal(); e != nil {
		return postgres.Result{}, e
	}
	return postgres.Result{}, s.step(v.Kind)
}

func (s *seedTrace) ApprovePolicyChoices(context.Context, postgres.PolicyChoices) (postgres.Result, error) {
	return postgres.Result{}, s.step("unexpected-policy-choice")
}

func (s *seedTrace) CaptureBoardResume(context.Context, string, int64) (board.ResumeCut, error) {
	return board.ResumeCut{}, s.step("unexpected-policy-cut")
}

func (s *seedTrace) ApproveBoardResume(context.Context, board.ResumeProof) (postgres.Result, error) {
	return postgres.Result{}, s.step("unexpected-policy-proof")
}

func TestTradingDesk(t *testing.T) {
	// The seeded inventory and the stored orders carry these names.
	want := hedge.Scope{Entity: "issuer", Desk: risk.TradingDesk, Accounts: []hedge.Account{{Venue: feed().Venue, Name: "demo"}}}
	if got := tradingDesk(); !reflect.DeepEqual(got, want) || !got.Valid() {
		t.Fatal("the institutions are hedged elsewhere", got)
	}
}
