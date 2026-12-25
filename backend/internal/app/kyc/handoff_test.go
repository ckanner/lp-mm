package kyc

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// errAway is a failure of the registry that says nothing about the job.
var errAway = walletauth.ErrUnavailable

// counter is the registry and the store of one job.
type counter struct {
	t       *testing.T
	jobs    []Job
	dossier Dossier
	held    Held
	object  []byte
	fail    map[string]error
	settled []Result
	learned []port.Decision
	stalled []string
	served  []string // The objects that the store was asked for.
	renewed []string
	ended   bool // The context of the last report was over.
	did     []string
}

func (c *counter) Take(_ context.Context, worker string, sends bool) (Job, bool, error) {
	c.did = append(c.did, "take "+worker)
	n := slices.IndexFunc(c.jobs, func(j Job) bool { return sends || j.Task != Send })
	if err := c.fail["take"]; err != nil || n < 0 {
		return Job{}, false, err
	}
	job := c.jobs[n]
	c.jobs = slices.Delete(c.jobs, n, n+1)
	return job, true, nil
}

func (c *counter) Dossier(context.Context, Job) (Dossier, error) {
	return c.dossier, c.fail["dossier"]
}

func (c *counter) Open(_ context.Context, _ Job, id string) (Held, error) {
	c.did = append(c.did, "open "+id)
	held := c.held
	if id != "D1" {
		held.Object, held.ID = "OBJ-"+id, id
		return held, c.fail["open "+id]
	}
	return held, c.fail["open"]
}

func (c *counter) Renew(_ context.Context, job Job, reference string) (Job, error) {
	c.renewed = append(c.renewed, reference)
	return job, c.fail["renew"]
}

func (c *counter) Settle(ctx context.Context, _ Job, r Result) (Plan, error) {
	c.settled, c.ended = append(c.settled, r), ctx.Err() != nil
	return Plan{}, c.fail["settle"]
}

func (c *counter) Learn(ctx context.Context, _ Job, d port.Decision) (string, error) {
	c.learned, c.ended = append(c.learned, d), ctx.Err() != nil
	return "", c.fail["learn"]
}

func (c *counter) Stall(ctx context.Context, _ Job, code string) error {
	c.stalled, c.ended = append(c.stalled, code), ctx.Err() != nil
	return c.fail["learn"]
}

func (c *counter) Get(_ context.Context, area docstore.Area, name string) ([]byte, error) {
	c.served = append(c.served, name)
	if area != docstore.Clean || !strings.HasPrefix(name, "OBJ") {
		c.t.Error("reads", area, name)
	}
	if name != "OBJ" {
		return slices.Clone(c.object), c.fail[name]
	}
	return slices.Clone(c.object), c.fail["store"]
}

func (c *counter) Put(context.Context, docstore.Area, string, []byte) error {
	c.t.Error("writes to the store")
	return nil
}

func (c *counter) Delete(context.Context, docstore.Area, string) error {
	c.t.Error("deletes from the store")
	return nil
}

func (c *counter) List(context.Context, docstore.Area, string) ([]docstore.Entry, error) {
	c.t.Error("lists the store")
	return nil, nil
}

// bureau is a scripted provider.
type bureau struct {
	port.Provider
	ready   func() error
	submit  func(context.Context, port.Submission) (port.VendorReceipt, error)
	receipt port.VendorReceipt
	answer  port.Decision
	err     error
	checks  int
	asked   []port.Review
}

func (b *bureau) Ready(ctx context.Context) error {
	b.checks++
	if _, limited := ctx.Deadline(); !limited {
		return errors.New("a check without an end")
	}
	if b.ready == nil {
		return nil
	}
	return b.ready()
}

func (b *bureau) SubmitApplication(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
	return b.submit(ctx, in)
}

func (b *bureau) FindReview(_ context.Context, at port.Review) (port.VendorReceipt, error) {
	b.receipt.RequestID, b.asked = at.RequestID, append(b.asked, at)
	return b.receipt, b.err
}

func (b *bureau) QueryStatus(_ context.Context, at port.Review) (port.Decision, error) {
	b.asked = append(b.asked, at)
	return b.answer, b.err
}

// sentFor is what every question about the job has to name.
var sentFor = port.Review{RequestID: "A1:2", VendorRef: "V1", Level: "L1"}

var sealedKey = strings.Repeat("k", 32)

type handoffRun struct {
	*Handoff
	desk    *counter
	vendor  *bureau
	now     time.Time
	marks   []Health
	reports []string
	marking error
}

func openHandoff(t *testing.T, task Task) *handoffRun {
	t.Helper()
	doc := Paper{Document: Document{Slot: "passport"}, ID: "D1", MediaType: "image/png", SHA256: "ab", Size: 3}
	d := &counter{t: t, jobs: []Job{{Task: task, ID: "A1", Type: Individual, Version: 2, RequestID: "A1:2", Reference: "V1", Level: "L1", Owner: "w1", Attempt: 1}},
		dossier: Dossier{Fields: map[string]string{"firstName": "Ada"}, Papers: []Paper{doc}},
		held:    Held{UID: "U1", Paper: doc, Sealed: Sealed{Object: "OBJ", Key: ports.NewSecret(sealedKey)}}, fail: map[string]error{}}
	d.object = seal(d.held.Key, place("issuer", "U1", doc), append(make([]byte, 0, 64), "png"...))
	run := &handoffRun{desk: d, now: checkNow, vendor: &bureau{receipt: port.VendorReceipt{VendorRef: "V1", Filed: true}}}
	run.vendor.submit = func(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
		if err := in.Hold(ctx, "V1"); err != nil {
			return port.VendorReceipt{}, err
		}
		if _, err := in.Open(ctx, "D1"); err != nil {
			return port.VendorReceipt{}, err
		}
		return run.vendor.receipt, run.vendor.err
	}
	run.Handoff = &Handoff{Entity: "issuer", Worker: "w1", Registry: d, Files: d, Provider: run.vendor, Timeout: time.Minute, Idle: 5 * time.Second,
		Now:    func() time.Time { return run.now },
		Mark:   func(_ context.Context, at Health) error { run.marks = append(run.marks, at); return run.marking },
		Wait:   func(_ context.Context, d time.Duration) { run.now = run.now.Add(d) },
		Report: func(code string) { run.reports = append(run.reports, code) }}
	return run
}

var online = Health{Status: "ONLINE"}

// Without a provider nothing is claimed, and the desk can see why.
func TestHandoffWithoutProvider(t *testing.T) {
	h := openHandoff(t, Send)
	h.Provider = nil
	if wait := h.round(t.Context()); wait != time.Minute || !slices.Equal(h.marks, []Health{{"UNKNOWN", "NOT_CONFIGURED"}}) || h.desk.did != nil || h.reports != nil {
		t.Fatal(wait, h.marks, h.desk.did, h.reports)
	}
	h.marking = errAway
	if h.round(t.Context()); !slices.Equal(h.reports, []string{"KYC_HEALTH_UNSAVED"}) {
		t.Fatal(h.reports)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if h.round(ctx); len(h.reports) != 1 {
		t.Fatal("the end of the process is no failure", h.reports)
	}
}

func TestHandoffSend(t *testing.T) {
	h := openHandoff(t, Send)
	var got port.Submission
	var file []byte
	submit := h.vendor.submit
	h.vendor.submit = func(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
		got = in
		file, _ = in.Open(ctx, "D1")
		return submit(ctx, in)
	}
	if wait := h.round(t.Context()); wait != 0 || h.reports != nil || !slices.Equal(h.marks, []Health{online}) {
		t.Fatal(wait, h.reports, h.marks)
	}
	if !got.Valid() || got.RequestID != "A1:2" || got.ApplicationID != "A1" || got.Version != 2 || got.VendorRef != "V1" || got.Level != "L1" || !maps.Equal(got.Fields, map[string]ports.Secret{"firstName": ports.NewSecret("Ada")}) ||
		!slices.Equal(got.Documents, []port.Document{{DocumentID: "D1", Slot: "passport", SHA256: "ab", MediaType: "image/png"}}) || string(file) != "png" {
		t.Fatal("something else was sent")
	}
	if !slices.Equal(h.desk.settled, []Result{{Answer: Filed, Reference: "V1"}}) || !slices.Equal(h.desk.renewed, []string{"V1"}) {
		t.Fatal(h.desk.settled, h.desk.renewed)
	}
	if wait := h.round(t.Context()); wait != h.Idle || h.vendor.checks != 1 {
		t.Fatal("not at rest", wait, h.vendor.checks)
	}
	h.now = h.now.Add(time.Minute)
	if h.round(t.Context()); h.vendor.checks != 2 || len(h.marks) != 2 {
		t.Fatal("nobody looks at the account any more", h.vendor.checks)
	}

	away := port.Trouble{Code: "CREDENTIALS", Again: true, Channel: true}
	busy := port.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: 2 * time.Minute}
	for name, c := range map[string]struct {
		change  func(*handoffRun)
		want    Result
		reports []string
		wait    time.Duration
		mark    Health
	}{
		"refused":     {func(h *handoffRun) { h.vendor.err = port.Trouble{Code: "UNTRANSLATABLE"} }, Result{Answer: Refused, Code: "UNTRANSLATABLE"}, []string{"UNTRANSLATABLE"}, 0, online},
		"once more":   {func(h *handoffRun) { h.vendor.err = port.Trouble{Code: "ALREADY_THERE", Again: true} }, Result{Answer: Postponed, Code: "ALREADY_THERE"}, []string{"ALREADY_THERE"}, 0, online},
		"credentials": {func(h *handoffRun) { h.vendor.err = away }, Result{Answer: Postponed, Code: "CREDENTIALS"}, []string{"CREDENTIALS", "CREDENTIALS"}, time.Minute, Health{"DISCONNECTED", "CREDENTIALS"}},
		"busy":        {func(h *handoffRun) { h.vendor.err = busy }, Result{Answer: Postponed, Code: "BUSY"}, []string{"BUSY", "BUSY"}, 2 * time.Minute, Health{"DEGRADED", "BUSY"}},
		"silent":      {func(h *handoffRun) { h.vendor.err = ports.ErrUpstream }, Result{Answer: Unclear, Code: "UNANSWERED"}, []string{"UNANSWERED"}, 0, online},
		"slow":        {func(h *handoffRun) { h.vendor.err = ports.ErrTimeout }, Result{Answer: Unclear, Code: "TIMEOUT"}, []string{"TIMEOUT"}, 0, online},
		"half done":   {func(h *handoffRun) { h.vendor.receipt.Filed = false }, Result{Answer: Unclear, Code: "UNANSWERED"}, []string{"UNANSWERED"}, 0, online},
		"sealed":      {func(h *handoffRun) { h.desk.fail["dossier"] = ErrSealed }, Result{Answer: Refused, Code: "APPLICATION_SEALED"}, []string{"APPLICATION_SEALED"}, 0, online},
		"damaged":     {func(h *handoffRun) { h.desk.object[3] ^= 1 }, Result{Answer: Refused, Code: "DOCUMENT_DAMAGED"}, []string{"DOCUMENT_DAMAGED"}, 0, online},
		"missing":     {func(h *handoffRun) { h.desk.fail["store"] = docstore.ErrMissing }, Result{Answer: Refused, Code: "DOCUMENT_STORE_MISSING"}, []string{"DOCUMENT_STORE_MISSING"}, 0, online},
		"no store": {func(h *handoffRun) { h.desk.fail["store"] = docstore.ErrDenied }, Result{Answer: Halted, Code: "DOCUMENT_STORE_DENIED"},
			[]string{"DOCUMENT_STORE_DENIED"}, 0, online},
		"another level": {func(h *handoffRun) { h.vendor.err = port.ErrLevel }, Result{Answer: Mismatched, Code: "LEVEL_CHANGED"}, []string{"LEVEL_CHANGED"}, 0, online},
		"not shown":     {func(h *handoffRun) { h.vendor.err = port.ErrHidden }, Result{Answer: Unclear, Code: "APPLICANT_HIDDEN"}, []string{"APPLICANT_HIDDEN"}, 0, online},
		// Somebody else has it by now, or nobody can say so. Then nothing is reported.
		"lost":            {func(h *handoffRun) { h.desk.fail["renew"] = walletauth.ErrConflict }, Result{}, []string{"KYC_STEP_LOST"}, 0, online},
		"lost early":      {func(h *handoffRun) { h.desk.fail["dossier"] = walletauth.ErrConflict }, Result{}, []string{"KYC_STEP_LOST"}, 0, online},
		"lost documents":  {func(h *handoffRun) { h.desk.fail["open"] = walletauth.ErrConflict }, Result{}, []string{"KYC_STEP_LOST"}, 0, online},
		"no registry":     {func(h *handoffRun) { h.desk.fail["renew"] = errAway }, Result{}, []string{"KYC_REPORT_FAILED"}, time.Minute, online},
		"report too late": {func(h *handoffRun) { h.desk.fail["settle"] = walletauth.ErrConflict }, Result{Answer: Filed, Reference: "V1"}, []string{"KYC_STEP_LOST"}, 0, online},
		"report lost":     {func(h *handoffRun) { h.desk.fail["settle"] = errAway }, Result{Answer: Filed, Reference: "V1"}, []string{"KYC_REPORT_FAILED"}, time.Minute, online},
	} {
		h := openHandoff(t, Send)
		c.change(h)
		wait := h.round(t.Context())
		var got Result
		if len(h.desk.settled) == 1 {
			got = h.desk.settled[0]
		}
		if got != c.want || !slices.Equal(h.reports, c.reports) || wait != c.wait || h.marks[len(h.marks)-1] != c.mark {
			t.Error(name, got, h.reports, wait, h.marks)
		}
	}
}

// After the first refusal of the registry nothing leaves, even if the provider
// does not stop by itself.
func TestHandoffLetsGo(t *testing.T) {
	h := openHandoff(t, Send)
	h.desk.fail["renew"] = walletauth.ErrConflict
	h.vendor.submit = func(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
		first := in.Hold(ctx, "")
		delete(h.desk.fail, "renew")
		if again := in.Hold(ctx, ""); first == nil || again == nil {
			t.Error("holds it again", first, again)
		}
		return port.VendorReceipt{VendorRef: "V1", Filed: true}, nil
	}
	if h.round(t.Context()); h.desk.settled != nil || len(h.desk.renewed) != 1 {
		t.Fatal(h.desk.settled, h.desk.renewed)
	}
}

func TestHandoffFind(t *testing.T) {
	for name, c := range map[string]struct {
		receipt port.VendorReceipt
		err     error
		want    Result
		wait    time.Duration
	}{
		"there":      {port.VendorReceipt{VendorRef: "V1", Filed: true}, nil, Result{Answer: Filed, Reference: "V1"}, 0},
		"unfinished": {port.VendorReceipt{VendorRef: "V1"}, nil, Result{Answer: Unfinished, Reference: "V1"}, 0},
		"absent":     {port.VendorReceipt{}, ports.ErrNotFound, Result{Answer: Absent}, 0},
		"silent":     {port.VendorReceipt{}, ports.ErrUnknown, Result{Answer: Unclear, Code: "UNANSWERED"}, 0},
		"refused":    {port.VendorReceipt{}, port.Trouble{Code: "HTTP_400"}, Result{Answer: Unclear, Code: "HTTP_400"}, 0},
		"elsewhere":  {port.VendorReceipt{}, port.ErrLevel, Result{Answer: Mismatched, Code: "LEVEL_CHANGED"}, 0},
		"not shown":  {port.VendorReceipt{}, port.ErrHidden, Result{Answer: Unclear, Code: "APPLICANT_HIDDEN"}, 0},
		"locked out": {port.VendorReceipt{}, port.Trouble{Code: "ACCESS_DENIED", Channel: true}, Result{Answer: Unclear, Code: "ACCESS_DENIED"}, time.Minute},
	} {
		h := openHandoff(t, Find)
		h.vendor.receipt, h.vendor.err = c.receipt, c.err
		if wait := h.round(t.Context()); wait != c.wait || !slices.Equal(h.desk.settled, []Result{c.want}) || h.desk.renewed != nil || !slices.Equal(h.vendor.asked, []port.Review{sentFor}) {
			t.Error(name, wait, h.desk.settled)
		}
	}
}

func TestHandoffPoll(t *testing.T) {
	yes := port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2, Level: "L1", State: port.Approved, At: checkNow}
	for name, c := range map[string]struct {
		err, learn error
		learned    int
		stalled    []string
		reports    []string
		wait       time.Duration
	}{
		"decided":       {nil, nil, 1, nil, nil, 0},
		"nothing":       {ports.ErrNotFound, nil, 0, []string{"REFERENCE_LOST"}, []string{"REFERENCE_LOST"}, 0},
		"not shown":     {port.ErrHidden, nil, 0, []string{"APPLICANT_HIDDEN"}, []string{"APPLICANT_HIDDEN"}, 0},
		"another level": {port.ErrLevel, nil, 0, []string{"LEVEL_CHANGED"}, []string{"LEVEL_CHANGED"}, 0},
		"unclear":       {port.Trouble{Code: "VERDICT_UNCLEAR"}, nil, 0, []string{"VERDICT_UNCLEAR"}, []string{"VERDICT_UNCLEAR"}, 0},
		"silent":        {ports.ErrTimeout, nil, 0, nil, []string{"TIMEOUT"}, 0},
		"later":         {port.Trouble{Code: "SOON", Again: true}, nil, 0, nil, []string{"SOON"}, 0},
		"too often":     {port.Trouble{Code: "BUSY", Channel: true}, nil, 0, nil, []string{"BUSY", "BUSY"}, time.Minute},
		"lost":          {nil, walletauth.ErrConflict, 1, nil, []string{"KYC_STEP_LOST"}, 0},
		"unsaved":       {nil, errAway, 1, nil, []string{"KYC_REPORT_FAILED"}, time.Minute},
		"stalled late":  {port.ErrHidden, walletauth.ErrConflict, 0, []string{"APPLICANT_HIDDEN"}, []string{"APPLICANT_HIDDEN", "KYC_STEP_LOST"}, 0},
	} {
		h := openHandoff(t, Poll)
		h.vendor.answer, h.vendor.err, h.desk.fail["learn"] = yes, c.err, c.learn
		if wait := h.round(t.Context()); wait != c.wait || len(h.desk.learned) != c.learned || c.learned == 1 && !reflect.DeepEqual(h.desk.learned[0], yes) || !slices.Equal(h.reports, c.reports) || h.desk.settled != nil || !slices.Equal(h.desk.stalled, c.stalled) || h.desk.ended ||
			!slices.Equal(h.vendor.asked, []port.Review{sentFor}) {
			t.Error(name, wait, h.desk.learned, h.desk.stalled, h.reports)
		}
	}
}

// An answer without its level says nothing, neither yes nor another level.
func TestHandoffPollWithoutLevel(t *testing.T) {
	h := openHandoff(t, Poll)
	h.vendor.answer = port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2, State: port.Approved, At: checkNow}
	if wait := h.round(t.Context()); wait != 0 || h.desk.learned != nil || h.desk.stalled != nil || !slices.Equal(h.reports, []string{"UNANSWERED"}) {
		t.Fatal(wait, h.desk.learned, h.desk.stalled, h.reports)
	}
}

// While the store is away nothing is sent, nobody loses an attempt, and the desk can
// see why. The provider is still asked for its decisions. After each wait one
// application is tried, and it goes on by itself.
func TestHandoffWaitsForTheStore(t *testing.T) {
	h := openHandoff(t, Send)
	h.Mark = func(_ context.Context, at Health) error { h.marks = []Health{at}; return nil }
	h.vendor.answer = port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2, Level: "L1", State: port.Pending, At: checkNow}
	send, poll, find := h.desk.jobs[0], h.desk.jobs[0], h.desk.jobs[0]
	poll.Task, find.Task = Poll, Find
	h.desk.fail["store"] = docstore.ErrDenied
	halted, filed := Result{Answer: Halted, Code: "DOCUMENT_STORE_DENIED"}, Result{Answer: Filed, Reference: "V1"}
	for n, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		h.desk.jobs, h.desk.settled, h.desk.learned = []Job{send, send, poll, find}, nil, nil
		for range 3 {
			if wait := h.round(t.Context()); wait != 0 {
				t.Fatal(n, wait)
			}
		}
		if !slices.Equal(h.desk.settled, []Result{halted, filed}) || len(h.desk.learned) != 1 || !slices.Equal(h.marks, []Health{{"DEGRADED", "DOCUMENT_STORE_DENIED"}}) || len(h.desk.jobs) != 1 {
			t.Fatal(n, h.desk.settled, h.desk.learned, h.marks)
		}
		h.now = h.now.Add(wait - time.Second)
		if h.round(t.Context()); len(h.desk.jobs) != 1 {
			t.Fatal("tried too soon", n)
		}
		h.now = h.now.Add(time.Second)
	}
	delete(h.desk.fail, "store")
	h.desk.settled = nil
	if h.round(t.Context()); !slices.Equal(h.desk.settled, []Result{filed}) || !slices.Equal(h.marks, []Health{online}) {
		t.Fatal("does not go on", h.marks, h.desk.settled)
	}
	n := len(h.desk.served)
	h.now = h.now.Add(time.Minute)
	if h.round(t.Context()); len(h.desk.served) != n {
		t.Fatal("still asks the store", h.desk.served[n:])
	}
	// The next time it starts with the shortest wait again.
	h.desk.fail["store"], h.proof, h.desk.jobs = docstore.ErrDenied, "", []Job{send}
	if h.round(t.Context()); h.store.next.Sub(h.now) != time.Minute {
		t.Fatal(h.store)
	}
}

// Two documents were never there, and the store denies both instead of saying so. The
// process has read nothing before, so only the next application can tell. Then the
// first one pays for itself, and nobody else does.
func TestHandoffTriesAnother(t *testing.T) {
	h := openHandoff(t, Send)
	bad, second := h.desk.jobs[0], Paper{Document: Document{Slot: "selfie"}, ID: "D2"}
	good := bad
	good.ID, good.RequestID = "A3", "A3:2"
	whole := h.desk.dossier
	h.desk.dossier.Papers = append(slices.Clone(whole.Papers), second)
	h.desk.fail["store"], h.desk.fail["OBJ-D2"] = docstore.ErrDenied, docstore.ErrDenied
	halted, one := Result{Answer: Halted, Code: "DOCUMENT_STORE_DENIED"}, Result{Answer: Postponed, Code: "DOCUMENT_STORE_DENIED"}
	h.desk.jobs = []Job{bad, good}
	h.round(t.Context())
	if h.round(t.Context()); !slices.Equal(h.desk.settled, []Result{halted}) || len(h.desk.jobs) != 1 {
		t.Fatal("goes on before the wait", h.desk.settled)
	}
	h.now = h.now.Add(time.Minute)
	h.vendor.submit = func(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
		h.desk.held.Object = "OBJ-A3" // The document of the other customer.
		defer func() { h.desk.held.Object = "OBJ" }()
		_, err := in.Open(ctx, "D1")
		return h.vendor.receipt, err
	}
	if h.round(t.Context()); !slices.Equal(h.desk.settled, []Result{halted, {Answer: Filed, Reference: "V1"}}) || h.store != (outage{}) || h.proof != "OBJ-A3" || len(h.desk.jobs) != 0 || !slices.Contains(h.desk.served, "OBJ-A3") {
		t.Fatal("nobody else was tried", h.store, h.proof, h.desk.served)
	}
	h.vendor.submit = func(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
		_, err := in.Open(ctx, "D1")
		return port.VendorReceipt{}, err
	}
	h.desk.jobs = []Job{bad}
	if h.round(t.Context()); h.desk.settled[len(h.desk.settled)-1] != one || h.store.code != "" || h.marks[len(h.marks)-1] != online {
		t.Fatal("the others still wait for it", h.desk.settled, h.store, h.marks)
	}
}

// A store may deny an object that is not there. If it gives out another one, that
// application is the only one in trouble.
func TestHandoffOneDocument(t *testing.T) {
	one, halted := Result{Answer: Postponed, Code: "DOCUMENT_STORE_DENIED"}, Result{Answer: Halted, Code: "DOCUMENT_STORE_DENIED"}
	second := Paper{Document: Document{Slot: "selfie"}, ID: "D2"}
	for name, c := range map[string]struct {
		change func(*handoffRun)
		want   Result
		served []string
	}{
		"nothing to compare":      {func(*handoffRun) {}, halted, []string{"OBJ"}},
		"another of its own":      {func(h *handoffRun) { h.desk.dossier.Papers = append(h.desk.dossier.Papers, second) }, one, []string{"OBJ", "OBJ-D2"}},
		"one that was read":       {func(h *handoffRun) { h.proof = "OBJ-D9" }, one, []string{"OBJ", "OBJ-D9"}},
		"one that is gone by now": {func(h *handoffRun) { h.proof, h.desk.fail["OBJ-D9"] = "OBJ-D9", docstore.ErrDenied }, halted, []string{"OBJ", "OBJ-D9"}},
		"gone, and one of its own": {func(h *handoffRun) {
			h.proof, h.desk.fail["OBJ-D9"] = "OBJ-D9", docstore.ErrDenied
			h.desk.dossier.Papers = append(h.desk.dossier.Papers, second)
		}, one, []string{"OBJ", "OBJ-D9", "OBJ-D2"}},
		"none of its own": {func(h *handoffRun) {
			h.desk.dossier.Papers = append(h.desk.dossier.Papers, second)
			h.desk.fail["OBJ-D2"] = docstore.ErrDenied
		}, halted, []string{"OBJ", "OBJ-D2"}},
		"not ours to open": {func(h *handoffRun) {
			h.desk.dossier.Papers = append(h.desk.dossier.Papers, second)
			h.desk.fail["open D2"] = walletauth.ErrConflict
		}, halted, []string{"OBJ"}},
	} {
		h := openHandoff(t, Send)
		h.desk.fail["store"] = docstore.ErrDenied
		c.change(h)
		h.round(t.Context())
		if !slices.Equal(h.desk.settled, []Result{c.want}) || !slices.Equal(h.desk.served, c.served) || (h.store.code == "") != (c.want == one) {
			t.Error(name, h.desk.settled, h.desk.served, h.store)
		}
	}
	// The store is back, and the object was not there in the first place.
	for name, c := range map[string]struct {
		change func(*handoffRun)
		online bool
	}{
		"missing":       {func(h *handoffRun) { h.desk.fail["store"] = docstore.ErrMissing }, true},
		"others served": {func(h *handoffRun) { h.proof = "OBJ-D9" }, true},
		"still away":    {func(h *handoffRun) { h.proof, h.desk.fail["OBJ-D9"] = "OBJ-D9", docstore.ErrDenied }, false},
	} {
		h := openHandoff(t, Send)
		h.desk.fail["store"] = docstore.ErrDenied
		h.store, h.desk.jobs = outage{code: "DOCUMENT_STORE_DENIED", object: "OBJ", next: h.now, tries: 1}, nil
		c.change(h)
		if h.round(t.Context()); (h.marks[0] == online) != c.online || (h.store.code == "") != c.online {
			t.Error(name, h.marks, h.store)
		}
		// Even with nothing to send the store is looked at, once a minute.
		n := len(h.desk.served)
		h.round(t.Context())
		if h.now = h.now.Add(time.Minute); len(h.desk.served) != n {
			t.Error(name, "asks all the time", h.desk.served)
		}
		if h.round(t.Context()); len(h.desk.served) > n == c.online {
			t.Error(name, "asks the store", h.desk.served)
		}
	}
	// What the tried application says about its object says the same about the store.
	for name, change := range map[string]func(*handoffRun){"missing": func(h *handoffRun) { h.desk.fail["store"] = docstore.ErrMissing }, "served": func(h *handoffRun) { h.proof = "OBJ-D9" }} {
		h := openHandoff(t, Send)
		h.desk.fail["store"], h.desk.fail["OBJ-D8"] = docstore.ErrDenied, docstore.ErrDenied
		h.store = outage{code: "DOCUMENT_STORE_DENIED", object: "OBJ-D8", next: h.now.Add(time.Hour), try: true}
		change(h)
		if h.round(t.Context()); h.store != (outage{}) {
			t.Error(name, h.store)
		}
	}
}

// While the account is refused no application is claimed, and each wait is longer.
func TestHandoffPauses(t *testing.T) {
	h := openHandoff(t, Send)
	refused := error(port.Trouble{Code: "CREDENTIALS", Again: true, Channel: true})
	h.vendor.ready = func() error { return refused }
	var waits []time.Duration
	for range 5 {
		waits = append(waits, h.round(t.Context()))
	}
	if !slices.Equal(waits, []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}) || h.desk.did != nil || h.marks[4] != (Health{"DISCONNECTED", "CREDENTIALS"}) {
		t.Fatal(waits, h.desk.did, h.marks)
	}
	refused = ports.ErrUnknown
	if wait := h.round(t.Context()); wait != 5*time.Minute || h.marks[5] != (Health{"DISCONNECTED", "UNANSWERED"}) || h.reports[5] != "UNANSWERED" {
		t.Fatal(wait, h.marks, h.reports)
	}
	refused = port.Trouble{Code: "BUSY", Channel: true, Wait: time.Hour}
	if wait := h.round(t.Context()); wait != 5*time.Minute {
		t.Fatal("asleep for good", wait)
	}
	refused = nil
	if wait := h.round(t.Context()); wait != 0 || len(h.desk.settled) != 1 || h.marks[7] != online {
		t.Fatal(wait, h.desk.settled, h.marks)
	}
	// It begins again with the shortest wait.
	h.desk.fail["take"] = errAway
	if wait := h.round(t.Context()); wait != time.Minute || h.reports[len(h.reports)-1] != "KYC_TAKE_FAILED" || len(h.marks) != 8 {
		t.Fatal(wait, h.reports, h.marks)
	}
	// After any trouble the account is checked before the next job.
	delete(h.desk.fail, "take")
	checks := h.vendor.checks
	if h.round(t.Context()); h.vendor.checks != checks+1 {
		t.Fatal("goes on without a look")
	}
	h.desk.jobs = []Job{{Task: Find, ID: "A1", RequestID: "A1:2"}, {Task: Find, ID: "A1", RequestID: "A1:2"}}
	h.vendor.err = ports.ErrUnknown
	h.round(t.Context())
	if h.round(t.Context()); h.vendor.checks != checks+2 {
		t.Fatal("goes on without a look after silence", h.vendor.checks)
	}
}

// A process that has to end reports what it knows, and calls that no failure.
func TestHandoffEnds(t *testing.T) {
	h := openHandoff(t, Send)
	ctx, cancel := context.WithCancel(t.Context())
	h.vendor.submit = func(asked context.Context, _ port.Submission) (port.VendorReceipt, error) {
		cancel()
		<-asked.Done()
		return port.VendorReceipt{}, ports.ErrTimeout
	}
	if err := h.Run(ctx); err != nil || !slices.Equal(h.desk.settled, []Result{{Answer: Unclear, Code: "TIMEOUT"}}) || h.desk.ended || len(h.desk.did) != 1 {
		t.Fatal(err, h.desk.settled, h.desk.did)
	}
	h = openHandoff(t, Send)
	h.vendor.ready = func() error { return ports.ErrTimeout }
	if wait := h.round(ctx); wait != 0 || h.reports != nil || h.marks != nil {
		t.Fatal(wait, h.reports, h.marks)
	}
}
