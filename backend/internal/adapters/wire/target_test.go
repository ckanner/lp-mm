package wire

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// The site sends what "sent" says, and the server compares what "compared" says.
func TestWalletTargets(t *testing.T) {
	var rows []struct{ Name, Part, Typed, Sent, Compared string }
	src, err := os.ReadFile("../../../../contracts/examples/targets.json")
	if err != nil || json.Unmarshal(src, &rows) != nil || len(rows) < 37 {
		t.Fatal("fixture inventory", err)
	}
	formats := map[string]string{"account": "payoutAccount", "routing": "routing", "swift": "swift"}
	descriptor := new(pb.ChainTarget).ProtoReflect().Descriptor()
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := targetKey(row.Part, row.Sent); got != row.Compared || targetKey(row.Part, got) != got {
				t.Errorf("%q", got)
			}
			if row.Part == "name" {
				if got := targetKey(row.Part, row.Typed); got != row.Compared {
					t.Errorf("%q", got)
				}
				return
			}
			rule := fieldRule{Format: formats[row.Part]}
			if rule.Format == "" {
				rule = fieldRule{Format: "address", By: "network"}
			}
			network := map[string]any{"network": row.Part}
			if row.Typed != row.Sent && wallet.text(rule, row.Typed, network, descriptor) {
				t.Error("the codec took what the page has to tidy")
			}
		})
	}
}

func TestWalletTargetIdentity(t *testing.T) {
	swift := func(change func(*pb.BankTarget)) *pb.BankTarget {
		row := &pb.BankTarget{Rail: "USD_SWIFT", HolderName: "Ada Lovelace", BankName: "Example Bank", AccountNumber: "HK0012345678", SwiftCode: proto.String("EXMPHKHH")}
		change(row)
		return row
	}
	both := func(bank *pb.BankTarget, chain *pb.ChainTarget) (full, place string) {
		t.Helper()
		a, err := FullTarget(bank, chain)
		b, wrong := Destination(bank, chain)
		if err != nil || wrong != nil || a.Reveal() == b.Reveal() {
			t.Fatal("two uses need two texts", err, wrong)
		}
		return a.Reveal(), b.Reveal()
	}
	full, place := both(swift(func(*pb.BankTarget) {}), nil)
	// Stored digests depend on the exact text.
	if place != "23:octoport-destination/v19:USD_SWIFT12:HK001234567811:EXMPHKHHXXX" ||
		full != "18:octoport-target/v19:USD_SWIFT12:HK001234567811:EXMPHKHHXXX12:Ada Lovelace12:Example Bank" {
		t.Error(full, place)
	}
	for name, tc := range map[string]struct {
		change      func(*pb.BankTarget)
		full, place bool
	}{
		"另一户名":         {func(b *pb.BankTarget) { b.HolderName = "Ada Byron" }, false, true},
		"另一银行名":        {func(b *pb.BankTarget) { b.BankName = "Other Bank" }, false, true},
		"户名只多空格":       {func(b *pb.BankTarget) { b.HolderName = " Ada  Lovelace" }, true, true},
		"十一位 SWIFT 总行": {func(b *pb.BankTarget) { b.SwiftCode = proto.String("EXMPHKHHXXX") }, true, true},
		"另一分行":         {func(b *pb.BankTarget) { b.SwiftCode = proto.String("EXMPHKHHABC") }, false, false},
		"另一账号":         {func(b *pb.BankTarget) { b.AccountNumber = "HK0012345679" }, false, false},
	} {
		if a, b := both(swift(tc.change), nil); (a == full) != tc.full || (b == place) != tc.place {
			t.Error(name)
		}
	}
	aba := func(routing string) *pb.BankTarget {
		return &pb.BankTarget{Rail: "USD_ABA", HolderName: "Ada", BankName: "Bank", AccountNumber: "12345678", RoutingNumber: &routing}
	}
	if _, one := both(aba("021000021"), nil); one == func() string { _, two := both(aba("021000089"), nil); return two }() {
		t.Error("routing number")
	}
	const mixed = "0x52908400098527886E0F7030069857D2E4169EE7"
	seen := map[string]bool{}
	for _, network := range []string{"ERC20", "TRC20", "SOL"} {
		full, place := both(nil, &pb.ChainTarget{Network: network, Address: mixed})
		if seen[full] || seen[place] {
			t.Error("network", network)
		}
		seen[full], seen[place] = true, true
	}
	for name, tc := range map[string]struct {
		bank  *pb.BankTarget
		chain *pb.ChainTarget
	}{
		"neither":         {},
		"both":            {swift(func(*pb.BankTarget) {}), &pb.ChainTarget{Network: "SOL", Address: mixed}},
		"unknown rail":    {swift(func(b *pb.BankTarget) { b.Rail = "EUR_SEPA" }), nil},
		"unknown network": {nil, &pb.ChainTarget{Network: "BTC", Address: mixed}},
	} {
		for _, of := range []func(*pb.BankTarget, *pb.ChainTarget) (ports.Secret, error){FullTarget, Destination} {
			if got, err := of(tc.bank, tc.chain); !errors.Is(err, ErrWalletMessage) || got.Reveal() != "" {
				t.Error("accepted", name)
			}
		}
	}
}
