package sumsub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// Provider is the name of this channel in the database and in the logs.
const Provider = "sumsub"

// ErrConfig never quotes the setting that is wrong.
var ErrConfig = errors.New("the settings of the identity provider are incomplete or belong to another environment")

// marks begin the tokens of each environment, as in the examples of the provider.
// A token of one is refused in the other, before anything is sent.
var marks = map[string]string{"sandbox": "sbx:", "production": "prd:"}

type Config struct {
	ports.Redacted
	Environment   string // sandbox or production.
	Token, Secret ports.Secret
	Level         string // The verification level for individuals, as the account names it.
	// Webhooks are the secrets of the callbacks, which have nothing to do with the
	// one above. Without any every callback is ErrUnkeyed.
	Webhooks []ports.Secret
	Now      func() time.Time
	Wait     func(context.Context, time.Duration)
}

// Adapter implements kyc.Provider for individuals.
type Adapter struct {
	ports.Redacted
	*client
	level    string
	sandbox  bool
	webhooks []ports.Secret
}

func New(cfg Config) (*Adapter, error) {
	mark := marks[cfg.Environment]
	token := cfg.Token.Reveal()
	open, hidden, whole := strings.Cut(strings.TrimPrefix(token, mark), ".")
	plain := func(text string) bool {
		return !strings.ContainsFunc(text, func(r rune) bool { return r <= ' ' || r > '~' })
	}
	if mark == "" || !strings.HasPrefix(token, mark) || !whole || open == "" || hidden == "" || !plain(token) || cfg.Secret.Reveal() == "" || !plain(cfg.Secret.Reveal()) ||
		cfg.Level == "" || strings.TrimSpace(cfg.Level) != cfg.Level || cfg.Now == nil || cfg.Wait == nil || slices.Contains(cfg.Webhooks, ports.Secret{}) {
		return nil, ErrConfig
	}
	return &Adapter{client: newClient(cfg), level: cfg.Level, sandbox: cfg.Environment == "sandbox", webhooks: slices.Clone(cfg.Webhooks)}, nil
}

// Ready asks for the level. That needs a valid token and no applicant.
func (a *Adapter) Ready(ctx context.Context) error {
	_, err := a.scope(ctx)
	return final(err)
}

func (a *Adapter) scope(ctx context.Context) (scope, error) {
	var out struct {
		List struct {
			Items []level `json:"items"`
		} `json:"list"`
	}
	if err := a.call(ctx, http.MethodGet, "/resources/applicants/-/levels", "", nil, &out); err != nil {
		return scope{}, err
	}
	at := slices.IndexFunc(out.List.Items, func(l level) bool { return l.Name == a.level })
	if at < 0 {
		return scope{}, kyc.Trouble{Code: "LEVEL_MISSING", Again: true, Channel: true}
	}
	want, ok := out.List.Items[at].scope()
	if !ok {
		return scope{}, kyc.Trouble{Code: "LEVEL_UNSUITABLE", Again: true, Channel: true}
	}
	return want, nil
}

// final turns what the provider has refused into a Trouble for a person.
func final(err error) error {
	if no, ok := errors.AsType[refusal](err); ok {
		return kyc.Trouble{Code: no.word()}
	}
	return err
}

// applicant is the view of the provider. Its words about the person are not read.
type applicant struct {
	ID       string `json:"id"`
	Request  string `json:"externalUserId"`
	Type     string `json:"type"`
	Created  string `json:"createdAt"`
	Inactive bool   `json:"deleted"`
	Review   struct {
		Status   string `json:"reviewStatus"`
		Created  string `json:"createDate"`
		Reviewed string `json:"reviewDate"`
		Result   result `json:"reviewResult"`
	} `json:"review"`
}

// identifier is a number of the provider that is safe in a path and in a log.
var identifier = regexp.MustCompile("^[A-Za-z0-9]{1,64}$")

// find looks a request up by our number. An unknown one is an ordinary answer, so
// that asking often does not make the provider slow the token down.
func (a *Adapter) find(ctx context.Context, request string) (applicant, error) {
	var out struct {
		Exists bool      `json:"exists"`
		View   applicant `json:"applicant"`
	}
	if err := a.call(ctx, http.MethodGet, "/resources/applicants/-/byExternalUserId/"+url.PathEscape(request), "", nil, &out); err != nil {
		return applicant{}, err
	}
	if !out.Exists {
		return applicant{}, ports.ErrNotFound
	}
	return out.View, out.View.check(request)
}

func (v applicant) check(request string) error {
	if !identifier.MatchString(v.ID) || v.Request != request || v.Type != "individual" {
		return ports.ErrUpstream
	}
	return nil
}

// receipt says whether the applicant is in review, or behind it. A status that
// nobody has described means nothing.
func (v applicant) receipt() (kyc.VendorReceipt, error) {
	at, _ := time.Parse(time.DateTime, v.Created)
	out := kyc.VendorReceipt{RequestID: v.Request, VendorRef: v.ID, At: at}
	switch v.Review.Status {
	case "", "init":
		return out, nil
	case "pending", "prechecked", "queued", "completed", "onHold", "awaitingService", "awaitingUser":
		out.Filed = true
		return out, nil
	}
	return kyc.VendorReceipt{}, ports.ErrUpstream
}

// SubmitApplication may be called again after any failure. It looks for what is
// there before, and only adds what is missing. The provider starts its review with
// the very last request, so before that nothing has been handed in.
func (a *Adapter) SubmitApplication(ctx context.Context, in kyc.Submission) (kyc.VendorReceipt, error) {
	application, version, ok := kyc.Request(in.RequestID)
	switch {
	case !in.Valid() || !ok:
		return kyc.VendorReceipt{}, ports.ErrInvalid
	case application != in.ApplicationID || version != in.Version:
		return kyc.VendorReceipt{}, ports.ErrConflict
	case in.ApplicantType != "INDIVIDUAL":
		return kyc.VendorReceipt{}, kyc.Trouble{Code: "TYPE_UNSUPPORTED"}
	}
	out, err := (&filing{a, in, in.VendorRef}).run(ctx)
	if err != nil {
		return kyc.VendorReceipt{}, final(err)
	}
	return out, nil
}

// filing is one attempt to complete an application there.
type filing struct {
	*Adapter
	in  kyc.Submission
	ref string
}

// find asks as the owner of the request. Every other step does the same first.
func (f *filing) find(ctx context.Context) (applicant, error) {
	if err := f.in.Hold(ctx, f.ref); err != nil {
		return applicant{}, err
	}
	return f.Adapter.find(ctx, f.in.RequestID)
}

func (f *filing) run(ctx context.Context) (kyc.VendorReceipt, error) {
	var none kyc.VendorReceipt
	at, err := f.find(ctx)
	fresh := errors.Is(err, ports.ErrNotFound)
	switch {
	case fresh && f.ref != "":
		return none, kyc.Trouble{Code: "APPLICANT_UNKNOWN"}
	case fresh:
	case err != nil:
		return none, err
	case f.ref != "" && at.ID != f.ref:
		return none, ports.ErrConflict
	case at.Inactive:
		return none, kyc.Trouble{Code: "APPLICANT_DELETED"}
	default:
		f.ref = at.ID
		if out, err := at.receipt(); err != nil || out.Filed {
			return out, err
		}
	}
	if err = f.in.Hold(ctx, f.ref); err != nil {
		return none, err
	}
	want, err := f.scope(ctx)
	if err != nil {
		return none, err
	}
	who, papers, ok := translate(f.in, want)
	if !ok {
		return none, kyc.Trouble{Code: "UNTRANSLATABLE"}
	}
	if fresh {
		at, err = f.create(ctx, who)
	} else {
		papers, err = f.missing(ctx, papers)
	}
	if err != nil {
		return none, err
	}
	for _, p := range papers {
		if err = f.upload(ctx, p); err != nil {
			return none, err
		}
	}
	return f.request(ctx, at)
}

func (f *filing) create(ctx context.Context, who profile) (applicant, error) {
	body, _ := json.Marshal(who) // Texts always fit.
	if err := f.in.Hold(ctx, ""); err != nil {
		return applicant{}, err
	}
	var out applicant
	err := f.call(ctx, http.MethodPost, "/resources/applicants?levelName="+url.QueryEscape(f.level), "application/json", body, &out)
	if no, ok := errors.AsType[refusal](err); ok && no.status == http.StatusConflict {
		return applicant{}, kyc.Trouble{Code: "ALREADY_THERE", Again: true} // An earlier attempt after all. The next one finds it.
	}
	if err == nil {
		err = out.check(who.Request)
	}
	f.ref = out.ID
	return out, err
}

func (f *filing) path(end string) string { return "/resources/applicants/" + f.ref + end }

// missing leaves out what is there. Each upload adds another image, so nothing is
// sent if the provider shows one that cannot be told from ours, and none again that
// it has set aside.
func (f *filing) missing(ctx context.Context, papers []paper) ([]paper, error) {
	if err := f.in.Hold(ctx, f.ref); err != nil {
		return nil, err
	}
	var out struct {
		Total int `json:"totalItems"`
		Items []struct {
			Off  bool `json:"deactivated"`
			File struct {
				Name string `json:"fileName"`
			} `json:"fileMetadata"`
		} `json:"items"`
	}
	if err := f.call(ctx, http.MethodGet, f.path("/metadata/resources"), "", nil, &out); err != nil {
		return nil, err
	}
	if out.Total > len(out.Items) {
		return nil, kyc.Trouble{Code: "IMAGE_UNKNOWN"}
	}
	left := slices.Clone(papers)
	for _, item := range out.Items {
		if !slices.ContainsFunc(papers, func(p paper) bool { return p.name == item.File.Name }) {
			return nil, kyc.Trouble{Code: "IMAGE_UNKNOWN"}
		}
		if item.Off {
			return nil, kyc.Trouble{Code: "IMAGE_REFUSED"}
		}
		left = slices.DeleteFunc(left, func(p paper) bool { return p.name == item.File.Name })
	}
	return left, nil
}

// upload holds one document at a time, and clears it afterwards.
func (f *filing) upload(ctx context.Context, p paper) error {
	file, err := f.in.Open(ctx, p.DocumentID)
	if err != nil {
		return err
	}
	defer clear(file)
	if sum := sha256.Sum256(file); hex.EncodeToString(sum[:]) != p.SHA256 {
		return kyc.Trouble{Code: "DOCUMENT_CHANGED"}
	}
	text, _ := json.Marshal(p.meta)
	body := bytes.NewBuffer(make([]byte, 0, len(file)+2<<10))
	defer func() { clear(body.Bytes()) }()
	form := multipart.NewWriter(body)
	_ = form.WriteField("metadata", string(text)) // A buffer takes everything.
	part, _ := form.CreatePart(textproto.MIMEHeader{"Content-Disposition": {fmt.Sprintf("form-data; name=%q; filename=%q", "content", p.name)}, "Content-Type": {p.MediaType}})
	_, _ = part.Write(file)
	_ = form.Close()
	if err = f.in.Hold(ctx, f.ref); err != nil {
		return err
	}
	err = f.call(ctx, http.MethodPost, f.path("/info/idDoc"), form.FormDataContentType(), body.Bytes(), nil)
	if no, ok := errors.AsType[refusal](err); ok && no.code == sameImage {
		return nil
	}
	return err
}

// request starts the review. A refusal can also mean that it runs already.
func (f *filing) request(ctx context.Context, at applicant) (kyc.VendorReceipt, error) {
	if err := f.in.Hold(ctx, f.ref); err != nil {
		return kyc.VendorReceipt{}, err
	}
	refused := f.call(ctx, http.MethodPost, f.path("/status/pending"), "", nil, nil)
	if _, ok := errors.AsType[refusal](refused); ok {
		now, err := f.find(ctx)
		if err != nil {
			return kyc.VendorReceipt{}, err
		}
		if out, err := now.receipt(); err != nil || out.Filed {
			return out, err
		}
	}
	if refused != nil {
		return kyc.VendorReceipt{}, refused
	}
	out, err := at.receipt()
	out.Filed = err == nil
	return out, err
}

// FindReview finds no applicant that was set inactive: nothing can become of it.
func (a *Adapter) FindReview(ctx context.Context, request string) (kyc.VendorReceipt, error) {
	if _, _, ok := kyc.Request(request); !ok {
		return kyc.VendorReceipt{}, ports.ErrInvalid
	}
	at, err := a.find(ctx, request)
	if err == nil && at.Inactive {
		err = ports.ErrNotFound
	}
	if err != nil {
		return kyc.VendorReceipt{}, final(err)
	}
	return at.receipt()
}

// QueryStatus asks by our number, which proves whose decision this is, and
// compares the number of the provider.
func (a *Adapter) QueryStatus(ctx context.Context, request, ref string) (kyc.Decision, error) {
	none := kyc.Decision{VendorRef: ref}
	application, version, ok := kyc.Request(request)
	if !ok {
		return none, ports.ErrInvalid
	}
	at, err := a.find(ctx, request)
	if err == nil && (at.ID != ref || at.Inactive) {
		err = ports.ErrNotFound
	}
	if err != nil {
		return none, final(err)
	}
	when := at.Review.Created
	if at.Review.Status == "completed" {
		when = at.Review.Reviewed
	}
	moment, wrong := time.Parse("2006-01-02 15:04:05-0700", when)
	state, reason := verdict(at.Review.Status, at.Review.Result)
	if state == kyc.Unknown || wrong != nil {
		return none, ports.ErrUpstream
	}
	return kyc.Decision{VendorRef: ref, ApplicationID: application, Version: version, State: state, Reason: reason, At: moment.UTC()}, nil
}
