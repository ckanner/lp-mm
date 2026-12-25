package bootstrap

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/pageimage"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// walletReviewKeys makes the file with the keys that the operator console needs.
const walletReviewKeys = "wallet-review-keys"

// reviewPurpose keeps the file apart from that of the wallet, whose keys open much more.
const reviewPurpose = "wallet-review"

type reviewFile struct {
	Purpose    string          `json:"purpose"`
	CurrentKey int32           `json:"currentKey"`
	Keys       []walletFileKey `json:"keys"`
	// Documents is an identity that reads the clean area and does nothing else. Who
	// makes the file for the console adds it.
	Documents *documentStore `json:"documents,omitempty"`
}

// reviewer is what the console gets to know the customers with.
type reviewer struct {
	ports.Redacted
	keys  *postgres.ReviewKeys
	files docstore.Reader
}

// ReviewTerms bound what the staff looks at. Zero stands for the usual value.
type ReviewTerms struct {
	PreviewDir   string // Of the release, with the program that draws the pages.
	PreviewPages int
	ViewsPerHour int
	ViewsPerDay  int
}

const (
	previewPages = 20
	// Both together stay below the eight seconds of a request.
	previewWait    = 2 * time.Second
	previewTimeout = 5 * time.Second
)

func (t ReviewTerms) valid() bool {
	views := t.views()
	return (t.PreviewDir == "" && t.PreviewPages == 0 || filepath.IsAbs(t.PreviewDir) && filepath.Clean(t.PreviewDir) == t.PreviewDir) &&
		t.PreviewPages >= 0 && t.PreviewPages <= 100 && t.ViewsPerHour >= 0 && t.ViewsPerDay >= 0 && views.Hour <= views.Day && views.Day <= 10000
}

func (t ReviewTerms) views() kyc.ViewRules {
	return kyc.ViewRules{Hour: cmp.Or(int64(t.ViewsPerHour), kyc.StandardViews.Hour), Day: cmp.Or(int64(t.ViewsPerDay), kyc.StandardViews.Day)}
}

// readReview gives the keys of the console. Without a file it has none, and
// everything else still works. A file that is there has to be right.
func readReview(path string) (*reviewer, error) {
	if path == "" {
		return nil, nil
	}
	var in reviewFile
	if err := readSettings(path, &in); err != nil || in.Purpose != reviewPurpose {
		return nil, errConfig
	}
	current, others := vaultKeys(in.CurrentKey, in.Keys)
	keys, err := postgres.NewReviewKeys(current, others...)
	if err != nil {
		return nil, err
	}
	out := &reviewer{keys: keys}
	if in.Documents != nil {
		files, err := in.Documents.open()
		if err != nil {
			return nil, errConfig
		}
		out.files = files
	}
	return out, nil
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

// openReview gives the console what it needs for the applications of the wallet, and
// itself something that shows their documents. Without that nobody approves here.
func openReview(console *postgres.Store, who *reviewer, terms ReviewTerms) *kyc.Viewer {
	if who == nil {
		slog.Warn("运营端未配置开户复核密钥，名单照常显示，申请内容与两人放行不可用")
		who = &reviewer{}
	}
	pages := pageimage.New(terms.PreviewDir, cmp.Or(terms.PreviewPages, previewPages))
	missing := ""
	switch {
	case who.keys == nil: // Said above.
	case who.files == nil:
		missing = "未配置附件存储"
	case terms.PreviewDir == "":
		missing = "未指定转换程序目录"
	default:
		// This one waits for nobody but its own program, and not for long.
		if err := pages.Check(context.Background()); err != nil {
			missing = err.Error()
			// What the program has written about itself is in no log. Whoever has to know
			// starts it by hand.
			if why := pageimage.Reason(""); errors.As(err, &why) {
				missing = "转换程序没有画出检查用的一页：" + string(why)
			}
		}
	}
	if missing != "" {
		slog.Warn("附件预览不可用，开户申请与找回两步验证的申请在本机不能通过，其余功能照常", "cause", missing)
	}
	forms, _ := kyc.ReadArchive(slices.Concat(walletspec.KycArchive, []string{walletspec.KycFields})...) // Generated from checked files.
	guide, _ := kyc.ReadGuide(walletspec.KycReview, forms)
	console.ReviewWallet(who.keys, postgres.Reviewing{Forms: forms, Guide: guide, Views: terms.views(), Preview: who.keys != nil && missing == ""})
	return &kyc.Viewer{Entity: issuer, Files: who.files, Drawer: pages, Turn: make(chan struct{}, 1), Wait: previewWait, Timeout: previewTimeout, Now: time.Now,
		Shown: func(ctx context.Context, view int64, pages int) error {
			return console.PaperShown(ctx, issuer, view, pages)
		},
		Report: func(ctx context.Context, code, operation string) {
			slog.WarnContext(ctx, "附件预览失败", "code", code, "operation", operation)
		}}
}
