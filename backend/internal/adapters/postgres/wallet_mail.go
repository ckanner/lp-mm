package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

// envelope is the sealed content of one row. It exists in clear only between
// the key and the mail server.
type envelope struct{ To, Subject, Body string }

func (s *WalletAuth) envelope(id, template string) []byte {
	return []byte(ports.Canonical("wallet_mail_outbox", "payload", s.entity, id, template).Reveal())
}

// content is the digest of a letter under one key.
func (s *WalletAuth) content(version int32, template string, text []byte) []byte {
	return keyed(s.vault.keys[version].digest, "mail", template, string(text))
}

// letter is one row per token, so one token can never have two letters.
func (s *WalletAuth) letter(uid string, link walletauth.Link) db.AddWalletMailParams {
	l, id := link.Letter, rand.Text()
	text, _ := json.Marshal(envelope{l.To.Reveal(), l.Subject, l.Body.Reveal()}) // Strings always encode.
	return db.AddWalletMailParams{EntityID: s.entity, MailID: id, Uid: pgtype.Text{String: uid, Valid: true}, IdempotencyKey: hex.EncodeToString(link.Digest),
		Template: l.Template, KeyVersion: s.vault.current, MaxAttempts: mailAttempts,
		PayloadHmac: s.content(s.vault.current, l.Template, text), PayloadCipher: s.vault.seal(s.envelope(id, l.Template), text)}
}

// Outbox hands the letters to one worker at a time. After a crash the lease ends
// and another worker sends the same letter again.
type Outbox struct {
	auth  *WalletAuth
	owner string
	lease time.Duration
}

func (s *WalletAuth) Outbox(lease time.Duration) *Outbox { return &Outbox{s, rand.Text(), lease} }

func (o *Outbox) Claim(ctx context.Context) (walletauth.Job, walletauth.Claimed, error) {
	var out walletauth.Job
	var found walletauth.Claimed
	err := o.auth.decide(ctx, "claim", func(f *Facts) (walletauth.Refusal, error) {
		found = walletauth.Nothing
		if err := f.q.DropWalletMail(ctx, o.auth.entity); err != nil {
			return granted, err
		}
		row, err := f.q.ClaimWalletMail(ctx, db.ClaimWalletMailParams{EntityID: o.auth.entity, Owner: pgtype.Text{String: o.owner, Valid: true}, LeaseUs: micros(o.lease)})
		if errors.Is(err, pgx.ErrNoRows) {
			return granted, nil
		}
		if err != nil {
			return granted, err
		}
		found = walletauth.Ended
		out = walletauth.Job{Attempt: int(row.Attempts), Message: mail.Message{MessageID: row.MailID, Template: row.Template}}
		if !row.Usable {
			return granted, o.settle(ctx, f, out, walletauth.Outcome{Status: "FAILED", Code: "EXPIRED"})
		}
		var e envelope
		text, err := o.auth.vault.unseal(row.PayloadKeyVersion, o.auth.envelope(row.MailID, row.Template), row.PayloadCipher)
		if err != nil || json.Unmarshal(text, &e) != nil {
			// Its link will be over before anybody finds the key.
			return granted, o.settle(ctx, f, out, walletauth.Outcome{Status: "FAILED", Code: "UNREADABLE"})
		}
		out.Message.To, out.Message.Subject, out.Message.Body = ports.NewSecret(e.To), e.Subject, ports.NewSecret(e.Body)
		found = walletauth.Held
		return granted, nil
	})
	if err != nil {
		return walletauth.Job{}, walletauth.Nothing, err
	}
	return out, found, nil
}

func (o *Outbox) settle(ctx context.Context, f *Facts, job walletauth.Job, out walletauth.Outcome) error {
	// No row means that the lease has passed to another worker, which reports.
	_, err := f.q.SettleWalletMail(ctx, db.SettleWalletMailParams{EntityID: o.auth.entity, MailID: job.Message.MessageID, Owner: pgtype.Text{String: o.owner, Valid: true},
		Attempt: int32(job.Attempt), Status: out.Status, LastError: out.Code, DelayUs: micros(out.Delay)})
	return err
}

func (o *Outbox) Settle(ctx context.Context, job walletauth.Job, out walletauth.Outcome) error {
	return o.auth.decide(ctx, "settle", func(f *Facts) (walletauth.Refusal, error) { return granted, o.settle(ctx, f, job, out) })
}
