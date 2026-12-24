package identity_test

import (
	"testing"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestSurfaces(t *testing.T) {
	for site, known := range map[id.Surface]bool{id.Platform: true, id.Operations: true, id.Wallet: true, "": false, "Wallet": false, "webhooks": false} {
		if site.Valid() != known {
			t.Error(site)
		}
	}
	for _, role := range []id.Role{id.Customer, id.CustomerReader, id.Trader, id.Operator, id.OpsReader, "wallet"} {
		if (id.Profile{Role: role}).Surface() == id.Wallet {
			t.Error("institution role on the wallet", role)
		}
	}
}
