package postgres

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// payerPlace is the transfer whose payer is sealed.
func payerPlace(entity, transfer string) []byte {
	return kycPlace("channel_transfers", "counterparty", entity, transfer)
}

// casePlace is the kind and subject of a case. Its number is not known before the
// row is written. Among the cases of one subject the digest tells the texts apart.
func casePlace(column, entity, kind, subject string) []byte {
	return kycPlace("channel_cases", column, entity, kind, subject)
}

// caseDigest compares reports without opening them. Without the key nobody can
// guess an amount and a name and look for them.
func caseDigest(key []byte, entity, kind, subject string, evidence []byte) []byte {
	sum := sha256.Sum256(evidence)
	return keyed(key, "channel_cases", entity, kind, subject, hex.EncodeToString(sum[:]))
}

func (s *WalletAuth) rekeyTransfer(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextChannelTransferKey(ctx, db.NextChannelTransferKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	_, next, ok := s.vault.review.again(row.CounterpartyKeyVersion, payerPlace(s.entity, row.TransferID), row.CounterpartyCipher)
	if !ok {
		return row.TransferID, nil, nil
	}
	return row.TransferID, []int64{1}, f.q.RekeyChannelTransfer(ctx, db.RekeyChannelTransferParams{EntityID: s.entity, TransferID: row.TransferID, KeyVersion: s.vault.current, CounterpartyCipher: next})
}

func (s *WalletAuth) rekeyCase(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	last, _ := strconv.ParseInt(after, 10, 64) // Before the first one there is no number.
	vault := s.vault.review
	row, err := f.q.NextChannelCaseKey(ctx, db.NextChannelCaseKeyParams{EntityID: s.entity, After: last, KeyVersion: vault.current})
	if err != nil {
		return after, nil, err
	}
	at := strconv.FormatInt(row.CaseID, 10)
	text, evidence, ok := vault.again(row.EvidenceKeyVersion, casePlace("evidence", s.entity, row.Kind, row.Subject), row.EvidenceCipher)
	old, missing := vault.key(row.ContentHmacKeyVersion)
	if !ok || missing != nil || !hmac.Equal(caseDigest(old.digest, s.entity, row.Kind, row.Subject, text), row.ContentHmac) {
		return at, nil, nil
	}
	var replaced []byte
	if row.ReplacedCipher != nil {
		if _, replaced, ok = vault.again(row.ReplacedKeyVersion, casePlace("replaced", s.entity, row.Kind, row.Subject), row.ReplacedCipher); !ok {
			return at, nil, nil
		}
	}
	return at, []int64{1}, f.q.RekeyChannelCase(ctx, db.RekeyChannelCaseParams{EntityID: s.entity, CaseID: row.CaseID, KeyVersion: vault.current,
		ContentHmac: caseDigest(vault.keys[vault.current].digest, s.entity, row.Kind, row.Subject, text), EvidenceCipher: evidence, ReplacedCipher: replaced})
}
