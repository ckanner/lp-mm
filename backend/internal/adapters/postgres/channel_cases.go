package postgres

import (
	"context"
	"crypto/hmac"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// File implements deposits.Tx. A report belongs to the open case about the same one. If
// that has been decided for good, it needs none. A case that led to another look says
// nothing about what the look finds.
func (x *DepositTx) File(ctx context.Context, c deposits.Case) (bool, error) {
	vault, text := x.vault.review, []byte(c.Evidence.Reveal())
	rows, err := x.q.ChannelCasesAbout(ctx, db.ChannelCasesAboutParams{EntityID: x.entity, Kind: c.Kind, Subject: c.Subject})
	if err != nil {
		return false, x.fail(err)
	}
	for _, row := range rows {
		key, err := vault.key(row.ContentHmacKeyVersion)
		if err != nil {
			return false, x.fail(err)
		}
		if row.Decision == "RECHECK" && row.Status == "CLOSED" || !hmac.Equal(caseDigest(key.digest, x.entity, c.Kind, c.Subject, text), row.ContentHmac) {
			continue
		}
		if row.Status == "CLOSED" {
			return false, nil
		}
		return false, x.fail(x.q.SeeChannelCase(ctx, db.SeeChannelCaseParams{EntityID: x.entity, CaseID: row.CaseID}))
	}
	err = x.q.AddChannelCase(ctx, db.AddChannelCaseParams{EntityID: x.entity, Provider: c.Provider, Environment: c.Environment, ProviderAccount: c.Number, Kind: c.Kind, Subject: c.Subject,
		TransferID: c.Transfer, SourceChannel: string(c.Source.Channel), SourceReference: c.Source.Reference, KeyVersion: vault.current,
		ContentHmac:    caseDigest(vault.keys[vault.current].digest, x.entity, c.Kind, c.Subject, text),
		EvidenceCipher: vault.seal(casePlace("evidence", x.entity, c.Kind, c.Subject), text)})
	return err == nil, x.fail(err)
}
