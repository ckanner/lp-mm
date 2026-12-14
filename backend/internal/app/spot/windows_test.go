package spot

import (
	"math"
	"strings"
	"testing"
)

func TestWindowApproval(t *testing.T) {
	valid := WindowApproval{Venue: "binance-fixture", Egress: "fixture-A", Batch: "batch-1", Revision: 1, FromUS: 1, UntilUS: maxTimeUS,
		Raw: 1, Weight: maxQuota, ReserveRaw: 1, ReserveWeight: maxQuota,
		Accounts: []WindowAccount{{Entity: "entity", Account: "a", UID: 1, Orders: 0, GapUS: 1}, {Entity: "entity", Account: "b", UID: 2, Orders: maxQuota, GapUS: 86_400_000_000}}}
	if !valid.Valid() {
		t.Fatal("zero new orders must still permit a protected-only budget")
	}
	scope := WindowScope{Venue: valid.Venue, Egress: valid.Egress, Batch: valid.Batch, Revision: valid.Revision, Entity: "entity", Account: "a", UID: 1}
	if !scope.Valid() {
		t.Fatal("valid scope")
	}
	wide := valid
	wide.Accounts = append([]WindowAccount(nil), valid.Accounts...)
	wide.Batch = strings.Repeat("x", 32)
	wide.Accounts[0].Account = strings.Repeat("y", 22)
	key := scope
	key.Batch, key.Account = wide.Batch, wide.Accounts[0].Account
	if !wide.Valid() || !key.Valid() {
		t.Fatal("64 byte managed identity")
	}
	wide.Accounts[0].Account += "y"
	key.Account += "y"
	if wide.Valid() || key.Valid() {
		t.Fatal("unusable managed account")
	}
	for _, edit := range []func(*WindowScope){
		func(x *WindowScope) { x.Entity = "a/b" }, func(x *WindowScope) { x.UID = 0 }, func(x *WindowScope) { x.Account = "a:b" },
		func(x *WindowScope) { x.Venue = "binance" }, func(x *WindowScope) { x.Batch = "" }, func(x *WindowScope) { x.Egress = strings.Repeat("x", 33) },
		func(x *WindowScope) { x.Revision = 0 }, func(x *WindowScope) { x.Revision = math.MaxInt64 },
	} {
		x := scope
		edit(&x)
		if x.Valid() {
			t.Error(x)
		}
	}
	for _, edit := range []func(*WindowApproval){
		func(x *WindowApproval) { x.Venue = "bad" }, func(x *WindowApproval) { x.FromUS = 0 },
		func(x *WindowApproval) { x.FromUS = x.UntilUS }, func(x *WindowApproval) { x.UntilUS++ },
		func(x *WindowApproval) { x.Raw = maxQuota + 1 }, func(x *WindowApproval) { x.Weight++ },
		func(x *WindowApproval) { x.ReserveRaw = 0 }, func(x *WindowApproval) { x.ReserveWeight = 0 },
		func(x *WindowApproval) { x.ReserveRaw++ }, func(x *WindowApproval) { x.ReserveWeight++ },
		func(x *WindowApproval) { x.Accounts = nil }, func(x *WindowApproval) { x.Accounts = make([]WindowAccount, 129) },
		func(x *WindowApproval) { x.Accounts[1].Account = "a" }, func(x *WindowApproval) { x.Accounts[1].UID = 1 },
		func(x *WindowApproval) { x.Accounts[0].Entity = "" }, func(x *WindowApproval) { x.Accounts[0].Account = "a/b" },
		func(x *WindowApproval) { x.Accounts[0].UID = 0 }, func(x *WindowApproval) { x.Accounts[0].Orders-- },
		func(x *WindowApproval) { x.Accounts[1].Orders++ }, func(x *WindowApproval) { x.Accounts[0].GapUS-- },
		func(x *WindowApproval) { x.Accounts[1].GapUS++ },
	} {
		x := valid
		x.Accounts = append([]WindowAccount(nil), valid.Accounts...)
		edit(&x)
		if x.Valid() {
			t.Error(x)
		}
	}
}

func TestWindowCosts(t *testing.T) {
	for use, want := range map[WindowUse]WindowCost{
		{Kind: "NEW", Reference: strings.Repeat("a", 36)}:   {1, 1, 1, false},
		{Kind: "TRIAL", Reference: strings.Repeat("a", 32)}: {5, 120, 2, false},
		{Kind: "CANCEL"}:  {1, 1, 0, true},
		{Kind: "LOOKUP"}:  {1, 4, 0, true},
		{Kind: "BALANCE"}: {1, 20, 0, true},
		{Kind: "FILLS"}:   {1, 20, 0, true},
	} {
		if got, ok := use.Cost(); !ok || got != want {
			t.Fatal(use, got, ok)
		}
		use.Reference += "x"
		if _, ok := use.Cost(); ok {
			t.Fatal(use)
		}
		if !want.Protected {
			use.Reference = ""
			if _, ok := use.Cost(); ok {
				t.Fatal(use)
			}
		}
	}
	if _, ok := (WindowUse{Kind: "unknown"}).Cost(); ok {
		t.Fatal("unmetered operation")
	}
}
