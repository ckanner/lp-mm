package sumsub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// office answers in the documented shapes, from this test only. It proves what the
// adapter does with them, and nothing about the real provider.
type office struct {
	t                     *testing.T
	token, secret, signer string

	mu      sync.Mutex
	at      time.Time
	levels  string
	people  map[string]*record // By our number.
	seen    []string           // Method and path of each request.
	bodies  [][]byte
	lose    string // The answer to the next request that begins so is lost.
	undone  bool   // And it has no effect.
	replies map[string]reply
}

type reply struct {
	status int
	body   string
	header map[string]string
}

type record struct {
	unlabelled   bool // The provider leaves the level out.
	id, request  string
	level        string // The one that everybody asks for if it is missing here.
	deleted      bool
	status, kind string
	result       string
	images       []image
	reviewed     time.Time
}

type image struct {
	name, meta, sum string
	off             bool
}

const (
	levelName = "individual review"
	created   = "2026-12-24 05:05:14"
)

// full is a level that asks for all this adapter can send.
const full = `{"idDocSetType":"IDENTITY","types":["PASSPORT","ID_CARD"],"videoRequired":"disabled"},{"idDocSetType":"SELFIE","types":["SELFIE"],"videoRequired":"disabled"},` +
	`{"idDocSetType":"PROOF_OF_RESIDENCE","types":["UTILITY_BILL"]},{"idDocSetType":"APPLICANT_DATA","fields":[{"name":"firstName","required":true},{"name":"placeOfBirth","required":false}]}`

// small asks for no address.
const small = `{"idDocSetType":"IDENTITY","types":["PASSPORT"]},{"idDocSetType":"SELFIE","types":["SELFIE"]},{"idDocSetType":"APPLICANT_DATA","fields":[{"name":"dob","required":true}]}`

func levels(sets string) string {
	return fmt.Sprintf(`{"list":{"items":[{"name":"other","applicantType":"company"},{"name":%q,"applicantType":"individual","type":"standalone","requiredIdDocs":{"docSets":[%s]}}],"totalItems":2}}`, levelName, sets)
}

func open(t *testing.T, change func(*Config)) (*Adapter, *office) {
	t.Helper()
	o := &office{t: t, token: "sbx:" + strings.Repeat("a", 24) + "." + strings.Repeat("b", 24), secret: strings.Repeat("s", 32), signer: strings.Repeat("w", 32),
		at: time.Date(2026, 12, 24, 5, 5, 10, 0, time.UTC), levels: levels(full), people: map[string]*record{}, replies: map[string]reply{}}
	server := httptest.NewServer(o)
	t.Cleanup(server.Close)
	cfg := Config{Environment: "sandbox", Token: ports.NewSecret(o.token), Secret: ports.NewSecret(o.secret), Level: levelName, Webhooks: []ports.Secret{ports.NewSecret(o.signer)},
		Now: o.now, Wait: func(_ context.Context, d time.Duration) { o.pass(d) }}
	if change != nil {
		change(&cfg)
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.base = server.URL
	return a, o
}

func (o *office) now() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.at
}

func (o *office) pass(d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.at = o.at.Add(d)
}

func (o *office) answer(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (o *office) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	line := r.Method + " " + r.URL.RequestURI()
	o.seen, o.bodies = append(o.seen, line), append(o.bodies, body)
	mac := hmac.New(sha256.New, []byte(o.secret))
	_, _ = mac.Write([]byte(r.Header.Get("X-App-Access-Ts") + line[:len(r.Method)] + r.URL.RequestURI() + string(body)))
	ts, err := strconv.ParseInt(r.Header.Get("X-App-Access-Ts"), 10, 64)
	if err != nil || ts != o.at.Unix() || r.Header.Get("X-App-Token") != o.token || r.Header.Get("X-App-Access-Sig") != hex.EncodeToString(mac.Sum(nil)) {
		o.answer(w, 401, `{"code":401,"errorCode":4003,"errorName":"app-token-signature-mismatch"}`)
		return
	}
	for _, prefix := range slices.Sorted(maps.Keys(o.replies)) {
		if strings.HasPrefix(line, prefix) {
			for name, value := range o.replies[prefix].header {
				w.Header().Set(name, value)
			}
			o.answer(w, o.replies[prefix].status, o.replies[prefix].body)
			return
		}
	}
	lost := o.lose != "" && strings.HasPrefix(line, o.lose)
	if lost {
		o.lose = ""
	}
	status, text := 0, ""
	if !lost || !o.undone {
		status, text = o.serve(r, line, body)
	}
	if lost {
		status, text = 502, "<html>"
	}
	o.answer(w, status, text)
}

func (o *office) serve(r *http.Request, line string, body []byte) (int, string) {
	path := r.URL.Path
	if line == "GET /resources/applicants/-/levels" {
		return 200, o.levels
	}
	if request, ok := strings.CutPrefix(path, "/resources/applicants/-/byExternalUserId/"); ok && r.Method == "GET" {
		if p := o.people[request]; p != nil {
			return 200, `{"exists":true,"applicant":` + p.view() + "}"
		}
		return 200, `{"exists":false}`
	}
	if line == "POST /resources/applicants?levelName=individual+review" {
		var in struct{ ExternalUserID string }
		_ = json.Unmarshal(body, &in)
		if o.people[in.ExternalUserID] != nil {
			return 409, `{"code":409,"description":"Applicant with external user id already exists"}`
		}
		p := &record{id: fmt.Sprintf("65d8b8%d", len(o.people)), request: in.ExternalUserID, status: "init", kind: "individual"}
		o.people[p.request] = p
		return 201, p.view()
	}
	for _, p := range o.people {
		end, ok := strings.CutPrefix(path, "/resources/applicants/"+p.id)
		switch {
		case !ok:
		case r.Method == "GET" && end == "/metadata/resources":
			return 200, p.gallery()
		case r.Method == "POST" && end == "/info/idDoc":
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			file, head, err := r.FormFile("content")
			if err != nil || len(r.MultipartForm.Value) != 1 {
				return 400, "{}"
			}
			content, _ := io.ReadAll(file)
			p.images = append(p.images, image{head.Filename, r.FormValue("metadata"), fmt.Sprintf("%x", sha256.Sum256(content)), false})
			return 200, "{}"
		case r.Method == "POST" && end == "/status/pending":
			if p.status != "init" {
				return 409, "{}"
			}
			p.status, p.reviewed = "pending", o.at
			return 200, `{"ok":1}`
		}
	}
	return 404, "{}"
}

func (p *record) view() string {
	level := cmp.Or(p.level, levelName)
	if p.unlabelled {
		level = ""
	}
	return fmt.Sprintf(`{"id":%q,"createdAt":%q,"externalUserId":%q,"deleted":%t,"type":%q,"info":{"firstName":"Ada"},"review":{"levelName":%q,"createDate":%q,"reviewDate":%q,"reviewResult":{%s},"reviewStatus":%q}}`,
		p.id, created, p.request, p.deleted, p.kind, level, p.stamp(), p.stamp(), p.result, p.status)
}

func (p *record) stamp() string { return p.reviewed.Format("2006-01-02 15:04:05-0700") }

func (p *record) gallery() string {
	var items []string
	for i, m := range p.images {
		items = append(items, fmt.Sprintf(`{"id":"%d","fileMetadata":{"fileName":%q},"idDocDef":%s,"deactivated":%t}`, i, m.name, m.meta, m.off))
	}
	return fmt.Sprintf(`{"items":[%s],"totalItems":%d}`, strings.Join(items, ","), len(items))
}

// secrets must never leave: the internal review keeps them.
var secrets = map[string]string{"ssn": "078-05-1120", "chinaIdNumber": "110101190001010009", "phoneNumber": "+15555550100", "email": "ada@example.test", "wealthSource": "WEALTH-SALARY", "politicallyExposed": "PEP-NO"}

var papers = map[string][]byte{"DOC-PASS": []byte("synthetic passport"), "DOC-SELF": []byte("synthetic selfie"), "DOC-BILL": []byte("synthetic bill"), "DOC-RICH": []byte("synthetic wealth"), "DOC-IDC": []byte("synthetic card")}

func submission() kyc.Submission {
	in := kyc.Submission{RequestID: "A1:1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: levelName, Fields: map[string]ports.Secret{},
		Hold: func(context.Context, string) error { return nil },
		Open: func(_ context.Context, id string) ([]byte, error) { return slices.Clone(papers[id]), nil }}
	for name, value := range map[string]string{"firstName": "Ada", "middleName": "Byron", "lastName": "Example", "birthDate": "1990-01-02", "gender": "FEMALE", "nationality": "GB",
		"residenceCountry": "US", "passportNumber": "P0000001", "idIssuingCountry": "DE", "street": "1 Test Street", "city": "Testville", "state": "CA", "postalCode": "00001"} {
		in.Fields[name] = ports.NewSecret(value)
	}
	for name, value := range secrets {
		in.Fields[name] = ports.NewSecret(value)
	}
	for _, d := range []kyc.Document{{DocumentID: "DOC-RICH", Slot: "wealthProof", MediaType: "image/png"}, {DocumentID: "DOC-IDC", Slot: "chinaIdFront", MediaType: "image/png"},
		{DocumentID: "DOC-PASS", Slot: "passport", MediaType: "image/jpeg"}, {DocumentID: "DOC-SELF", Slot: "selfieWithNote", MediaType: "image/png"}, {DocumentID: "DOC-BILL", Slot: "addressProof", MediaType: "application/pdf"}} {
		d.SHA256 = fmt.Sprintf("%x", sha256.Sum256(papers[d.DocumentID]))
		in.Documents = append(in.Documents, d)
	}
	return in
}

// asked is the request of submission, with or without the number of the provider.
func asked(ref string) kyc.Review {
	return kyc.Review{RequestID: "A1:1", VendorRef: ref, Level: levelName}
}

// sent counts the requests that begin so.
func (o *office) sent(prefix string) (n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, line := range o.seen {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (o *office) callback(alg, body string) ports.SignedPayload {
	mac := hmac.New(algorithms[alg], []byte(o.signer))
	_, _ = mac.Write([]byte(body))
	return ports.SignedPayload{Provider: Provider, Signature: hex.EncodeToString(mac.Sum(nil)), Headers: map[string]string{AlgorithmHeader: alg}, RawBody: []byte(body)}
}
