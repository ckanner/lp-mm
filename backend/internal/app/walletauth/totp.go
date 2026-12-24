package walletauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 as every authenticator implements it. HMAC does not need collision resistance.
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// totpPeriod is the length of one step in seconds.
const totpPeriod = 30

var seedText = base32.StdEncoding.WithPadding(base32.NoPadding)

// Factor is one authenticator by its shared seed. Without an ID there is none.
type Factor struct {
	ports.Redacted
	ID   string
	Seed ports.Secret
}

func newFactor() Factor {
	var seed [20]byte
	_, _ = rand.Read(seed[:])
	return Factor{ID: rand.Text(), Seed: ports.NewSecret(seedText.EncodeToString(seed[:]))}
}

func (f Factor) code(step int64) string {
	seed, _ := seedText.DecodeString(f.Seed.Reveal()) // Written by newFactor and sealed since.
	mac := hmac.New(sha1.New, seed)
	_ = binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 0xf
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:at+4])&0x7fffffff%1000000)
}

// step finds the window of a code, or returns zero. A clock may be one window
// away. Whether the window was used before is known to the store only.
func (f Factor) step(code ports.Secret, now time.Time) int64 {
	at := now.Unix() / totpPeriod
	for _, step := range []int64{at, at - 1, at + 1} {
		if hmac.Equal([]byte(f.code(step)), []byte(code.Reveal())) {
			return step
		}
	}
	return 0
}

// uri is what a QR code shows to an authenticator.
func (f Factor) uri(brand string, email ports.Secret) ports.Secret {
	return ports.NewSecret(fmt.Sprintf("otpauth://totp/%s:%s?secret=%s&issuer=%[1]s&algorithm=SHA1&digits=6&period=%[4]d",
		escaped(brand), escaped(email.Reveal()), f.Seed.Reveal(), totpPeriod))
}

func escaped(text string) string {
	var out strings.Builder
	for _, b := range []byte(text) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("-._~", b) >= 0 {
			_ = out.WriteByte(b)
		} else {
			_, _ = fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}
