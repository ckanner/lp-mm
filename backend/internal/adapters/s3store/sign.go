package s3store

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	algorithm = "AWS4-HMAC-SHA256"
	stamp     = "20060102T150405Z"
	hashed    = "X-Amz-Content-Sha256"
	dated     = "X-Amz-Date"
)

// signer follows AWS Signature Version 4 for a payload in a single chunk. The
// Host, every header that is set here and the digest of the body are signed.
type signer struct{ access, secret, region string }

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func mac(key []byte, text string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(text))
	return m.Sum(nil)
}

func (s signer) sign(req *http.Request, body []byte, now time.Time) {
	at := now.UTC().Format(stamp)
	day := at[:8]
	req.Header.Set(hashed, digest(body))
	req.Header.Set(dated, at)
	headers := map[string]string{"host": req.URL.Host}
	for name, values := range req.Header {
		for i, value := range values {
			values[i] = strings.TrimSpace(value)
		}
		headers[strings.ToLower(name)] = strings.Join(values, ",")
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)
	var canonical strings.Builder
	for _, part := range []string{req.Method, escape(req.URL.Path, true), question(req.URL.Query())} {
		_, _ = canonical.WriteString(part + "\n")
	}
	for _, name := range names {
		_, _ = canonical.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")
	_, _ = canonical.WriteString("\n" + signed + "\n" + digest(body))
	scope := day + "/" + s.region + "/s3/aws4_request"
	key := []byte("AWS4" + s.secret)
	for _, part := range []string{day, s.region, "s3", "aws4_request"} {
		key = mac(key, part)
	}
	signature := hex.EncodeToString(mac(key, strings.Join([]string{algorithm, at, scope, digest([]byte(canonical.String()))}, "\n")))
	req.Header.Set("Authorization", algorithm+" Credential="+s.access+"/"+scope+",SignedHeaders="+signed+",Signature="+signature)
}

// escape leaves only what the signature leaves, and slashes within a path.
func escape(text string, path bool) string {
	var out strings.Builder
	for _, c := range []byte(text) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || path && c == '/' {
			_ = out.WriteByte(c)
			continue
		}
		_, _ = out.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return out.String()
}

// question writes a query as it is signed. The request carries the same text.
func question(values url.Values) string {
	var parts []string
	for name, all := range values {
		for _, value := range all {
			parts = append(parts, escape(name, false)+"="+escape(value, false))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}
