package bootstrap

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

type merchantTrace struct{ *seedTrace }

func (s merchantTrace) OpenClient(_ context.Context, op ops.Operator, x postgres.ClientOpening) (postgres.ClientAccounts, error) {
	if x.Party != "test-alpha" || x.Verifier == op.Actor || x.Proof != "demo-opening-test-alpha" || x.Policy.Validate() != nil || x.Policy.CreditLine != "200000" ||
		!op.CanWrite(ops.ResourceID(issuer, "CREDIT_LIMIT", x.Party, "", "")) || op.CanWrite(ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", "")) {
		s.t.Fatal("incorrect onboarding authority")
	}
	return postgres.ClientAccounts{Settlement: "posted-test-alpha", Unallocated: "unallocated-test-alpha"}, s.step("new-party")
}

func TestPersistentMerchant(t *testing.T) {
	ctx := t.Context()
	cfg := persistentExample(t)
	for _, bad := range []string{"", "client", "internal", "/tmp", "test-../bad", "test-A", "test-abc12345678", "test-abc\n", "test-abcdefghijklmnopq"} {
		cfg.Merchant = bad
		if !errors.Is(persistentOnboard(ctx, cfg, nil), errConfig) {
			t.Fatal("accepted invalid merchant", bad)
		}
	}
	cfg.Merchant = "test-alpha"
	bad := cfg
	bad.BankKey = nil
	if persistentOnboard(ctx, bad, nil) == nil {
		t.Fatal("accepted invalid keys")
	}
	if !errors.Is(persistentOnboard(ctx, cfg, &fakeDatabase{start: errStep}), errStep) {
		t.Fatal("ignored failed transaction")
	}
	if !errors.Is(persistentOnboard(ctx, cfg, nil), os.ErrExist) {
		t.Fatal("replaced credentials")
	}
	x, err := persistentScenario(cfg)
	checkLocal(t, err)
	profiles := merchantProfiles(cfg.Merchant)
	for i, p := range profiles {
		if p.Account != cfg.Merchant || len(p.Accounts) != 1 || p.Accounts[0].ID != cfg.Merchant || p.Accounts[0].Internal || len(p.Grants) != 0 || !p.Valid() {
			t.Fatal("not a single test merchant")
		}
		if _, err = p.Authorize(id.Platform, id.Access{Action: id.Trade, Account: "client"}); !errors.Is(err, id.ErrDenied) {
			t.Fatal("existing customer exposed")
		}
		if _, err = p.Authorize(id.Platform, id.Access{Action: id.Trade}); (err == nil) != (i == 0) {
			t.Fatal("incorrect customer role")
		}
	}
	checkLocal(t, x.enroll(t.TempDir(), profiles))
	before := x.client
	for _, n := range []int{0, 1, 2, 4, 5, 6} {
		trace := merchantTrace{&seedTrace{t: t, failAt: n}}
		err = x.openMerchant(ctx, trace)
		if n == 0 {
			checkLocal(t, err)
			if !slices.Equal(trace.order, []string{"new-party", "budget", "instrument", "terms", "identity", "identity"}) || x.client != before {
				t.Fatal("affected shared configuration", trace.order)
			}
		} else if !errors.Is(err, errStep) || len(trace.order) != n {
			t.Fatal("continued after registration error", n)
		}
	}
	x.identities[1].Profile.Account = "client"
	trace := merchantTrace{&seedTrace{t: t, failAt: 1}}
	if !errors.Is(x.openMerchant(ctx, trace), errConfig) || len(trace.order) != 0 {
		t.Fatal("combined identities from two merchants")
	}
}
