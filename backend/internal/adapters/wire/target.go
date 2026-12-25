package wire

import (
	"strings"

	"golang.org/x/text/unicode/norm"

	pb "github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// FullTarget is everything a customer has said about a new payout target, holder and
// bank included. The token of the letter and a replay are bound to it, and it tells
// whether a saved record names the same holder and bank. Like Destination, it takes
// the one target of a decoded request and is meant for a keyed digest.
func FullTarget(bank *pb.BankTarget, chain *pb.ChainTarget) (ports.Secret, error) {
	return target("octoport-target/v1", bank, chain, targetKey("name", bank.GetHolderName()), targetKey("name", bank.GetBankName()))
}

// Destination is where the funds go, whoever the holder is said to be. It decides
// whether a target is saved already, and nothing else.
func Destination(bank *pb.BankTarget, chain *pb.ChainTarget) (ports.Secret, error) {
	return target("octoport-destination/v1", bank, chain)
}

func target(use string, bank *pb.BankTarget, chain *pb.ChainTarget, names ...string) (ports.Secret, error) {
	rail, number, code := bank.GetRail(), bank.GetAccountNumber(), ""
	if (bank == nil) == (chain == nil) {
		return ports.Secret{}, ErrWalletMessage
	}
	if chain != nil {
		rail = chain.GetNetwork()
		number = targetKey(rail, chain.GetAddress())
	}
	switch rail {
	case "USD_ABA":
		code = bank.GetRoutingNumber()
	case "USD_SWIFT":
		code = targetKey("swift", bank.GetSwiftCode())
	case "ERC20", "TRC20", "SOL":
	default:
		return ports.Secret{}, ErrWalletMessage
	}
	return ports.Canonical(append([]string{use, rail, number, code}, names...)...), nil
}

// targetKey is the form in which one part of a target is compared. The part is "name"
// for the holder and the bank, "swift", or the network of an address.
func targetKey(part, sent string) string {
	switch part {
	case "name":
		return strings.Trim(wallet.nameBlank.ReplaceAllString(norm.NFC.String(sent), " "), " ")
	case "swift":
		if len(sent) == 8 {
			return sent + "XXX"
		}
	case "ERC20":
		return strings.ToLower(sent)
	}
	return sent
}
