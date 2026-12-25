package bootstrap

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
)

// walletReviewKeys makes the file with the keys that the operator console needs.
const walletReviewKeys = "wallet-review-keys"

// reviewPurpose keeps the file apart from that of the wallet, whose keys open much more.
const reviewPurpose = "wallet-review"

type reviewFile struct {
	Purpose    string          `json:"purpose"`
	CurrentKey int32           `json:"currentKey"`
	Keys       []walletFileKey `json:"keys"`
}

// readReview gives the keys of the console. Without a file it has none, and
// everything else still works. A file that is there has to be right.
func readReview(path string) (*postgres.ReviewKeys, error) {
	if path == "" {
		return nil, nil
	}
	var in reviewFile
	if err := readSettings(path, &in); err != nil || in.Purpose != reviewPurpose {
		return nil, errConfig
	}
	current, others := vaultKeys(in.CurrentKey, in.Keys)
	return postgres.NewReviewKeys(current, others...)
}

// deriveReview writes a new file and never replaces one. It needs no database.
func (r Runtime) deriveReview(env []string) error {
	if !r.valid(env) {
		return errConfig
	}
	var in walletFile
	if err := readSettings(r.WalletFile, &in); err != nil {
		return errConfig
	}
	current, others := vaultKeys(in.CurrentKey, in.Keys)
	out := reviewFile{Purpose: reviewPurpose, CurrentKey: in.CurrentKey}
	for _, k := range slices.Concat([]postgres.VaultKey{current}, others) {
		key, err := postgres.ReviewKey(k)
		if err != nil {
			return errConfig
		}
		out.Keys = append(out.Keys, walletFileKey{key.Version, []byte(key.Secret.Reveal())})
	}
	if _, err := postgres.NewWalletVault(current, others...); err != nil {
		return errConfig
	}
	file, err := os.OpenFile(r.ReviewFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errConfig
	}
	return errors.Join(json.NewEncoder(file).Encode(out), file.Close())
}

// openReview gives the console what it needs for the applications of the wallet.
// Whoever lets the staff approve without the documents finds that in the log.
func openReview(console *postgres.Store, keys *postgres.ReviewKeys, unviewed bool) {
	if keys == nil {
		slog.Warn("运营端未配置开户复核密钥，名单照常显示，申请内容与两人放行不可用")
	}
	forms, _ := kyc.ReadArchive(slices.Concat(walletspec.KycArchive, []string{walletspec.KycFields})...) // Generated from checked files.
	guide, _ := kyc.ReadGuide(walletspec.KycReview, forms)
	console.ReviewWallet(keys, forms, guide)
	if unviewed {
		slog.Warn("运营端已打开「未核对附件即可通过」，只限合成资料的测试")
		console.ApproveUnviewed()
	}
}
