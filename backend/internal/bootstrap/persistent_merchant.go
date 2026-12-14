package bootstrap

import (
	"context"
	"regexp"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

var merchantCode = regexp.MustCompile(`^test-[a-z][a-z0-9]{1,15}$`)

func validMerchant(name string) bool {
	return merchantCode.MatchString(name) && mv.ValidProof("demo-opening-"+name)
}

// A local import provisions a fresh customer and a read-only colleague. The
// merchant code chooses neither their role nor another customer's account.
// Neither identity can issue test evidence, alter grants or send funds.
func merchantProfiles(name string) []id.Profile {
	party := id.Account{ID: name, Name: "测试商户 " + name}
	return []id.Profile{
		{Organization: issuer, Principal: "buyer-" + name, Role: id.Customer, Account: name, Accounts: []id.Account{party}},
		{Organization: issuer, Principal: "viewer-" + name, Role: id.CustomerReader, Account: name, Accounts: []id.Account{party}},
	}
}

// The outer onboarding transaction owns the unique merchant record and
// publication of the protected credential file. All DB effects below share
// its savepoint; an existing account never becomes a new login on retry.
func persistentOnboard(ctx context.Context, cfg persistentConfig, db postgres.Beginner) error {
	if !validMerchant(cfg.Merchant) {
		return errConfig
	}
	x, err := persistentScenario(cfg)
	if err != nil {
		return err
	}
	if err = x.enroll(cfg.Root, merchantProfiles(cfg.Merchant)); err != nil {
		return err
	}
	return (localStore{postgres.New(db)}).change(ctx, x.openMerchant)
}

func (x *localScenario) openMerchant(ctx context.Context, f localFacts) error {
	if len(x.identities) != 2 || x.identities[0].Profile.Account != x.identities[1].Profile.Account || !validMerchant(x.identities[0].Profile.Account) {
		return errConfig
	}
	if err := x.openParty(ctx, f, x.identities[0].Profile.Account); err != nil {
		return err
	}
	return x.putIdentities(ctx, f)
}
