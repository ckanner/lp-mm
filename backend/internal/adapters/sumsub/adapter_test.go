package sumsub

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
)

const lookup = "GET /resources/applicants/-/byExternalUserId/"

func TestContract(t *testing.T) {
	a, o := open(t, nil)
	porttest.KYC{
		Webhooks: porttest.Webhooks{Ageless: true,
			Event: func() ports.SignedPayload {
				p := o.people["A1:1"]
				return o.callback("HMAC_SHA256_HEX", fmt.Sprintf(`{"applicantId":%q,"applicantType":"individual","externalUserId":"A1:1","type":"applicantReviewed","levelName":%q,"sandboxMode":true,"reviewStatus":"completed","reviewResult":{"reviewAnswer":"GREEN"},"createdAtMs":%q}`,
					p.id, levelName, p.reviewed.Format("2006-01-02 15:04:05.000")))
			},
			Garbled: func() ports.SignedPayload { return o.callback("HMAC_SHA512_HEX", "[") }},
		Provider: a, Submission: submission(),
		Fail: func(call string, executed bool) {
			o.lose, o.undone = map[string]string{porttest.Submit: "POST ", porttest.Query: lookup}[call], !executed
		},
		Decide: func(ref string) error {
			for _, p := range o.people {
				if p.id == ref {
					p.status, p.result, p.reviewed = "completed", `"reviewAnswer":"GREEN"`, o.at
				}
			}
			return nil
		},
	}.Run(t.Context(), t)
	if len(o.people) != 2 {
		t.Fatal("another applicant was opened", len(o.people))
	}
	for request, p := range o.people {
		if len(p.images) != 3 {
			t.Fatal("a document was sent twice or not at all", request, p.images)
		}
	}
	for _, body := range o.bodies {
		for name, value := range secrets {
			if strings.Contains(string(body), value) {
				t.Fatal("this stays with the internal review", name)
			}
		}
	}
}

func TestSubmission(t *testing.T) {
	a, o := open(t, nil)
	out, err := a.SubmitApplication(t.Context(), submission())
	if err != nil || out != (kyc.VendorReceipt{RequestID: "A1:1", VendorRef: "65d8b80", Filed: true, At: time.Date(2026, 12, 24, 5, 5, 14, 0, time.UTC)}) {
		t.Fatal(out, err)
	}
	want := []string{lookup + "A1:1", "GET /resources/applicants/-/levels", "POST /resources/applicants?levelName=individual+review", "POST /resources/applicants/65d8b80/info/idDoc",
		"POST /resources/applicants/65d8b80/info/idDoc", "POST /resources/applicants/65d8b80/info/idDoc", "POST /resources/applicants/65d8b80/status/pending"}
	if !slices.Equal(o.seen, want) {
		t.Fatal(o.seen)
	}
	if got := string(o.bodies[2]); got != `{"externalUserId":"A1:1","type":"individual","fixedInfo":{"firstName":"Ada","middleName":"Byron","lastName":"Example","dob":"1990-01-02","gender":"F","nationality":"GBR","residenceCountry":"USA",`+
		`"addresses":[{"street":"1 Test Street","town":"Testville","state":"CA","postCode":"00001","country":"USA"}]}}` {
		t.Fatal(got)
	}
	sum := func(id string) string { return fmt.Sprintf("%x", sha256.Sum256(papers[id])) }
	if got := o.people["A1:1"].images; !slices.Equal(got, []image{{"DOC-PASS.jpg", `{"idDocType":"PASSPORT","country":"DEU","number":"P0000001"}`, sum("DOC-PASS"), false},
		{"DOC-SELF.png", `{"idDocType":"SELFIE","country":"DEU"}`, sum("DOC-SELF"), false}, {"DOC-BILL.pdf", `{"idDocType":"UTILITY_BILL","country":"USA"}`, sum("DOC-BILL"), false}}) {
		t.Fatal(got)
	}

	// A level that does not ask for the address does not get it.
	a, o = open(t, nil)
	o.levels = levels(small)
	if _, err = a.SubmitApplication(t.Context(), submission()); err != nil || len(o.people["A1:1"].images) != 2 || strings.Contains(string(slices.Concat(o.bodies...)), "Test Street") {
		t.Fatal("more was sent than the level asks for", err)
	}
	n := len(o.seen)
	if again, err := a.SubmitApplication(t.Context(), submission()); err != nil || !again.Filed || len(o.seen) != n+1 {
		t.Fatal("a review that runs was touched", again, err)
	}
}

// watched keeps the very bytes of each document that leaves.
type watched struct{ sent *[][]byte }

func (w watched) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/info/idDoc") {
		body, _ := r.GetBody()
		_, _ = body.(io.WriterTo).WriteTo(w)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (w watched) Write(b []byte) (int, error) {
	*w.sent = append(*w.sent, b)
	return len(b), nil
}

// TestCleared keeps every buffer that Open has given away, and those that were sent.
func TestCleared(t *testing.T) {
	a, _ := open(t, nil)
	in, given := submission(), [][]byte{}
	a.http.Transport = watched{&given}
	in.Open = func(_ context.Context, id string) ([]byte, error) {
		b := slices.Clone(papers[id])
		given = append(given, b)
		return b, nil
	}
	if _, err := a.SubmitApplication(t.Context(), in); err != nil || len(given) != 6 {
		t.Fatal(err, len(given))
	}
	for _, b := range given {
		if slices.ContainsFunc(b, func(c byte) bool { return c != 0 }) {
			t.Fatal("a document stays in memory")
		}
	}
}

func trouble(t *testing.T, err error, want kyc.Trouble) {
	t.Helper()
	got, ok := errors.AsType[kyc.Trouble](err)
	if !ok || got != want {
		t.Errorf("got %#v, want %#v", err, want)
	}
}

// begun is an applicant that an earlier attempt has left behind.
func begun(o *office) *record {
	p := &record{id: "65d8b80", request: "A1:1", status: "init", kind: "individual"}
	o.people[p.request] = p
	return p
}

func TestResumed(t *testing.T) {
	stop := errors.New("no store")
	const upload, pending = "POST /resources/applicants/65d8b80/info/idDoc", "POST /resources/applicants/65d8b80/status/pending"
	for name, c := range map[string]struct {
		before func(*office, *kyc.Submission)
		want   error
		posts  int
	}{
		"nothing there": {func(*office, *kyc.Submission) {}, nil, 5},
		"empty one":     {func(o *office, _ *kyc.Submission) { begun(o) }, nil, 4},
		"one image": {func(o *office, in *kyc.Submission) {
			begun(o).images, in.VendorRef = []image{{name: "DOC-SELF.png", meta: "{}"}}, "65d8b80"
		}, nil, 3},
		"image of a person": {func(o *office, _ *kyc.Submission) { begun(o).images = []image{{name: "scan.png", meta: "{}"}} }, kyc.Trouble{Code: "IMAGE_UNKNOWN"}, 0},
		"image set aside": {func(o *office, _ *kyc.Submission) {
			begun(o).images = []image{{name: "DOC-SELF.png", meta: "{}", off: true}}
		}, kyc.Trouble{Code: "IMAGE_REFUSED"}, 0},
		"half a list": {func(o *office, _ *kyc.Submission) {
			begun(o)
			o.replies["GET /resources/applicants/65d8b80/metadata"] = reply{200, `{"items":[],"totalItems":1}`, nil}
		}, kyc.Trouble{Code: "IMAGE_UNKNOWN"}, 0},
		"no list": {func(o *office, _ *kyc.Submission) {
			begun(o)
			o.replies["GET /resources/applicants/65d8b80/metadata"] = reply{500, "", nil}
		}, ports.ErrUpstream, 0},
		"deleted":         {func(o *office, _ *kyc.Submission) { begun(o).deleted = true }, kyc.Trouble{Code: "APPLICANT_DELETED"}, 0},
		"lost number":     {func(_ *office, in *kyc.Submission) { in.VendorRef = "65d8b80" }, kyc.ErrHidden, 0},
		"not ours to see": {func(o *office, _ *kyc.Submission) { o.replies[lookup] = reply{404, `{"code":404}`, nil} }, kyc.ErrHidden, 0},
		"empty answer":    {func(o *office, _ *kyc.Submission) { o.replies[lookup] = reply{200, "{}", nil} }, ports.ErrUpstream, 0},
		"no answer":       {func(o *office, _ *kyc.Submission) { o.replies[lookup] = reply{200, "null", nil} }, ports.ErrUpstream, 0},
		"no word of it":   {func(o *office, _ *kyc.Submission) { o.replies[lookup] = reply{200, `{"exists":null}`, nil} }, ports.ErrUpstream, 0},
		"error as answer": {func(o *office, _ *kyc.Submission) {
			o.replies[lookup] = reply{200, `{"code":500,"description":"Ada Example","errorCode":1}`, nil}
		}, ports.ErrUpstream, 0},
		"there and not there": {func(o *office, _ *kyc.Submission) {
			o.replies[lookup] = reply{200, `{"exists":false,"applicant":` + begun(o).view() + "}", nil}
		}, ports.ErrUpstream, 0},
		"approved elsewhere": {func(o *office, _ *kyc.Submission) {
			p := begun(o)
			p.level, p.status, p.result = "another level", "completed", `"reviewAnswer":"GREEN"`
		}, kyc.ErrLevel, 0},
		"begun elsewhere":  {func(o *office, in *kyc.Submission) { begun(o).level, in.VendorRef = "another level", "65d8b80" }, kyc.ErrLevel, 0},
		"at a blank level": {func(o *office, _ *kyc.Submission) { begun(o).level = " " }, kyc.ErrLevel, 0},
		"without a level":  {func(o *office, _ *kyc.Submission) { begun(o).unlabelled = true }, ports.ErrUpstream, 0},
		"opened elsewhere": {func(o *office, _ *kyc.Submission) {
			o.replies["POST /resources/applicants?"] = reply{201, (&record{id: "65d8b80", request: "A1:1", kind: "individual", level: "another level"}).view(), nil}
		}, kyc.ErrLevel, 1},
		"opened without a level": {func(o *office, _ *kyc.Submission) {
			begun(o)
			o.replies[lookup] = reply{200, `{"exists":false}`, nil}
			o.replies["POST /resources/applicants?"] = reply{201, `{"id":"65d8b80","externalUserId":"A1:1","type":"individual"}`, nil}
		}, nil, 5},
		"list of nothing": {func(o *office, _ *kyc.Submission) {
			begun(o)
			o.replies["GET /resources/applicants/65d8b80/metadata"] = reply{200, `{"totalItems":0}`, nil}
		}, ports.ErrUpstream, 0},
		"another number": {func(o *office, in *kyc.Submission) { begun(o); in.VendorRef = "65d8b81" }, ports.ErrConflict, 0},
		"new status":     {func(o *office, _ *kyc.Submission) { begun(o).status = "paused" }, ports.ErrUpstream, 0},
		"a company":      {func(o *office, _ *kyc.Submission) { begun(o).kind = "company" }, ports.ErrUpstream, 0},
		"no level":       {func(o *office, _ *kyc.Submission) { o.levels = "{}" }, kyc.Trouble{Code: "LEVEL_MISSING", Again: true, Channel: true}, 0},
		"no country":     {func(_ *office, in *kyc.Submission) { in.Fields["nationality"] = ports.NewSecret("XX") }, kyc.Trouble{Code: "UNTRANSLATABLE"}, 0},
		"a business":     {func(_ *office, in *kyc.Submission) { in.ApplicantType = "BUSINESS" }, kyc.Trouble{Code: "TYPE_UNSUPPORTED"}, 0},
		"no version":     {func(_ *office, in *kyc.Submission) { in.RequestID = "A1" }, ports.ErrInvalid, 0},
		"created twice":  {func(o *office, _ *kyc.Submission) { o.replies["POST /resources/applicants?"] = reply{409, "{}", nil} }, kyc.Trouble{Code: "ALREADY_THERE", Again: true}, 1},
		"not created": {func(o *office, _ *kyc.Submission) {
			o.replies["POST /resources/applicants?"] = reply{400, `{"description":"Ada Example"}`, nil}
		}, kyc.Trouble{Code: "HTTP_400"}, 1},
		"answer about nobody": {func(o *office, _ *kyc.Submission) { o.replies["POST /resources/applicants?"] = reply{201, "{}", nil} }, ports.ErrUpstream, 1},
		"no document": {func(_ *office, in *kyc.Submission) {
			in.Open = func(context.Context, string) ([]byte, error) { return nil, stop }
		}, stop, 1},
		"another document": {func(_ *office, in *kyc.Submission) {
			in.Open = func(context.Context, string) ([]byte, error) { return []byte("x"), nil }
		}, kyc.Trouble{Code: "DOCUMENT_CHANGED"}, 1},
		"same image":     {func(o *office, _ *kyc.Submission) { o.replies[upload] = reply{400, `{"errorCode":1000}`, nil} }, nil, 5},
		"refused image":  {func(o *office, _ *kyc.Submission) { o.replies[upload] = reply{400, `{"errorCode":1004}`, nil} }, kyc.Trouble{Code: "HTTP_400_1004"}, 2},
		"lost image":     {func(o *office, _ *kyc.Submission) { o.replies[upload] = reply{503, "", nil} }, ports.ErrUpstream, 2},
		"refused review": {func(o *office, _ *kyc.Submission) { o.replies[pending] = reply{409, `{"errorCode":3000}`, nil} }, kyc.Trouble{Code: "HTTP_409_3000"}, 5},
		"lost review":    {func(o *office, _ *kyc.Submission) { o.replies[pending] = reply{502, "", nil} }, ports.ErrUpstream, 5},
	} {
		t.Run(name, func(t *testing.T) {
			a, o := open(t, nil)
			in := submission()
			c.before(o, &in)
			out, err := a.SubmitApplication(t.Context(), in)
			if !errors.Is(err, c.want) || (err == nil) != out.Filed || err != nil && out != (kyc.VendorReceipt{}) || o.sent("POST ") != c.posts {
				t.Fatal(out, err, o.seen)
			}
			if err != nil && strings.Contains(err.Error(), "Ada") {
				t.Fatal("the words of the provider got out", err)
			}
		})
	}
}

// TestLevelOfRequest goes on with a request that was sent before the account got
// another level in its settings.
func TestLevelOfRequest(t *testing.T) {
	a, o := open(t, func(c *Config) { c.Level = "new level" })
	begun(o)
	if out, err := a.SubmitApplication(t.Context(), submission()); err != nil || !out.Filed || o.sent("POST /resources/applicants?") != 0 {
		t.Fatal("the older request was not finished at its own level", out, err)
	}
	p := o.people["A1:1"]
	p.status, p.result = "completed", `"reviewAnswer":"GREEN"`
	if got, err := a.QueryStatus(t.Context(), asked(p.id)); err != nil || got.State != kyc.Approved || got.Level != levelName {
		t.Fatal(got, err)
	}
	p.level = "new level"
	if got, err := a.QueryStatus(t.Context(), asked(p.id)); !errors.Is(err, kyc.ErrLevel) || got.State != kyc.Unknown {
		t.Fatal("the settings of today are not what was asked for", got, err)
	}
	// Without any level it is no answer at all, and certainly not another level.
	p.unlabelled = true
	if got, err := a.QueryStatus(t.Context(), asked(p.id)); !errors.Is(err, ports.ErrUpstream) || errors.Is(err, kyc.ErrLevel) || got.State != kyc.Unknown {
		t.Fatal(got, err)
	}
	if got, err := a.FindReview(t.Context(), asked("")); !errors.Is(err, ports.ErrUpstream) || errors.Is(err, kyc.ErrLevel) || got.Filed {
		t.Fatal(got, err)
	}
	// It never arrived. Then it goes out as it was meant.
	delete(o.people, "A1:1")
	if out, err := a.SubmitApplication(t.Context(), submission()); err != nil || !out.Filed || o.sent("POST /resources/applicants?levelName=individual+review") != 1 {
		t.Fatal("sent for the level of today", out, err)
	}
	// Its level is gone. That stops this one request and no other.
	delete(o.people, "A1:1")
	o.levels = strings.Replace(levels(full), levelName, "new level", 1)
	_, err := a.SubmitApplication(t.Context(), submission())
	trouble(t, err, kyc.Trouble{Code: "LEVEL_MISSING"})
	o.levels = strings.Replace(levels(full), "standalone", "module", 1)
	_, err = a.SubmitApplication(t.Context(), submission())
	trouble(t, err, kyc.Trouble{Code: "LEVEL_UNSUITABLE"})
	in := submission()
	in.Level = "new level"
	o.levels = levels(full)
	_, err = a.SubmitApplication(t.Context(), in)
	trouble(t, err, kyc.Trouble{Code: "LEVEL_MISSING", Again: true, Channel: true})
}

// TestHeld takes the request away before each step. From then on nothing leaves.
func TestHeld(t *testing.T) {
	gone := errors.New("somebody else has it")
	for name, before := range map[string]func(*office){"new": func(*office) {}, "begun": func(o *office) { begun(o) }} {
		for last := 1; ; last++ {
			a, o := open(t, nil)
			before(o)
			in, asked, sent := submission(), 0, 0
			in.Hold = func(context.Context, string) error {
				if asked++; asked < last {
					return nil
				}
				sent = o.sent("")
				return gone
			}
			_, err := a.SubmitApplication(t.Context(), in)
			if err == nil && asked == last-1 && last > 6 {
				break
			}
			if !errors.Is(err, gone) || asked != last || o.sent("") != sent {
				t.Fatal(name, last, err, o.seen)
			}
		}
	}
	if text := (refusal{409, 3000}).Error(); text != "the provider refused the request: HTTP_409_3000" {
		t.Fatal(text)
	}
}

// TestRunning refuses the last request because the review runs already.
func TestRunning(t *testing.T) {
	for name, c := range map[string]struct {
		status string
		lookup reply
		want   error
	}{"runs": {status: "queued"}, "strange": {status: "paused", want: ports.ErrUpstream}, "silent": {status: "queued", lookup: reply{500, "", nil}, want: ports.ErrUpstream}} {
		a, o := open(t, nil)
		in, last := submission(), 0
		in.Hold = func(context.Context, string) error {
			// The one before the last request: another process was faster.
			if last++; last == 7 {
				o.people["A1:1"].status = c.status
				if c.lookup.status != 0 {
					o.replies[lookup] = c.lookup
				}
			}
			return nil
		}
		if out, err := a.SubmitApplication(t.Context(), in); !errors.Is(err, c.want) || out.Filed != (c.want == nil) || last != 8 {
			t.Error(name, out, err, last)
		}
	}
}

func TestLevels(t *testing.T) {
	a, o := open(t, nil)
	set := func(from, to string) string { return levels(strings.Replace(full, from, to, 1)) }
	for name, c := range map[string]struct{ levels, want string }{
		"full":                      {levels(full), ""},
		"small":                     {levels(small), ""},
		"no type":                   {strings.Replace(levels(small), `"type":"standalone",`, "", 1), ""},
		"other name":                {strings.Replace(levels(full), levelName, "x", 1), "LEVEL_MISSING"},
		"module":                    {strings.Replace(levels(full), "standalone", "module", 1), "LEVEL_UNSUITABLE"},
		"company":                   {strings.Replace(levels(full), `"individual"`, `"company"`, 1), "LEVEL_UNSUITABLE"},
		"no passport":               {set(`"PASSPORT",`, ""), "LEVEL_UNSUITABLE"},
		"camera":                    {set(`"types":["SELFIE"]`, `"types":["SELFIE"],"captureParams":{"inputType":"cameraStream"}`), "LEVEL_UNSUITABLE"},
		"living person, new":        {set(`"types":["SELFIE"]`, `"types":["SELFIE"],"captureParams":{"inputType":"liveness"}`), "LEVEL_UNSUITABLE"},
		"photographed, new":         {set(`"videoRequired":"disabled"`, `"captureParams":{"inputType":"docapture"}`), "LEVEL_UNSUITABLE"},
		"unheard way":               {set(`"types":["SELFIE"]`, `"types":["SELFIE"],"captureParams":{"inputType":"other"}`), "LEVEL_UNSUITABLE"},
		"uploaded":                  {set(`"types":["SELFIE"]`, `"types":["SELFIE"],"captureParams":{"inputType":"fileUpload"}`), ""},
		"living person":             {set(`"types":["SELFIE"],"videoRequired":"disabled"`, `"types":["SELFIE"],"videoRequired":"passiveLiveness"`), "LEVEL_UNSUITABLE"},
		"photographed passport":     {set(`"videoRequired":"disabled"`, `"videoRequired":"docapture"`), "LEVEL_UNSUITABLE"},
		"telephone":                 {set(`"idDocSetType":"PROOF_OF_RESIDENCE"`, `"idDocSetType":"PHONE_VERIFICATION"`), "LEVEL_UNSUITABLE"},
		"second identity":           {set(`"idDocSetType":"PROOF_OF_RESIDENCE","types":["UTILITY_BILL"]`, `"idDocSetType":"IDENTITY","types":["PASSPORT"]`), "LEVEL_UNSUITABLE"},
		"field that stays here":     {set(`"placeOfBirth","required":false`, `"ssn","required":true`), "LEVEL_UNSUITABLE"},
		"custom field":              {set(`"idDocSetType":"APPLICANT_DATA"`, `"idDocSetType":"APPLICANT_DATA","customFields":[{"name":"wealth","required":true}]`), "LEVEL_UNSUITABLE"},
		"no selfie":                 {levels(strings.Replace(small, `{"idDocSetType":"SELFIE","types":["SELFIE"]},`, "", 1)), "LEVEL_UNSUITABLE"},
		"passport of somebody else": {levels(strings.Split(small, `,{"idDocSetType":"APPLICANT_DATA"`)[0]), "LEVEL_UNSUITABLE"},
		"only data":                 {levels(`{"idDocSetType":"APPLICANT_DATA"}`), "LEVEL_UNSUITABLE"},
	} {
		o.levels = c.levels
		err := a.Ready(t.Context())
		if c.want == "" && err != nil {
			t.Error(name, err)
		}
		if c.want != "" {
			trouble(t, err, kyc.Trouble{Code: c.want, Again: true, Channel: true})
		}
	}
	if o.sent("") != o.sent("GET /resources/applicants/-/levels") {
		t.Fatal("a check of the account has touched an applicant")
	}
	// An address field without a proof.
	var one level
	if err := json.Unmarshal([]byte(`{"applicantType":"individual","requiredIdDocs":{"docSets":[`+strings.Replace(small, "dob", "town", 1)+"]}}"), &one); err != nil {
		t.Fatal(err)
	}
	if got, ok := one.scope(); !ok || got != (scope{address: true}) {
		t.Fatal(got, ok)
	}
}

func TestAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		reply reply
		want  error
	}{
		"refused token": {reply{401, `{"errorCode":4001,"description":"Ada"}`, nil}, kyc.Trouble{Code: "CREDENTIALS", Again: true, Channel: true}},
		"clock":         {reply{401, `{"errorCode":4004}`, nil}, kyc.Trouble{Code: "CLOCK_SKEW", Again: true, Channel: true}},
		"rights":        {reply{403, "<html>", nil}, kyc.Trouble{Code: "ACCESS_DENIED", Again: true, Channel: true}},
		"busy":          {reply{429, "", map[string]string{"Retry-After": "7"}}, kyc.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: 7 * time.Second}},
		"busy for long": {reply{429, "", map[string]string{"Retry-After": "7200"}}, kyc.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: 5 * time.Minute}},
		"just busy":     {reply{429, "", map[string]string{"Retry-After": "soon"}}, kyc.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: 40 * time.Second}},
		"refused":       {reply{404, `{"errorCode":12}`, nil}, kyc.Trouble{Code: "HTTP_404_12"}},
		"slow":          {reply{408, "", nil}, ports.ErrUpstream},
		"broken":        {reply{500, "", nil}, ports.ErrUpstream},
		"moved":         {reply{302, "", map[string]string{"Location": "/resources/applicants/-/levels"}}, ports.ErrUpstream},
		"no JSON":       {reply{200, "<html>", nil}, ports.ErrUpstream},
		"endless":       {reply{200, "{}" + strings.Repeat(" ", largest), nil}, ports.ErrUpstream},
		"short body":    {reply{200, "{", map[string]string{"Content-Length": "9"}}, ports.ErrUnknown},
	} {
		a, o := open(t, nil)
		o.replies["GET "] = c.reply
		if err := a.Ready(t.Context()); !errors.Is(err, c.want) {
			t.Errorf("%s: %#v", name, err)
		}
		if len(o.seen) != 1 {
			t.Error(name, "was asked again", o.seen)
		}
	}
}

func TestBusy(t *testing.T) {
	a, o := open(t, nil)
	o.replies["GET "] = reply{429, "", map[string]string{"Retry-After": "7"}}
	_ = a.Ready(t.Context())
	delete(o.replies, "GET ")
	o.pass(5 * time.Second)
	trouble(t, a.Ready(t.Context()), kyc.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: 2 * time.Second})
	if len(o.seen) != 1 {
		t.Fatal("it was not left alone")
	}
	o.pass(2 * time.Second)
	if err := a.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPace(t *testing.T) {
	a, o := open(t, nil)
	start := o.now()
	for range 11 {
		if err := a.turn(t.Context(), http.MethodPost); err != nil {
			t.Fatal(err)
		}
	}
	if got := o.now().Sub(start); got != 2*time.Second {
		t.Fatal("ten more POST requests need two seconds", got)
	}
	start = o.now()
	for range 101 {
		_ = a.turn(t.Context(), http.MethodGet)
	}
	if got := o.now().Sub(start); got != 3400*time.Millisecond {
		t.Fatal(got)
	}
}

func TestTransport(t *testing.T) {
	a, err := New(Config{Environment: "sandbox", Token: ports.NewSecret("sbx:a.b"), Secret: ports.NewSecret("s"), Level: "l", Now: time.Now, Wait: func(context.Context, time.Duration) {}})
	if err != nil || a.base != "https://api.sumsub.com" {
		t.Fatal(err)
	}
	line := a.http.Transport.(*http.Transport)
	if line.Proxy != nil || line.TLSClientConfig.MinVersion < 0x0303 || line.TLSClientConfig.InsecureSkipVerify || a.http.Timeout != patience {
		t.Fatal("the way to the provider is not closed")
	}
	a, o := open(t, nil)
	a.http.Timeout = time.Nanosecond
	if err = a.Ready(t.Context()); !errors.Is(err, ports.ErrTimeout) {
		t.Fatal(err)
	}
	a, _ = open(t, nil)
	a.base = "http://127.0.0.1:1"
	if err = a.Ready(t.Context()); !errors.Is(err, ports.ErrUnknown) || errors.Is(err, ports.ErrTimeout) || strings.Contains(err.Error(), "127") {
		t.Fatal(err)
	}
	a.base = "\x7f"
	if err = a.Ready(t.Context()); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	// The string to sign, as the reference spells it out.
	req, _ := http.NewRequest(http.MethodPost, "https://api.sumsub.com/resources/accessTokens/sdk", nil)
	body := `{"ttlInSecs": 600, "userId": "johndoeID", "levelName": "basic-kyc-level"}`
	o.at = time.Unix(1607551635, 0)
	a, _ = open(t, func(c *Config) { c.Now = o.now })
	a.sign(req, []byte(body))
	mac := hmac.New(sha256.New, []byte(o.secret))
	_, _ = mac.Write([]byte("1607551635POST/resources/accessTokens/sdk" + body))
	if req.Header.Get("X-App-Access-Sig") != hex.EncodeToString(mac.Sum(nil)) || req.Header.Get("X-App-Access-Ts") != "1607551635" || req.Header.Get("X-App-Token") != o.token {
		t.Fatal(req.Header)
	}
}

func TestSettings(t *testing.T) {
	good := Config{Environment: "sandbox", Token: ports.NewSecret("sbx:a.b"), Secret: ports.NewSecret("s"), Level: "l", Now: time.Now, Wait: func(context.Context, time.Duration) {}}
	for name, change := range map[string]func(*Config){
		"environment":              func(c *Config) { c.Environment = "test" },
		"no environment":           func(c *Config) { c.Environment = "" },
		"token of production":      func(c *Config) { c.Token = ports.NewSecret("prd:a.b") },
		"sandbox token there":      func(c *Config) { c.Environment = "production" },
		"no token":                 func(c *Config) { c.Token = ports.Secret{} },
		"half a token":             func(c *Config) { c.Token = ports.NewSecret("sbx:a") },
		"token without a public":   func(c *Config) { c.Token = ports.NewSecret("sbx:.b") },
		"token without a private":  func(c *Config) { c.Token = ports.NewSecret("sbx:a.") },
		"token with a line":        func(c *Config) { c.Token = ports.NewSecret("sbx:a.b\n") },
		"no secret":                func(c *Config) { c.Secret = ports.Secret{} },
		"secret with a line":       func(c *Config) { c.Secret = ports.NewSecret("s\n") },
		"no level":                 func(c *Config) { c.Level = "" },
		"level with a space":       func(c *Config) { c.Level = "l " },
		"no clock":                 func(c *Config) { c.Now = nil },
		"no pause":                 func(c *Config) { c.Wait = nil },
		"empty secret of webhooks": func(c *Config) { c.Webhooks = []ports.Secret{{}} },
	} {
		bad := good
		change(&bad)
		if a, err := New(bad); a != nil || !errors.Is(err, ErrConfig) {
			t.Error(name, err)
		}
	}
	good.Environment, good.Token = "production", ports.NewSecret("prd:a.b")
	if a, err := New(good); err != nil || a.sandbox {
		t.Fatal(err)
	}
	if text := fmt.Sprintf("%v %+v", good, good); strings.Contains(text, "prd:") {
		t.Fatal(text)
	}
}

func TestTranslate(t *testing.T) {
	for name, change := range map[string]func(*kyc.Submission){
		"residence":  func(in *kyc.Submission) { in.Fields["residenceCountry"] = ports.Secret{} },
		"issuer":     func(in *kyc.Submission) { in.Fields["idIssuingCountry"] = ports.NewSecret("ZZ") },
		"gender":     func(in *kyc.Submission) { delete(in.Fields, "gender") },
		"first name": func(in *kyc.Submission) { delete(in.Fields, "firstName") },
		"last name":  func(in *kyc.Submission) { delete(in.Fields, "lastName") },
		"birth":      func(in *kyc.Submission) { delete(in.Fields, "birthDate") },
		"number":     func(in *kyc.Submission) { delete(in.Fields, "passportNumber") },
		"passport":   func(in *kyc.Submission) { in.Documents[2].Slot = "other" },
		"of another": func(in *kyc.Submission) { in.Documents[2].OwnerID = "O1" },
		"bill":       func(in *kyc.Submission) { in.Documents = in.Documents[:4] },
		"media":      func(in *kyc.Submission) { in.Documents[3].MediaType = "image/heic" },
	} {
		in := submission()
		change(&in)
		if who, list, ok := translate(in, scope{address: true, proof: true}); ok || list != nil || !reflect.DeepEqual(who, profile{}) {
			t.Error(name)
		}
	}
}

func TestCountries(t *testing.T) {
	seen := map[string]bool{}
	var known struct{ Codes []string }
	if err := json.Unmarshal([]byte(walletspec.Countries), &known); err != nil || len(known.Codes) < 200 {
		t.Fatal(err, len(known.Codes))
	}
	for _, code := range known.Codes {
		long, ok := alpha3(code)
		if !ok || len(long) != 3 || seen[long] {
			t.Error(code, long)
		}
		seen[long] = true
	}
	for code, want := range map[string]string{"CN": "CHN", "HK": "HKG", "GB": "GBR", "DE": "DEU", "CH": "CHE", "US": "USA", "": "", "gb": "", "GBR": ""} {
		if got, _ := alpha3(code); got != want {
			t.Error(code, got)
		}
	}
}

func TestDecisions(t *testing.T) {
	a, o := open(t, nil)
	p := begun(o)
	p.reviewed = time.Date(2026, 12, 24, 6, 0, 0, 0, time.FixedZone("", 8*3600))
	for name, c := range map[string]struct {
		status, result string
		state          kyc.State
		reason         string
	}{
		"waiting":     {"pending", "", kyc.Pending, ""},
		"on hold":     {"onHold", `"reviewAnswer":"GREEN"`, kyc.Pending, ""},
		"approved":    {"completed", `"reviewAnswer":"GREEN"`, kyc.Approved, ""},
		"again":       {"completed", `"reviewAnswer":"RED","reviewRejectType":"RETRY","rejectLabels":["NEW_WORD","LOW_QUALITY"]`, kyc.Rejected, "DOCUMENT_UNREADABLE"},
		"for good":    {"completed", `"reviewAnswer":"RED","reviewRejectType":"FINAL","rejectLabels":["LOW_QUALITY","SANCTIONS"]`, kyc.RejectedFinal, "COMPLIANCE"},
		"unclear":     {"completed", `"reviewAnswer":"RED"`, kyc.Unknown, ""},
		"no answer":   {"completed", "", kyc.Unknown, ""},
		"not sent":    {"init", `"reviewAnswer":"GREEN"`, kyc.Unknown, ""},
		"new status":  {"paused", `"reviewAnswer":"GREEN"`, kyc.Unknown, ""},
		"green again": {"completed", `"reviewAnswer":"green"`, kyc.Unknown, ""},
	} {
		p.status, p.result = c.status, c.result
		got, err := a.QueryStatus(t.Context(), asked(p.id))
		want := kyc.Decision{VendorRef: p.id, ApplicationID: "A1", Version: 1, Level: levelName, State: c.state, Reason: c.reason, At: time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)}
		if c.state == kyc.Unknown {
			want = kyc.Decision{VendorRef: p.id}
		}
		var unclear error
		switch {
		case c.state != kyc.Unknown:
		case c.status == "completed": // It will not get any clearer.
			unclear = kyc.Trouble{Code: "VERDICT_UNCLEAR"}
		default:
			unclear = ports.ErrUpstream
		}
		if got != want || !errors.Is(err, unclear) {
			t.Error(name, got, err)
		}
		// The very same answer at another level is none.
		p.level = "another level"
		if got, err = a.QueryStatus(t.Context(), asked(p.id)); got != (kyc.Decision{VendorRef: p.id}) || !errors.Is(err, kyc.ErrLevel) {
			t.Error("judged at another level", name, got, err)
		}
		if out, err := a.FindReview(t.Context(), asked(p.id)); out != (kyc.VendorReceipt{}) || !errors.Is(err, kyc.ErrLevel) {
			t.Error("found at another level", name, out, err)
		}
		p.level = ""
	}
	p.status = "pending"
	o.replies[lookup] = reply{200, fmt.Sprintf(`{"exists":true,"applicant":{"id":%q,"externalUserId":"A1:1","type":"individual","review":{"levelName":%q,"reviewStatus":"pending","createDate":"yesterday"}}}`, p.id, levelName), nil}
	if got, err := a.QueryStatus(t.Context(), asked(p.id)); got != (kyc.Decision{VendorRef: p.id}) || !errors.Is(err, ports.ErrUpstream) {
		t.Error("a review without a time", got, err)
	}
	o.replies[lookup] = reply{400, "", nil}
	_, err := a.QueryStatus(t.Context(), asked(p.id))
	trouble(t, err, kyc.Trouble{Code: "HTTP_400"})
	_, err = a.FindReview(t.Context(), asked(""))
	trouble(t, err, kyc.Trouble{Code: "HTTP_400"})
	// Nothing is wrong with this answer, except that it is about somebody else.
	o.replies[lookup] = reply{200, fmt.Sprintf(`{"exists":true,"applicant":{"id":%q,"externalUserId":"A2:1","type":"individual","review":{"levelName":%q,"reviewStatus":"completed","reviewDate":"2026-12-24 06:00:00+0800","reviewResult":{"reviewAnswer":"GREEN"}}}}`, p.id, levelName), nil}
	for _, ref := range []string{"", p.id} {
		if out, err := a.FindReview(t.Context(), asked(ref)); out != (kyc.VendorReceipt{}) || !errors.Is(err, ports.ErrUpstream) {
			t.Error("found somebody else", out, err)
		}
	}
	if got, err := a.QueryStatus(t.Context(), asked(p.id)); got != (kyc.Decision{VendorRef: p.id}) || !errors.Is(err, ports.ErrUpstream) {
		t.Error("the approval of somebody else", got, err)
	}
	delete(o.replies, lookup)
	p.deleted = true
	if _, err = a.QueryStatus(t.Context(), asked(p.id)); !errors.Is(err, ports.ErrNotFound) {
		t.Error(err)
	}
	if out, err := a.FindReview(t.Context(), asked("")); !errors.Is(err, ports.ErrNotFound) || out != (kyc.VendorReceipt{}) {
		t.Error(out, err)
	}
	p.deleted = false
	if _, err = a.QueryStatus(t.Context(), asked("65d8b81")); !errors.Is(err, ports.ErrNotFound) {
		t.Error("the decision about somebody else", err)
	}
	// What has a number there is not missing because this account does not see it.
	o.people = map[string]*record{}
	for name, body := range map[string]reply{"no": {200, `{"exists":false}`, nil}, "404": {404, `{"code":404}`, nil}} {
		o.replies[lookup] = body
		if _, err = a.QueryStatus(t.Context(), asked(p.id)); !errors.Is(err, kyc.ErrHidden) {
			t.Error(name, err)
		}
		if _, err = a.FindReview(t.Context(), asked(p.id)); !errors.Is(err, kyc.ErrHidden) {
			t.Error(name, err)
		}
	}
	o.replies[lookup] = reply{404, `{"code":404}`, nil}
	if _, err = a.FindReview(t.Context(), asked("")); !errors.Is(err, kyc.ErrHidden) {
		t.Error("a 404 is no plain no", err)
	}
	n := len(o.seen)
	for _, bad := range []kyc.Review{{RequestID: "A1", VendorRef: p.id, Level: levelName}, {RequestID: "A1:1", VendorRef: p.id}} {
		_, one := a.QueryStatus(t.Context(), bad)
		if _, two := a.FindReview(t.Context(), bad); !errors.Is(one, ports.ErrInvalid) || !errors.Is(two, ports.ErrInvalid) || len(o.seen) != n {
			t.Error(one, two)
		}
	}
	if _, err = a.QueryStatus(t.Context(), asked("")); !errors.Is(err, ports.ErrInvalid) {
		t.Error("a decision without a number", err)
	}
}

func TestReasons(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range reasons {
		for _, label := range r.labels {
			if got := (result{Labels: []string{"UNHEARD", label}}).reason(); got != r.code || seen[label] {
				t.Error(label, got)
			}
			seen[label] = true
		}
	}
	if (result{}).reason() != "OTHER" || (result{Labels: []string{"Ada Example"}}).reason() != "OTHER" {
		t.Error("a word of the provider got through")
	}
}

func TestWebhook(t *testing.T) {
	a, o := open(t, func(c *Config) { c.Webhooks = append([]ports.Secret{ports.NewSecret("the next one")}, c.Webhooks...) })
	const good = `{"applicantId":"65d8b80","applicantType":"individual","externalUserId":"A1:2","type":"applicantReviewed","levelName":"another level","sandboxMode":true,"testMode":false,"reviewStatus":"completed",` +
		`"reviewResult":{"reviewAnswer":"RED","reviewRejectType":"RETRY","rejectLabels":["EXPIRATION_DATE"]},"createdAtMs":"2026-12-24 05:06:07.890"}`
	for name, c := range map[string]struct {
		from, to string
		want     error
		number   bool
	}{
		"good":              {"", "", nil, true},
		"on hold":           {"applicantReviewed", "applicantOnHold", nil, true},
		"of production":     {`"sandboxMode":true`, `"sandboxMode":false`, ports.ErrMalformed, true},
		"without a mode":    {`"sandboxMode":true,`, "", ports.ErrMalformed, true},
		"unknown result":    {"RETRY", "LATER", ports.ErrMalformed, true},
		"no time":           {"2026-12-24", "today", ports.ErrMalformed, true},
		"without a level":   {`"levelName":"another level",`, "", nil, true},
		"test":              {`"testMode":false`, `"testMode":true`, ports.ErrUnneeded, true},
		"created":           {"applicantReviewed", "applicantCreated", ports.ErrUnneeded, true},
		"company":           {"individual", "company", ports.ErrUnneeded, true},
		"not ours":          {"A1:2", "somebody", ports.ErrUnneeded, true},
		"no applicant":      {"65d8b80", "", ports.ErrMalformed, false},
		"strange applicant": {"65d8b80", "../x", ports.ErrMalformed, false},
		"no type":           {"applicantReviewed", "", ports.ErrMalformed, false},
		"no JSON":           {"{", "", ports.ErrMalformed, false},
	} {
		body := strings.Replace(good, c.from, c.to, 1)
		for _, alg := range []string{"HMAC_SHA256_HEX", "HMAC_SHA512_HEX"} {
			p := o.callback(alg, body)
			e, err := a.VerifyWebhook(p)
			sum := ports.Digest(sha256.Sum256(p.RawBody))
			if !errors.Is(err, c.want) || e.Delivery.Provider != Provider || e.Delivery.Digest != sum || !strings.HasSuffix(e.Delivery.EventID, ":"+sum.String()[:32]) ||
				strings.Contains(e.Delivery.EventID, ":65d8b80:") != c.number || (e.Decision == kyc.Decision{}) != (err != nil) || (e.Kind == "") != (err != nil) {
				t.Error(name, alg, e, err)
			}
		}
	}
	e, _ := a.VerifyWebhook(o.callback("HMAC_SHA256_HEX", good))
	if e.Decision != (kyc.Decision{VendorRef: "65d8b80", ApplicationID: "A1", Version: 2, Level: "another level", State: kyc.Rejected, Reason: "DOCUMENT_EXPIRED", At: time.Date(2026, 12, 24, 5, 6, 7, 0, time.UTC)}) ||
		!e.Delivery.OccurredAt.Equal(time.Date(2026, 12, 24, 5, 6, 7, 890e6, time.UTC)) {
		t.Fatal(e)
	}
	for name, change := range map[string]func(*ports.SignedPayload){
		"SHA-1":      func(p *ports.SignedPayload) { p.Headers = map[string]string{AlgorithmHeader: "HMAC_SHA1_HEX"} },
		"no digest":  func(p *ports.SignedPayload) { p.Headers = nil },
		"other name": func(p *ports.SignedPayload) { p.Headers = map[string]string{"x-other": "HMAC_SHA256_HEX"} },
		"upper case": func(p *ports.SignedPayload) { p.Signature = strings.ToUpper(p.Signature) },
	} {
		p := o.callback("HMAC_SHA256_HEX", good)
		change(&p)
		if e, err := a.VerifyWebhook(p); !errors.Is(err, ports.ErrSignature) || e != (kyc.WebhookEvent{}) {
			t.Error(name, e, err)
		}
	}
	if _, err := a.VerifyWebhook(o.callback("HMAC_SHA256_HEX", good+strings.Repeat(" ", ports.MaxWebhookBody))); !errors.Is(err, ports.ErrSignature) {
		t.Error(err)
	}
	a, _ = open(t, func(c *Config) { c.Webhooks = nil })
	if e, err := a.VerifyWebhook(o.callback("HMAC_SHA256_HEX", good)); !errors.Is(err, ports.ErrUnkeyed) || e != (kyc.WebhookEvent{}) {
		t.Error("without a secret nobody can tell", e, err)
	}
}
