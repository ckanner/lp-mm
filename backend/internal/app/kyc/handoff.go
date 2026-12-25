package kyc

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// Unconfigured means that no provider is set up. Then nothing is claimed, and the
// applications wait after the internal approval. Nothing answers in its place.
const Unconfigured = "NOT_CONFIGURED"

const (
	reportTime = 10 * time.Second // To write down what has become of a job, also while the process ends.
	lookTime   = 10 * time.Second // To see whether the store is back. The questions wait meanwhile.
	checkEvery = time.Minute      // Between two checks of the account at the provider.
	mostPause  = 5 * time.Minute
)

// Health is the last look at the provider, for the operations desk. Code is one
// word and only missing while the provider answers.
type Health struct{ Status, Code string }

func healthOf(code string) Health {
	switch code {
	case "":
		return Health{Status: "ONLINE"}
	case Unconfigured:
		return Health{"UNKNOWN", code}
	case "BUSY", "DOCUMENT_STORE_DENIED", "DOCUMENT_STORE_TIMEOUT", "DOCUMENT_STORE_FAILED":
		return Health{"DEGRADED", code} // The provider is there, and is asked for its decisions.
	}
	return Health{"DISCONNECTED", code}
}

// Dossier is what an application version says. Its documents are named only.
type Dossier struct {
	ports.Redacted
	Fields map[string]string `json:"fields"`
	Papers []Paper           `json:"-"`
}

// ErrSealed is an application that the keys of this process do not open.
var ErrSealed = errors.New("the application does not open")

// Registry is where the process that speaks to the provider finds its work and
// reports it. CONFLICT means that the job belongs to somebody else by now.
type Registry interface {
	// Without sends it hands out no SEND.
	Take(ctx context.Context, worker string, sends bool) (Job, bool, error)
	// Dossier and Open need a SEND that is still the caller's. Each document that is
	// opened leaves a record of who has read it and for which request. The dossier
	// may be ErrSealed.
	Dossier(context.Context, Job) (Dossier, error)
	Open(ctx context.Context, job Job, document string) (Held, error)
	Renew(ctx context.Context, job Job, reference string) (Job, error)
	Settle(context.Context, Job, Result) (Plan, error)
	Learn(context.Context, Job, port.Decision) (string, error)
	// Stall reports a POLL whose answer decides nothing and needs a person. The question
	// is asked again later, except after LevelChanged.
	Stall(ctx context.Context, job Job, code string) error
}

// Handoff takes approved applications to the provider and asks for its decisions.
// It may be stopped at any point: whatever it has not reported is looked up by the
// number of the request, and never just sent again.
type Handoff struct {
	Entity   string
	Worker   string // Another one for each process.
	Registry Registry
	Files    docstore.Keeper // Only read, and only the clean area.
	Provider port.Provider   // Without one nothing is done.
	Mark     func(context.Context, Health) error
	Timeout  time.Duration // Of one job.
	Idle     time.Duration
	Now      func() time.Time
	Wait     func(context.Context, time.Duration)
	Report   func(code string) // Receives codes only.

	fresh  time.Time // Until then the account counts as checked.
	paused int       // In a row.
	proof  string    // The last object that the store has given out.
	store  outage
}

// outage is a time in which our own store gives out no document. Nothing is sent then,
// but the provider is still asked for its decisions. After each wait one application is
// tried: the object that was denied may never have been there, and only another one can
// tell.
type outage struct {
	code   string // Missing while the store works.
	object string // It was not given out.
	next   time.Time
	tries  int  // In a row.
	try    bool // One application may go.
}

// halt is the reason not to go on with the next job at once.
type halt struct {
	code  string
	wait  time.Duration
	whole bool // Every other job would meet the same, so the desk is told.
}

// Run ends with ctx.
func (h *Handoff) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		h.Wait(ctx, h.round(ctx))
	}
	return nil
}

// round does one job at most and says how long to wait.
func (h *Handoff) round(ctx context.Context) time.Duration {
	if h.Provider == nil {
		h.mark(ctx, Unconfigured)
		return checkEvery
	}
	sends := h.sends(ctx)
	if !h.Now().Before(h.fresh) {
		if stop := h.ready(ctx); stop.code != "" {
			return h.pause(ctx, stop)
		}
		h.mark(ctx, h.store.code)
		h.fresh = h.Now().Add(checkEvery)
	}
	job, found, err := h.Registry.Take(ctx, h.Worker, sends)
	if err != nil {
		return h.pause(ctx, halt{code: "KYC_TAKE_FAILED"})
	}
	if stop := h.work(ctx, job, found); stop.code != "" {
		return h.pause(ctx, stop)
	}
	h.paused = 0
	if !found {
		return h.Idle
	}
	return 0
}

// ready looks at the account.
func (h *Handoff) ready(ctx context.Context) halt {
	ctx, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()
	if err := h.Provider.Ready(ctx); err != nil {
		out, stop := h.judged(err)
		return halt{out.Code, stop.wait, true}
	}
	return halt{}
}

// sends tells whether an application may go. While the store is away that takes a wait,
// and then a look at the store or the one application that is tried.
func (h *Handoff) sends(ctx context.Context) bool {
	if h.store.code != "" && !h.Now().Before(h.store.next) {
		h.store.next, h.store.try = h.Now().Add(checkEvery), true
		ctx, cancel := context.WithTimeout(ctx, lookTime)
		defer cancel()
		if _, err := h.Files.Get(ctx, docstore.Clean, h.store.object); err == nil || errors.Is(err, docstore.ErrMissing) || h.serves(ctx) {
			h.back()
		}
	}
	return h.store.code == "" || h.store.try
}

// back notes that the store works. The desk hears of it with the next check.
func (h *Handoff) back() {
	if h.store.code != "" {
		h.store, h.fresh = outage{}, time.Time{}
	}
}

// longer is the wait after so many failures in a row.
func longer(tries int) time.Duration { return min(checkEvery<<min(tries, 3), mostPause) }

// serves tells whether the store still gives out what it has given out before.
func (h *Handoff) serves(ctx context.Context) bool {
	if h.proof == "" {
		return false
	}
	_, err := h.Files.Get(ctx, docstore.Clean, h.proof)
	return err == nil
}

// pause waits longer each time. After it the account is checked first.
func (h *Handoff) pause(ctx context.Context, why halt) time.Duration {
	if ctx.Err() != nil {
		return 0 // The process ends, and that is no failure.
	}
	h.Report(why.code)
	if why.whole {
		h.mark(ctx, why.code)
	}
	h.fresh = time.Time{}
	wait := longer(h.paused)
	h.paused++
	return min(max(wait, why.wait), mostPause)
}

func (h *Handoff) mark(ctx context.Context, code string) {
	if h.Mark(ctx, healthOf(code)) != nil && ctx.Err() == nil {
		h.Report("KYC_HEALTH_UNSAVED")
	}
}

// work does the job and reports it, also when the process has to end meanwhile.
func (h *Handoff) work(ctx context.Context, job Job, found bool) halt {
	if !found {
		return halt{}
	}
	asking, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()
	if job.Task == Poll {
		return h.poll(ctx, asking, job)
	}
	do := h.find
	if job.Task == Send {
		do = h.send
	}
	out, stop := do(asking, job)
	if out.Answer == "" {
		return stop
	}
	if out.Code != "" {
		h.Report(out.Code)
	}
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), reportTime)
	defer done()
	if _, err := h.Registry.Settle(ctx, job, out); err != nil {
		return h.lost(err)
	}
	return stop
}

// lost is what follows after the registry has refused. The job is left alone at
// once, whatever the reason. If somebody else has it the next one can follow.
func (h *Handoff) lost(err error) halt {
	if errors.Is(err, walletauth.ErrConflict) {
		h.Report("KYC_STEP_LOST")
		return halt{}
	}
	return halt{code: "KYC_REPORT_FAILED"}
}

// judged reads a failure of the provider. Only a Trouble is certain, and a review at
// another level. Before the next job the account is checked, so that a provider that
// is away is left alone.
func (h *Handoff) judged(err error) (Result, halt) {
	h.fresh = time.Time{}
	t, certain := errors.AsType[port.Trouble](err)
	switch {
	case errors.Is(err, port.ErrLevel):
		return Result{Answer: Mismatched, Code: LevelChanged}, halt{}
	case errors.Is(err, port.ErrHidden):
		return Result{Answer: Unclear, Code: Hidden}, halt{}
	case !certain && errors.Is(err, ports.ErrTimeout):
		return Result{Answer: Unclear, Code: "TIMEOUT"}, halt{}
	case !certain:
		return Result{Answer: Unclear, Code: "UNANSWERED"}, halt{}
	case t.Channel:
		return Result{Answer: Postponed, Code: t.Code}, halt{t.Code, t.Wait, true}
	case t.Again:
		return Result{Answer: Postponed, Code: t.Code}, halt{}
	}
	return Result{Answer: Refused, Code: t.Code}, halt{}
}

func (h *Handoff) send(ctx context.Context, job Job) (Result, halt) {
	what, err := h.Registry.Dossier(ctx, job)
	if errors.Is(err, ErrSealed) {
		return Result{Answer: Refused, Code: "APPLICATION_SEALED"}, halt{}
	}
	if err != nil {
		return Result{}, h.lost(err)
	}
	var gone error   // It is not ours any more, or nobody can say so.
	var stuck Result // A document cannot be read. So nothing was handed in.
	in := port.Submission{RequestID: job.RequestID, ApplicationID: job.ID, Version: int(job.Version), ApplicantType: job.Type, Level: job.Level, Fields: map[string]ports.Secret{}, VendorRef: job.Reference,
		Hold: func(ctx context.Context, reference string) error {
			if gone == nil {
				_, gone = h.Registry.Renew(ctx, job, reference)
			}
			return gone
		},
		Open: func(ctx context.Context, id string) (out []byte, err error) {
			var held Held
			if held, gone = h.Registry.Open(ctx, job, id); gone != nil {
				return nil, gone
			}
			if out, err = h.open(ctx, held); err != nil {
				stuck = h.stuck(ctx, job, held, what.Papers, err)
			}
			return out, err
		}}
	for name, value := range what.Fields {
		in.Fields[name] = ports.NewSecret(value)
	}
	for _, p := range what.Papers {
		in.Documents = append(in.Documents, port.Document{DocumentID: p.ID, Slot: p.Slot, OwnerID: p.Owner, SHA256: p.SHA256, MediaType: p.MediaType})
	}
	receipt, err := h.Provider.SubmitApplication(ctx, in)
	switch {
	case gone != nil:
		return Result{}, h.lost(gone)
	case stuck.Answer != "":
		return stuck, halt{}
	case err != nil:
		return h.judged(err)
	case !receipt.Filed:
		return Result{Answer: Unclear, Code: "UNANSWERED"}, halt{}
	}
	return Result{Answer: Filed, Reference: receipt.VendorRef}, halt{}
}

// open reads the very bytes that were scanned.
func (h *Handoff) open(ctx context.Context, held Held) ([]byte, error) {
	sealed, err := h.Files.Get(ctx, docstore.Clean, held.Object)
	if err != nil {
		return nil, err
	}
	h.proof = held.Object
	h.back()
	plain, ok := unseal(held.Key, place(h.Entity, held.UID, held.Paper), sealed)
	if !ok {
		return nil, errDamaged
	}
	return plain, nil
}

// stuck tells a document that nobody can read from a store that is away. The first is
// about this application alone. The second is not its fault, and stops the sending. Not
// every store says that an object is missing: it may just deny it. So another object
// decides, and if none was read before, then one of the same application.
func (h *Handoff) stuck(ctx context.Context, job Job, held Held, all []Paper, err error) Result {
	code := failure(err)
	if errors.Is(err, errDamaged) || errors.Is(err, docstore.ErrMissing) {
		h.back()
		return Result{Answer: Refused, Code: code}
	}
	served := h.serves(ctx)
	for _, p := range all {
		if served || p.ID == held.ID {
			continue
		}
		if other, lost := h.Registry.Open(ctx, job, p.ID); lost == nil {
			h.proof = other.Object
			served = h.serves(ctx)
		}
	}
	if served {
		h.back()
		return Result{Answer: Postponed, Code: code}
	}
	h.store = outage{code: code, object: held.Object, next: h.Now().Add(longer(h.store.tries)), tries: h.store.tries + 1}
	h.fresh = time.Time{} // The desk hears of it at once.
	return Result{Answer: Halted, Code: code}
}

// review is what the job is about, at the level that it was sent for.
func (j Job) review() port.Review {
	return port.Review{RequestID: j.RequestID, VendorRef: j.Reference, Level: j.Level}
}

func (h *Handoff) find(ctx context.Context, job Job) (Result, halt) {
	receipt, err := h.Provider.FindReview(ctx, job.review())
	switch {
	case errors.Is(err, ports.ErrNotFound):
		return Result{Answer: Absent}, halt{}
	case err != nil:
		out, stop := h.judged(err)
		if out.Answer != Mismatched {
			out.Answer = Unclear // Nothing was sent, but nothing is known either.
		}
		return out, stop
	case !receipt.Filed:
		return Result{Answer: Unfinished, Reference: receipt.VendorRef}, halt{}
	}
	return Result{Answer: Filed, Reference: receipt.VendorRef}, halt{}
}

// poll leaves a question that has no answer to the end of its lease. Then it is
// asked again. An answer that nobody can use is reported, so that a person looks.
func (h *Handoff) poll(ctx, asking context.Context, job Job) halt {
	decision, err := h.Provider.QueryStatus(asking, job.review())
	if err == nil && decision.Level == "" {
		err = ports.ErrUpstream // It does not say what it has reviewed.
	}
	useless := ""
	if err != nil {
		out, stop := h.judged(err)
		switch {
		case errors.Is(err, ports.ErrNotFound):
			out.Code, useless = Lost, Lost
		case out.Answer == Refused, out.Answer == Mismatched, out.Code == Hidden:
			useless = out.Code
		}
		h.Report(out.Code)
		if useless == "" {
			return stop
		}
	}
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), reportTime)
	defer done()
	if useless != "" {
		err = h.Registry.Stall(ctx, job, useless)
	} else {
		_, err = h.Registry.Learn(ctx, job, decision)
	}
	if err != nil {
		return h.lost(err)
	}
	return halt{}
}
