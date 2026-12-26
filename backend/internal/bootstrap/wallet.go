package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/passhash"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/smtp"
	"github.com/ckanner/lp-mm/backend/internal/adapters/wire"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	walletpb "github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

// The memory of the wallet API holds one Argon2id hash beside its attachments.
const (
	walletHashes  = 1
	walletWaiting = 8
	walletStep    = 500 * time.Millisecond // One hash and its queries take well below this on a free machine.
	mailTimeout   = 20 * time.Second
	mailLease     = time.Minute
)

// walletFile is the private file named by --wallet-file. Nothing in it has a
// default, and nothing of it is ever printed.
type walletFile struct {
	CurrentKey   int32           `json:"currentKey"`
	Keys         []walletFileKey `json:"keys"`
	SupportEmail string          `json:"supportEmail"`
	SMTP         *struct {
		Host          string `json:"host"`
		Port          int    `json:"port"`
		Security      string `json:"security"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		Sender        string `json:"sender"`
		SenderName    string `json:"senderName"`
		AuthorityFile string `json:"authorityFile"`
	} `json:"smtp"`
	// Each process has an identity of its own at the store. That of the wallet only
	// writes to quarantine.
	Documents *documentStore `json:"documents"`
	Scanner   *struct {
		Address       string `json:"address"`
		AuthorityFile string `json:"authorityFile"`
	} `json:"scanner"`
	// TokenContracts are the USDT contracts of the networks that customers are paid on.
	// They differ between the test networks and the real ones, so nothing knows them
	// by itself. A network without one takes no payout targets.
	TokenContracts map[string]string `json:"tokenContracts"`
	// Facts are the keys that compare what the providers have reported. They are
	// never those of the customers.
	Facts *struct {
		CurrentKey int32           `json:"currentKey"`
		Keys       []walletFileKey `json:"keys"`
	} `json:"facts"`
	// KYC is the account at the provider of identity reviews. The environment is
	// named, and a token of another one is refused.
	KYC *struct {
		Environment string   `json:"environment"`
		Token       string   `json:"token"`
		Secret      string   `json:"secret"`
		Level       string   `json:"level"`
		Webhooks    []string `json:"webhooks"`
	} `json:"kyc"`
}

type walletFileKey struct {
	Version int32  `json:"version"`
	Secret  []byte `json:"secret"`
}

// walletSetup is what the file provides. Letters and sender are missing together.
// Nothing replaces a missing document store or scanner.
type walletSetup struct {
	ports.Redacted
	vault   *postgres.Vault
	letters *walletauth.Letters
	sender  mail.Sender
	files   docstore.Keeper
	scanner scan.Scanner
	payouts payees.Checks
	channel *walletChannel // Only for the process that speaks to the providers.
}

// readSettings takes one value from a private file, and nothing it does not know.
func readSettings(path string, out any) error {
	body, err := readPrivate(path)
	if err != nil {
		return err
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	if strict.Decode(out) != nil || strict.Decode(&struct{}{}) != io.EOF {
		return errConfig
	}
	return nil
}

// vaultKeys puts the current key first. The vaults refuse a missing or a second one.
func vaultKeys(version int32, all []walletFileKey) (current postgres.VaultKey, others []postgres.VaultKey) {
	for _, k := range all {
		key := postgres.VaultKey{Version: k.Version, Secret: ports.NewSecret(string(k.Secret))}
		if k.Version == version && current.Version == 0 {
			current = key
		} else {
			others = append(others, key)
		}
	}
	return current, others
}

// readWallet refuses a file that is incomplete. Without any file the wallet
// serves no customer, and without a mail server nobody can register.
func readWallet(path, origin string) (*walletSetup, error) {
	if path == "" {
		return nil, nil
	}
	var in walletFile
	err := readSettings(path, &in)
	if err != nil {
		return nil, err
	}
	current, others := vaultKeys(in.CurrentKey, in.Keys)
	out := &walletSetup{payouts: payees.Checks{Country: wire.Country, Contracts: in.TokenContracts}}
	if out.vault, err = postgres.NewWalletVault(current, others...); err != nil {
		return nil, errConfig
	}
	if err = errors.Join(out.documents(in), out.channels(in)); err != nil {
		return nil, errConfig
	}
	if network := out.payouts.Stray(); network != "" {
		return nil, fmt.Errorf("%w：tokenContracts.%s 不是该网络的合约地址，ERC20 须为 EIP-55 大小写", errConfig, network)
	}
	if in.SMTP == nil {
		return out, nil
	}
	cfg := smtp.Config{Host: in.SMTP.Host, Port: in.SMTP.Port, Security: in.SMTP.Security, Username: in.SMTP.Username, Password: ports.NewSecret(in.SMTP.Password),
		Sender: in.SMTP.Sender, Name: in.SMTP.SenderName, ConnectTimeout: 5 * time.Second, Now: time.Now}
	if cfg.Authorities, err = authorities(in.SMTP.AuthorityFile); err != nil {
		return nil, err
	}
	if out.sender, err = smtp.New(cfg); err != nil {
		return nil, errConfig
	}
	out.letters = sharedLetters(origin, in.SupportEmail)
	if !out.letters.Valid() {
		return nil, errConfig
	}
	return out, nil
}

// authorities are the certificates that a server is judged by. Without a file
// they are those of the system.
func authorities(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, errConfig
	}
	out, err := os.ReadFile(path)
	if err != nil || len(out) == 0 {
		return nil, errConfig
	}
	return out, nil
}

// sharedLetters uses the texts and the pages of the contract. The site and the support address
// belong to the installation, not to the samples of the contract.
func sharedLetters(origin, support string) *walletauth.Letters {
	texts := map[string]map[string]string{"zh-CN": {}, "en-US": {}}
	zh, en := texts["zh-CN"], texts["en-US"]
	for source, target := range map[string]any{walletspec.ZhCN: &zh, walletspec.EnUS: &en} {
		_ = json.Unmarshal([]byte(source), target) // Generated from checked files.
	}
	var shared struct{ LetterPages map[string]string }
	_ = json.Unmarshal([]byte(walletspec.WalletValues), &shared) // Generated from a checked file.
	return &walletauth.Letters{Origin: origin, Brand: walletBrand(), Support: support, Pages: shared.LetterPages, Text: func(locale, key string) string { return texts[locale][key] }}
}

func walletBrand() string {
	var brand struct{ Name string }
	_ = json.Unmarshal([]byte(walletspec.Brand), &brand) // Generated from a checked file.
	return brand.Name
}

// walletApplications assembles the opening of an account over the same store.
func walletApplications(in *walletSetup, db localCluster) (kyc.Service, error) {
	store, missing := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, walletauth.Standard())
	matrix, unknown := kyc.Parse(walletspec.KycFields, walletspec.Countries)
	if in.files == nil {
		slog.Warn("钱包未配置附件存储，上传接口不可用")
	}
	// No provider of bank accounts is part of this program yet, so Banking stays off.
	return kyc.Service{Entity: issuer, Store: store, Matrix: matrix, Files: in.files, Report: documentTrouble, Now: time.Now}, errors.Join(missing, unknown)
}

// walletPayouts is how many requests of the customers that move or bind money one
// process works on. The rest of its connections belong to everybody else.
const walletPayouts = 3

// walletPayees assembles the payout targets over the same store and secrets.
func walletPayees(in *walletSetup, accounts walletauth.Service, db localCluster) (payees.Service, error) {
	store, err := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, accounts.Rules)
	out := payees.Service{Store: store, Funds: accounts, Checks: in.payouts, Compare: compareTarget, Letters: in.letters, Life: accounts.Rules.Link,
		Gate: walletauth.NewGate(walletPayouts), Page: wire.PageSize()}
	if len(in.payouts.Contracts) == 0 {
		slog.Warn("钱包未配置代币合约地址，不能保存链上收款方式")
	}
	return out, errors.Join(err, out.Ready())
}

// walletWithdrawals assembles the orders over the same store, with the same places for
// requests as the targets, or both together would take every connection. No provider that pays
// anybody is part of this program yet, so no rail is served and nothing is frozen.
func walletWithdrawals(in *walletSetup, accounts walletauth.Service, targets payees.Service, db localCluster) (withdrawals.Service, error) {
	store, err := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, accounts.Rules)
	slog.Warn("钱包未接通付款渠道，提现一律答复已停用")
	return withdrawals.Service{Store: store, Funds: accounts, Target: targets.Entry, Gate: targets.Gate}, err
}

// compareTarget has the contract say what makes two targets the same.
func compareTarget(t payees.Target) (full, place ports.Secret, err error) {
	var bank *walletpb.BankTarget
	var chain *walletpb.ChainTarget
	if t.Currency() == "USD" {
		bank = &walletpb.BankTarget{Rail: t.Rail, HolderName: t.Holder, BankName: t.Bank, AccountNumber: t.Number, RoutingNumber: &t.Code, SwiftCode: &t.Code}
	} else {
		chain = &walletpb.ChainTarget{Network: t.Rail, Address: t.Number}
	}
	full, err = wire.FullTarget(bank, chain)
	if err != nil {
		return full, place, err
	}
	place, err = wire.Destination(bank, chain)
	return full, place, err
}

// walletAccounts assembles the use cases and, with a mail server, the courier.
func walletAccounts(in *walletSetup, db localCluster) (walletauth.Service, *walletauth.Courier, error) {
	rules := walletauth.Standard()
	accounts, err := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, rules)
	if err != nil {
		return walletauth.Service{}, nil, err
	}
	service := walletauth.Service{Store: accounts, Hasher: passhash.NewHasher(walletHashes, walletWaiting, 3*time.Second), Letters: in.letters, Brand: walletBrand(), Rules: rules,
		Step: walletStep, Wait: walletauth.Pause, Now: time.Now}
	if in.sender == nil {
		slog.Warn("钱包未配置发信服务器，注册与验证邮件不可用")
		return service, nil, nil
	}
	return service, &walletauth.Courier{Outbox: accounts.Outbox(mailLease), Sender: in.sender, Timeout: mailTimeout, Idle: 2 * time.Second, Wait: walletauth.Pause,
		Report: func(code string) { slog.WarnContext(context.Background(), "钱包邮件未送出", "code", code) }}, nil
}
