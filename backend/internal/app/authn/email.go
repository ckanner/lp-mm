package authn

import (
	"crypto/hmac"
	"crypto/sha256"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// EmailDigest finds a wallet user without storing a readable address. Wallet
// addresses are ASCII by contract, so letter case is the only variation that
// reaches the same mailbox and must not register twice.
func EmailDigest(secret []byte, email string) ([]byte, error) {
	local, domain, ok := strings.Cut(email, "@")
	if len(secret) != 32 || !ok || local == "" || domain == "" || strings.ContainsFunc(email, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return nil, identity.ErrInvalid
	}
	digest := hmac.New(sha256.New, secret)
	digest.Write([]byte("lpmm/wallet/email/1|" + strings.ToLower(email)))
	return digest.Sum(nil), nil
}

// MaskEmail is what the staff may see of an address: its first character and the
// domain. The stars never tell how long it is, and one character alone would be all of it.
func MaskEmail(email string) string {
	local, domain, _ := strings.Cut(strings.ToLower(email), "@")
	if len(local) > 1 {
		return local[:1] + "***@" + domain
	}
	return "***@" + domain
}
