package s3store

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The four examples that AWS publishes for a payload in a single chunk, with its
// own sample credentials: Amazon S3 API Reference, "Signature Calculations for
// the Authorization Header: Transferring Payload in a Single Chunk (AWS
// Signature Version 4)",
// https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-header-based-auth.html
var (
	awsSigner = signer{"AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1"}
	awsNow    = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
)

const awsHost = "https://examplebucket.s3.amazonaws.com"

var awsExamples = []struct {
	name, method, target, body, signed, signature string
	headers                                       map[string]string
}{
	{"GET Object", "GET", "/test.txt", "", "host;range;x-amz-content-sha256;x-amz-date",
		"f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41", map[string]string{"Range": "bytes=0-9"}},
	{"PUT Object", "PUT", "/test%24file.text", "Welcome to Amazon S3.", "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
		"98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd", map[string]string{"Date": "Fri, 24 May 2013 00:00:00 GMT", "X-Amz-Storage-Class": "REDUCED_REDUNDANCY"}},
	{"GET Bucket Lifecycle", "GET", "/?lifecycle=", "", "host;x-amz-content-sha256;x-amz-date",
		"fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543", nil},
	{"Get Bucket (List Objects)", "GET", "/?max-keys=2&prefix=J", "", "host;x-amz-content-sha256;x-amz-date",
		"34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7", nil},
}

func TestSignatureOfAWS(t *testing.T) {
	for _, tc := range awsExamples {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, awsHost+tc.target, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range tc.headers {
			req.Header.Set(name, value)
		}
		// Another zone and a fraction of a second are the same moment.
		awsSigner.sign(req, []byte(tc.body), awsNow.Add(time.Millisecond).In(time.FixedZone("east", 9*3600)))
		want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,SignedHeaders=" + tc.signed + ",Signature=" + tc.signature
		if got := req.Header.Get("Authorization"); got != want {
			t.Errorf("%s\n%s\n%s", tc.name, got, want)
		}
	}
}

func TestSignatureCoversTheRequest(t *testing.T) {
	sign := func(change func(*http.Request), body string, s signer, at time.Time) string {
		req, err := http.NewRequestWithContext(t.Context(), "PUT", awsHost+"/a/b?x=1&x=2", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header["X-Two"] = []string{" one ", "two"}
		change(req)
		s.sign(req, []byte(body), at)
		_, out, _ := strings.Cut(req.Header.Get("Authorization"), "Signature=")
		return out
	}
	same := func(*http.Request) {}
	seen := map[string]string{sign(same, "", awsSigner, awsNow): "the request itself"}
	other := func(change func(*signer)) signer {
		s := awsSigner
		change(&s)
		return s
	}
	for name, got := range map[string]string{
		"method": sign(func(r *http.Request) { r.Method = "GET" }, "", awsSigner, awsNow),
		"path":   sign(func(r *http.Request) { r.URL.Path = "/a/c" }, "", awsSigner, awsNow),
		"query":  sign(func(r *http.Request) { r.URL.RawQuery = "x=1&x=3" }, "", awsSigner, awsNow),
		"host":   sign(func(r *http.Request) { r.URL.Host = "other.example.test" }, "", awsSigner, awsNow),
		"header": sign(func(r *http.Request) { r.Header.Set("X-Two", "one") }, "", awsSigner, awsNow),
		"body":   sign(same, "x", awsSigner, awsNow),
		"moment": sign(same, "", awsSigner, awsNow.Add(time.Second)),
		"region": sign(same, "", other(func(s *signer) { s.region = "eu-west-1" }), awsNow),
		"secret": sign(same, "", other(func(s *signer) { s.secret += "x" }), awsNow),
	} {
		if before, used := seen[got]; used || len(got) != 64 {
			t.Error(name, "has the signature of", before)
		}
		seen[got] = name
	}
	if sign(func(r *http.Request) { r.URL.RawQuery = "x=2&x=1" }, "", awsSigner, awsNow) != sign(same, "", awsSigner, awsNow) {
		t.Error("the order of a query counts")
	}
}

func TestEscape(t *testing.T) {
	const kept = "azAZ09-_.~"
	if got := escape(kept+"/ +$&é", true); got != kept+"/%20%2B%24%26%C3%A9" {
		t.Error(got)
	}
	if got := escape("a/b", false); got != "a%2Fb" {
		t.Error(got)
	}
}
