package bootstrap

import (
	"context"
	"log/slog"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/clamd"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/s3store"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// walletDocuments is the process that checks the documents of the customers. It
// listens nowhere. Only its identity at the store reads what is in quarantine.
const (
	walletDocuments = "wallet-documents"
	documentTimeout = 3 * time.Minute // The scan of a large PDF included.
	documentIdle    = 5 * time.Second
)

// documentStore is one identity at the store.
type documentStore struct {
	Endpoint      string `json:"endpoint"`
	Region        string `json:"region"`
	AccessKey     string `json:"accessKey"`
	SecretKey     string `json:"secretKey"`
	AuthorityFile string `json:"authorityFile"`
}

// open connects to nothing yet.
func (d documentStore) open() (*s3store.Store, error) {
	trust, err := authorities(d.AuthorityFile)
	if err != nil {
		return nil, err
	}
	return s3store.New(s3store.Config{Endpoint: d.Endpoint, Region: d.Region, Access: ports.NewSecret(d.AccessKey), Secret: ports.NewSecret(d.SecretKey),
		Authorities: trust, Largest: routes.BodyLimits[routes.UploadAttachmentMethod+" "+routes.UploadAttachmentPath] + kyc.Spare, Now: time.Now})
}

// documents opens the store and the scanner that the file names. It connects to
// neither.
func (s *walletSetup) documents(in walletFile) error {
	if d := in.Documents; d != nil {
		files, err := d.open()
		if err != nil {
			return err
		}
		s.files = files
	}
	if c := in.Scanner; c != nil {
		trust, err := authorities(c.AuthorityFile)
		if err != nil {
			return err
		}
		if s.scanner, err = clamd.New(clamd.Config{Address: c.Address, Authorities: trust, Dial: 5 * time.Second, Now: time.Now}); err != nil {
			return err
		}
	}
	return nil
}

func documentTrouble(code string) {
	slog.WarnContext(context.Background(), "钱包附件处理异常", "code", code)
}

func newChecker(in *walletSetup, db localCluster) (*kyc.Checker, error) {
	store, err := postgres.NewWalletAuth(postgres.New(db.trading), issuer, in.vault, walletauth.Standard())
	if err != nil {
		return nil, err
	}
	if in.scanner == nil {
		slog.Warn("未配置病毒扫描器，全部附件停在隔离区，不会放行")
	}
	return &kyc.Checker{Entity: issuer, Desk: store, Files: in.files, Scanner: in.scanner, Timeout: documentTimeout, Idle: documentIdle, Now: time.Now, Wait: walletauth.Pause,
		Report: documentTrouble}, nil
}
