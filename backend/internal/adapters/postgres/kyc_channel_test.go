package postgres

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

var simChannel = kyc.Channel{Provider: "sim", Environment: "sandbox", Level: "L-new", Types: []string{kyc.Individual}, Lease: time.Minute}

// channelOf notes who was called in alarms.
func channelOf(t *testing.T, s *WalletAuth, alarms *[]inbox.Incident) *KycChannel {
	t.Helper()
	sealer, err := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret("a-synthetic-key-of-more-than-32-bytes")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewKycChannel(s, sealer, func(_ context.Context, i inbox.Incident) { *alarms = append(*alarms, i) }, simChannel)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestKycChannelSetup(t *testing.T) {
	s := authFor(t, nil)
	c := channelOf(t, s, new([]inbox.Incident))
	if c.Merger() == nil || c.Listener().Rules == nil {
		t.Error("nobody listens")
	}
	sealer, _ := inbox.NewSealer(inbox.SealKey{Version: 1, Secret: ports.NewSecret("a-synthetic-key-of-more-than-32-bytes")})
	alarm := func(context.Context, inbox.Incident) {}
	for name, open := range map[string]func() (*KycChannel, error){
		"no store":    func() (*KycChannel, error) { return NewKycChannel(nil, sealer, alarm, simChannel) },
		"no provider": func() (*KycChannel, error) { return NewKycChannel(s, sealer, alarm, kyc.Channel{}) },
		"no key":      func() (*KycChannel, error) { return NewKycChannel(s, nil, alarm, simChannel) },
		"no alarm":    func() (*KycChannel, error) { return NewKycChannel(s, sealer, nil, simChannel) },
	} {
		if c, err := open(); c != nil || err != inbox.ErrUnconfigured {
			t.Error(name, err)
		}
	}
}

func TestKycTake(t *testing.T) {
	var job kyc.Job
	var found bool
	who := "worker-1"
	take := func(s *WalletAuth) (err error) {
		job, found, err = channelOf(t, s, new([]inbox.Incident)).Take(t.Context(), who, true)
		return err
	}
	nothing := sqlError("DueKycStep", pgx.ErrNoRows)
	question := rowOf("DueKycLookup", int64(7), "A1", int64(2), "A1:2", "V1", "L1", "INDIVIDUAL")
	due := func(status, stands, reference string) sqlStep {
		return rowOf("DueKycStep", "A1", int64(2), "A1:2", status, int32(1), reference, "L1", stamp(walletAt), false, "U1", "INDIVIDUAL", "OPENING", stands, int64(3))
	}
	heard := due("PENDING", "PENDING_KYC_VENDOR", "")
	heard.values[8] = true
	// The step keeps the level of its first request, whatever the settings say.
	claim, reserve := rowOf("ClaimKycStep", int32(2), stamp(walletAt), "L1"), rowOf("ReserveKycStep", int32(2), stamp(walletAt))
	for name, c := range map[string]struct {
		steps []sqlStep
		task  kyc.Task
	}{
		"first":   {[]sqlStep{due("PENDING", "APPROVED_INTERNAL", ""), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt)), claim}, kyc.Send},
		"again":   {[]sqlStep{due("PENDING", "PENDING_KYC_VENDOR", ""), claim}, kyc.Send},
		"expired": {[]sqlStep{due("SENDING", "PENDING_KYC_VENDOR", ""), reserve}, kyc.Find},
		"unknown": {[]sqlStep{due("UNKNOWN", "PENDING_KYC_VENDOR", ""), reserve}, kyc.Find},
		"heard":   {[]sqlStep{heard, reserve}, kyc.Find},
		"filed":   {[]sqlStep{nothing, question, rowOf("ClaimChannelLookup", int32(2), stamp(walletAt), int32(0), []int64{})}, kyc.Poll},
	} {
		walletPath(t, name, c.steps, nil, take)
		err := walletRun(t, c.steps, nil, take)
		want := kyc.Job{Task: c.task, ID: "A1", Type: "INDIVIDUAL", Version: 2, RequestID: "A1:2", Level: "L1", Owner: who, Attempt: 2, Due: walletAt}
		if c.task == kyc.Poll {
			want.Reference, want.Lookup = "V1", 7
		}
		if err != nil || !found || job != want {
			t.Error(name, job, found, err)
		}
		if err = walletRun(t, c.steps, io.EOF, take); err != walletauth.ErrUnknown || found || job != (kyc.Job{}) {
			t.Error("has it without knowing", name, job, err)
		}
	}
	if err := walletRun(t, []sqlStep{nothing, sqlError("DueKycLookup", pgx.ErrNoRows)}, nil, take); err != nil || found {
		t.Error("nothing to do", job, err)
	}
	// Whoever has looked for it so often tells a person, and goes on.
	var alarms []inbox.Incident
	often := []sqlStep{heard, rowOf("ReserveKycStep", int32(kyc.MostSearches+1), stamp(walletAt))}
	tell := func(s *WalletAuth) (err error) {
		alarms = nil
		job, found, err = channelOf(t, s, &alarms).Take(t.Context(), who, true)
		return err
	}
	if err := walletRun(t, often, nil, tell); err != nil || !found || job.Attempt != kyc.MostSearches+1 || len(alarms) != 1 || alarms[0].Kind != inbox.NeedsPerson || alarms[0].Subject != "kyc:sim:A1:2" ||
		alarms[0].Source != (inbox.Source{Channel: inbox.Query, Reference: "ENDLESS_SEARCH"}) {
		t.Error("nobody was called", job, alarms, err)
	}
	if err := walletRun(t, often, io.EOF, tell); err == nil || alarms != nil {
		t.Error("called without knowing", alarms, err)
	}
	// Whether an application may go is up to the caller.
	for _, sends := range []bool{true, false} {
		runs := &inboxRuns{t: t, args: map[string][]any{}, runs: []inboxRun{{steps: []sqlStep{nothing, sqlError("DueKycLookup", pgx.ErrNoRows)}}}}
		s := authFor(t, nil)
		s.store = New(runs)
		if _, _, err := channelOf(t, s, new([]inbox.Incident)).Take(t.Context(), who, sends); err != nil || !slices.Contains(runs.args["DueKycStep"], any(sends)) {
			t.Error(sends, runs.args["DueKycStep"], err)
		}
	}
	who = "no name"
	if err := take(authFor(t, nil)); err != (walletauth.Refusal{Code: kyc.Invalid}) {
		t.Error("nobody", err)
	}
}

func TestKycSettle(t *testing.T) {
	var plan kyc.Plan
	var alarms []inbox.Incident
	job := kyc.Job{Task: kyc.Send, ID: "A1", Version: 2, Owner: "w1", Attempt: 1}
	in := kyc.Result{Answer: kyc.Filed, Reference: "V1"}
	settle := func(s *WalletAuth) (err error) {
		alarms = nil
		plan, err = channelOf(t, s, &alarms).Settle(t.Context(), job, in)
		return err
	}
	sending, write := asked("SENDING", "w1", "", "", 1, 0), countOf("SettleKycStep", 1)
	filed := []sqlStep{held, sending, write, countOf("AskChannelLookup", 1)}
	walletPath(t, "filed", filed, nil, settle)
	if err := walletRun(t, filed, nil, settle); err != nil || plan.Status != "DONE" || alarms != nil {
		t.Error(plan, alarms, err)
	}
	in = kyc.Result{Answer: kyc.Postponed, Code: "BUSY"}
	walletPath(t, "postponed", []sqlStep{held, sending, write, countOf("ResendKycStep", 1)}, nil, settle)
	if _ = walletRun(t, []sqlStep{held, sending, write, countOf("ResendKycStep", 1)}, nil, settle); !plan.Resend || alarms != nil {
		t.Error(plan, alarms)
	}
	// So many attempts, and those that a person has forgiven.
	closed := countOf("CloseChannelLookup", 1)
	last := asked("SENDING", "w1", "", "", 1, 0)
	last.values[3] = int32(8)
	job.Attempt = 8
	want := inbox.Incident{Kind: inbox.NeedsPerson, Subject: "kyc:sim:A1:2", Source: inbox.Source{Channel: inbox.Query, Reference: "BUSY"}}
	walletPath(t, "failed", []sqlStep{held, last, write, closed}, nil, settle)
	if err := walletRun(t, []sqlStep{held, last, write, closed}, nil, settle); err != nil || plan.Resend || len(alarms) != 1 || alarms[0].Kind != want.Kind || alarms[0].Subject != want.Subject || alarms[0].Source != want.Source {
		t.Error("nobody was called", plan, alarms, err)
	}
	last.values[4] = int32(4)
	if err := walletRun(t, []sqlStep{held, last, write, countOf("ResendKycStep", 1)}, nil, settle); err != nil || !plan.Resend {
		t.Error("counts what was forgiven", plan, err)
	}
	job.Attempt = 1

	// An attempt that was not its fault does not count, however many there were.
	runs := &inboxRuns{t: t, args: map[string][]any{}}
	forgiven := func(answer kyc.Answer) any {
		job.Attempt, last.values[4] = 8, int32(4)
		in = kyc.Result{Answer: answer, Code: "DOCUMENT_STORE_DENIED"}
		runs.runs = []inboxRun{{steps: []sqlStep{held, last, write, countOf("ResendKycStep", 1)}}}
		s := authFor(t, nil)
		s.store = New(runs)
		if err := settle(s); err != nil || !plan.Resend || alarms != nil {
			t.Error(answer, plan, alarms, err)
		}
		return runs.args["ResendKycStep"][0]
	}
	if halted, postponed := forgiven(kyc.Halted), forgiven(kyc.Postponed); halted != int32(5) || postponed != int32(4) {
		t.Error("who pays for the store", halted, postponed)
	}
	job.Attempt = 1

	// A review at another level ends it, and says why.
	in = kyc.Result{Answer: kyc.Mismatched, Code: kyc.LevelChanged}
	walletPath(t, "another level", []sqlStep{held, sending, write, closed}, nil, settle)
	if err := walletRun(t, []sqlStep{held, sending, write, closed}, nil, settle); err != nil || plan != (kyc.Plan{Status: "FAILED", Code: kyc.Divergent}) || len(alarms) != 1 || alarms[0].Source.Reference != kyc.LevelChanged {
		t.Error("nobody was called", plan, alarms, err)
	}
	// What the provider does not show is searched for ever, and tells a person once.
	in = kyc.Result{Answer: kyc.Unclear, Code: kyc.Hidden}
	job.Task, job.Attempt = kyc.Find, 5
	for was, calls := range map[string]int{"TIMEOUT": 1, kyc.Hidden: 0, kyc.Divergent: 0} {
		if err := walletRun(t, []sqlStep{held, asked("UNKNOWN", "w1", "V1", was, 1, 0), write}, nil, settle); err != nil || plan.Status != "UNKNOWN" || plan.Wait == 0 || len(alarms) != calls || calls == 1 && alarms[0].Source.Reference != kyc.Hidden {
			t.Error("not shown", was, plan, alarms, err)
		}
	}
	job.Task, job.Attempt = kyc.Send, 1

	in = kyc.Result{}
	if err := walletRun(t, []sqlStep{held, sending}, nil, settle); err == nil || plan != (kyc.Plan{}) {
		t.Error("nothing was reported", plan)
	}
	in = kyc.Result{Answer: kyc.Filed, Reference: "V1"}
	if err := walletRun(t, []sqlStep{held, sqlError("LockKycStep", pgx.ErrNoRows)}, nil, settle); err != walletauth.ErrConflict {
		t.Error("no such step", err)
	}
	for name, change := range map[string]func([]any, *kyc.Job){
		"provider": func(v []any, _ *kyc.Job) { v[1] = pgText("other") }, "place": func(v []any, _ *kyc.Job) { v[2] = pgText("production") }, "attempt": func(v []any, _ *kyc.Job) { v[3] = int32(2) },
		"owner": func(v []any, _ *kyc.Job) { v[5] = "w2" }, "status": func(v []any, _ *kyc.Job) { v[0] = "UNKNOWN" },
		"search":   func(v []any, j *kyc.Job) { v[0], j.Task, j.Attempt = "UNKNOWN", kyc.Find, 4 },
		"send":     func(v []any, j *kyc.Job) { v[0], v[3], j.Task, j.Attempt = "UNKNOWN", int32(4), kyc.Find, 4 },
		"searcher": func(v []any, j *kyc.Job) { v[0], v[5], j.Task, j.Attempt = "UNKNOWN", "w2", kyc.Find, 5 },
		"no lease": func(v []any, j *kyc.Job) { v[0], v[5], j.Task, j.Attempt = "UNKNOWN", "", kyc.Find, 5 },
	} {
		at, was := asked("SENDING", "w1", "", "", 1, 0), job
		change(at.values, &job)
		if err := walletRun(t, []sqlStep{held, at}, nil, settle); err != walletauth.ErrConflict {
			t.Error("of another", name, err)
		}
		job = was
	}
	// The number of the search proves it, whatever time the job says.
	job.Task, job.Attempt, job.Due = kyc.Find, 5, walletAt.Add(time.Hour)
	if err := walletRun(t, []sqlStep{held, asked("UNKNOWN", "w1", "", "TIMEOUT", 1, 0), write, countOf("AskChannelLookup", 1)}, nil, settle); err != nil {
		t.Error("found", err)
	}
	// A message has come in between, so it is there after all.
	in = kyc.Result{Answer: kyc.Absent}
	told := asked("UNKNOWN", "w1", "", "TIMEOUT", 1, 0)
	told.values[8] = true
	if err := walletRun(t, []sqlStep{held, told, write}, nil, settle); err != nil || plan != (kyc.Plan{Status: "UNKNOWN", Code: "UNCONFIRMED", Wait: inbox.Gap - 4*time.Second}) {
		t.Error("given up in spite of a message", plan, err)
	}
	in = kyc.Result{Answer: kyc.Filed, Reference: "V1"}
	// After a contradiction nobody asks for the decision by himself.
	if err := walletRun(t, []sqlStep{held, asked("UNKNOWN", "w1", "", kyc.Divergent, 1, 0), write}, nil, settle); err != nil || plan.Status != "DONE" {
		t.Error("asks after a contradiction", plan, err)
	}
	job.Task = kyc.Poll
	if err := settle(authFor(t, nil)); err != (walletauth.Refusal{Code: kyc.Invalid}) {
		t.Error("a question about the decision", err)
	}
}

func TestKycRenew(t *testing.T) {
	var got kyc.Job
	job, reference := kyc.Job{Task: kyc.Send, ID: "A1", Version: 2, Owner: "w1", Attempt: 1}, "V1"
	renew := func(s *WalletAuth) (err error) {
		got, err = channelOf(t, s, new([]inbox.Incident)).Renew(t.Context(), job, reference)
		return err
	}
	due := rowOf("RenewKycStep", stamp(walletAt.Add(time.Minute)))
	first := []sqlStep{asked("SENDING", "w1", "", "", 1, 0), due}
	walletPath(t, "renew", first, nil, renew)
	if err := walletRun(t, first, nil, renew); err != nil || got.Reference != "V1" || !got.Due.Equal(walletAt.Add(time.Minute)) || got.Owner != "w1" {
		t.Error(got, err)
	}
	known := asked("SENDING", "w1", "V1", "", 1, 0)
	for _, reference = range []string{"", "V1"} {
		if err := walletRun(t, []sqlStep{known, due}, nil, renew); err != nil || got.Reference != reference {
			t.Error("the same number", got, err)
		}
	}
	reference = "V2"
	if err := walletRun(t, []sqlStep{known}, nil, renew); err != walletauth.ErrConflict || got != (kyc.Job{}) {
		t.Error("a second number", err)
	}
	reference = ""
	if err := walletRun(t, []sqlStep{asked("SENDING", "w2", "", "", 1, 0)}, nil, renew); err != walletauth.ErrConflict {
		t.Error("the step of another one", err)
	}
	reference = "a b"
	if err := renew(authFor(t, nil)); err != (walletauth.Refusal{Code: kyc.Invalid}) {
		t.Error("no number", err)
	}
	job.Task, reference = kyc.Find, ""
	if err := renew(authFor(t, nil)); err != (walletauth.Refusal{Code: kyc.Invalid}) {
		t.Error("a search", err)
	}
}

// channelFact is what is known about the application before.
func channelFact(stage, outcome, source, reference string) []sqlStep {
	none := []any{stage, outcome, "0", false, false, stamp(time.Time{}), "", "0", stamp(time.Time{}), "NONE", "0", []string(nil), source, reference}
	return []sqlStep{countOf("OpenChannelFact", 1), rowOf("LockChannelFact", none...), rowOf("ChannelFactSeals")}
}

func TestKycLearn(t *testing.T) {
	var got string
	var alarms []inbox.Incident
	job := kyc.Job{Task: kyc.Poll, ID: "A1", Version: 2, Reference: "V1", Level: "L1", Owner: "w1", Attempt: 1, Due: walletAt, Lookup: 7}
	d := port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2, Level: "L1", State: port.Approved, At: walletAt}
	learn := func(s *WalletAuth) (err error) {
		alarms = nil
		got, err = channelOf(t, s, &alarms).Learn(t.Context(), job, d)
		return err
	}
	step, last := asked("DONE", "", "V1", "", 1, 0), countOf("SettleChannelLookup", 1)
	save, seal := countOf("SaveChannelFact", 1), countOf("SaveChannelSeal", 1)
	move, event := countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt))
	waiting, renewal := reviewed("PENDING_KYC_VENDOR", 3, false, false), reviewed("PENDING_KYC_VENDOR", 3, false, false)
	renewal.values[2] = "RENEWAL"
	first := channelFact("NONE", "", "", "")
	path := func(at sqlStep, more ...sqlStep) []sqlStep {
		return slices.Concat([]sqlStep{held}, first, []sqlStep{at, step}, first, []sqlStep{save, seal}, more, []sqlStep{last})
	}
	marked := path(waiting)
	marked[5] = asked("DONE", "", "V1", kyc.Divergent, 1, 0)
	// It was not shown before.
	shown := path(waiting, move, event, countOf("DoubtKycStep", 1))
	shown[5] = asked("DONE", "", "V1", kyc.Hidden, 1, 0)
	for name, c := range map[string]struct {
		state port.State
		steps []sqlStep
		want  string
	}{
		"pending":  {port.Pending, path(waiting), "PENDING_KYC_VENDOR"},
		"approved": {port.Approved, path(waiting, move, event), "APPROVED_KYC_VENDOR"},
		"refused":  {port.Rejected, path(waiting, move, event), "REJECTED_KYC_VENDOR"},
		"for good": {port.RejectedFinal, path(waiting, move, event), "REJECTED_KYC_VENDOR"},
		"renewed":  {port.Approved, path(renewal, move, event, move, event), "RENEWED"},
		// A message has asked again. Nothing moves any more.
		"decided already": {port.Approved, path(reviewed("APPROVED_KYC_VENDOR", 4, false, false)), "APPROVED_KYC_VENDOR"},
		"closed":          {port.Pending, path(reviewed("CLOSED", 4, false, false)), "CLOSED"},
		"contradiction":   {port.Approved, marked, "PENDING_KYC_VENDOR"},
		"shown again":     {port.Approved, shown, "APPROVED_KYC_VENDOR"},
	} {
		d.State = c.state
		walletPath(t, name, c.steps, nil, learn)
		if err := walletRun(t, c.steps, nil, learn); err != nil || got != c.want || alarms != nil {
			t.Error(name, got, alarms, err)
		}
		if err := walletRun(t, c.steps, io.EOF, learn); err != walletauth.ErrUnknown || got != "" {
			t.Error("commit", name, got, err)
		}
		// Somebody else has the question by now, so nothing of this may stay.
		late := append(slices.Clone(c.steps[:len(c.steps)-1]), countOf("SettleChannelLookup", 0))
		if err := walletRun(t, late, nil, learn); err != walletauth.ErrConflict || got != "" {
			t.Error("too late", name, got, err)
		}
	}
	// The provider has said something else before, and it was final.
	d.State = port.Rejected
	known := channelFact("FINAL", "APPROVED", "QUERY", "")
	dispute := slices.Concat([]sqlStep{held}, known, []sqlStep{waiting, step}, known, []sqlStep{countOf("DisputeKycStep", 1), last})
	walletPath(t, "dispute", dispute, nil, learn)
	if err := walletRun(t, dispute, nil, learn); err != nil || got != "PENDING_KYC_VENDOR" || len(alarms) != 1 || alarms[0].Subject != "kyc:sim:A1:2" {
		t.Error("nobody was called", got, alarms, err)
	}

	for name, steps := range map[string][]sqlStep{
		"no application": {sqlError("LockKycApplication", pgx.ErrNoRows)},
		"not done":       {waiting, asked("UNKNOWN", "", "V1", "", 1, 0)},
		"another provider": {waiting, func() sqlStep {
			s := asked("DONE", "", "V1", "", 1, 0)
			s.values[1] = pgText("other")
			return s
		}()},
		"another number": {waiting, asked("DONE", "", "V2", "", 1, 0)},
	} {
		if err := walletRun(t, slices.Concat([]sqlStep{held}, first, steps), nil, learn); err != walletauth.ErrConflict {
			t.Error(name, err)
		}
	}
	// Approved, and at another level than it was sent for. The settings of today do
	// not matter. Nothing is kept of it and nothing moves.
	d.State = port.Approved
	for _, level := range []string{"L2", "L-new", "l1", "L1 "} {
		d.Level = level
		if err := walletRun(t, []sqlStep{held, waiting, step, countOf("DisputeKycStep", 1), last}, nil, learn); err != nil || got != "" || len(alarms) != 1 || alarms[0].Source.Reference != kyc.LevelChanged {
			t.Error("judged at another level", level, got, alarms, err)
		}
	}
	d.Level = "L1"
	right, own := d, job
	for name, change := range map[string]func(){"task": func() { job.Task = kyc.Find }, "application": func() { d.ApplicationID = "A2" }, "version": func() { d.Version = 1 }, "number": func() { d.VendorRef = "V2" },
		"no number": func() { d.VendorRef, job.Reference = "", "" }, "no level": func() { d.Level = "" }, "no level at all": func() { d.Level, job.Level = "", "" }} {
		change()
		if err := walletRun(t, nil, nil, learn); err != (walletauth.Refusal{Code: kyc.Invalid}) {
			t.Error("the answer about another", name, err)
		}
		d, job = right, own
	}
}

// An answer that nobody can use moves nothing. What is left to ask, and who hears of
// it, depends on the reason.
func TestKycStall(t *testing.T) {
	var alarms []inbox.Incident
	job, code := kyc.Job{Task: kyc.Poll, ID: "A1", Version: 2, Reference: "V1", Owner: "w1", Attempt: 3, Lookup: 7}, ""
	stall := func(s *WalletAuth) error {
		alarms = nil
		return channelOf(t, s, &alarms).Stall(t.Context(), job, code)
	}
	last := countOf("SettleChannelLookup", 1)
	for name, c := range map[string]struct {
		code, status, was string
		write             []sqlStep
		result            string
		wait              time.Duration
		calls             int
	}{
		"not shown":                {kyc.Hidden, "PENDING_KYC_VENDOR", "", []sqlStep{countOf("DoubtKycStep", 1)}, "", 5 * time.Minute, 1},
		"not shown again":          {kyc.Hidden, "PENDING_KYC_VENDOR", kyc.Hidden, []sqlStep{countOf("DoubtKycStep", 0)}, "", 5 * time.Minute, 0},
		"lost":                     {kyc.Lost, "PENDING_KYC_VENDOR", "", []sqlStep{countOf("DoubtKycStep", 1)}, "", 5 * time.Minute, 1},
		"unclear":                  {"VERDICT_UNCLEAR", "PENDING_KYC_VENDOR", "", []sqlStep{countOf("DoubtKycStep", 1)}, "", 5 * time.Minute, 1},
		"not shown, in a dispute":  {kyc.Hidden, "PENDING_KYC_VENDOR", kyc.Divergent, nil, "NOT_FOUND", 0, 1},
		"not shown, and decided":   {kyc.Hidden, "APPROVED_KYC_VENDOR", "", nil, "NOT_FOUND", 0, 1},
		"another level":            {kyc.LevelChanged, "PENDING_KYC_VENDOR", "", []sqlStep{countOf("DisputeKycStep", 1)}, "MISMATCH", 0, 1},
		"another level, decided":   {kyc.LevelChanged, "APPROVED_KYC_VENDOR", "", []sqlStep{countOf("DisputeKycStep", 1)}, "MISMATCH", 0, 1},
		"another level once again": {kyc.LevelChanged, "PENDING_KYC_VENDOR", kyc.Divergent, []sqlStep{countOf("DisputeKycStep", 1)}, "MISMATCH", 0, 0},
	} {
		code = c.code
		steps := slices.Concat([]sqlStep{held, reviewed(c.status, 3, false, false), asked("DONE", "", "V1", c.was, 1, 0)}, c.write, []sqlStep{last})
		walletPath(t, name, steps, nil, stall)
		runs := &inboxRuns{t: t, args: map[string][]any{}, runs: []inboxRun{{steps: steps}}}
		s := authFor(t, nil)
		s.store = New(runs)
		err := stall(s)
		if want := []any{false, []int64(nil), pgtype.Text{String: c.result, Valid: c.result != ""}, c.wait.Microseconds(), inbox.Gap.Microseconds(), int64(7), "w1", int32(3)}; err != nil || !reflect.DeepEqual(runs.args["SettleChannelLookup"], want) ||
			len(alarms) != c.calls || c.calls == 1 && (alarms[0].Kind != inbox.NeedsPerson || alarms[0].Subject != "kyc:sim:A1:2" || alarms[0].Source != (inbox.Source{Channel: inbox.Query, Reference: c.code})) {
			t.Error(name, runs.args["SettleChannelLookup"], alarms, err)
		}
		late := append(slices.Clone(steps[:len(steps)-1]), countOf("SettleChannelLookup", 0))
		if err = walletRun(t, late, nil, stall); err != walletauth.ErrConflict || alarms != nil {
			t.Error("too late", name, alarms, err)
		}
	}
	code = kyc.Hidden
	for name, steps := range map[string][]sqlStep{
		"no application": {sqlError("LockKycApplication", pgx.ErrNoRows)},
		"not done":       {reviewed("PENDING_KYC_VENDOR", 3, false, false), asked("UNKNOWN", "", "V1", "", 1, 0)},
		"another number": {reviewed("PENDING_KYC_VENDOR", 3, false, false), asked("DONE", "", "V2", "", 1, 0)},
	} {
		if err := walletRun(t, slices.Concat([]sqlStep{held}, steps), nil, stall); err != walletauth.ErrConflict || alarms != nil {
			t.Error(name, alarms, err)
		}
	}
	for _, code = range []string{"", "no word", kyc.Divergent} {
		if err := walletRun(t, nil, nil, stall); err != (walletauth.Refusal{Code: kyc.Invalid}) {
			t.Error("for no reason", code, err)
		}
	}
	code, job.Task = kyc.Hidden, kyc.Find
	if err := walletRun(t, nil, nil, stall); err != (walletauth.Refusal{Code: kyc.Invalid}) {
		t.Error("a search", err)
	}
}

// How a question ends says whether anybody asks again.
func TestKycQuestionEnds(t *testing.T) {
	type end struct {
		result string
		wait   time.Duration
	}
	for name, c := range map[string]struct {
		state  port.State
		status string
		code   string
		known  string
		want   end
	}{
		"pending":       {port.Pending, "PENDING_KYC_VENDOR", "", "", end{"", 5 * time.Minute}},
		"final":         {port.Approved, "PENDING_KYC_VENDOR", "", "", end{"FINAL", 0}},
		"contradiction": {port.Rejected, "PENDING_KYC_VENDOR", "", "APPROVED", end{"DIVERGENT", 0}},
		"marked":        {port.Pending, "PENDING_KYC_VENDOR", kyc.Divergent, "", end{"CLOSED", 0}},
		"closed":        {port.Pending, "CLOSED", "", "", end{"CLOSED", 0}},
		"closed, final": {port.Approved, "CLOSED", "", "", end{"FINAL", 0}},
	} {
		facts := channelFact("NONE", "", "", "")
		between := []sqlStep{countOf("SaveChannelFact", 1), countOf("SaveChannelSeal", 1)}
		if c.known != "" {
			facts, between = channelFact("FINAL", c.known, "QUERY", ""), []sqlStep{countOf("DisputeKycStep", 1)}
		} else if name == "final" {
			between = append(between, countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt)))
		}
		runs := &inboxRuns{t: t, args: map[string][]any{}, runs: []inboxRun{{steps: slices.Concat([]sqlStep{held}, facts, []sqlStep{reviewed(c.status, 3, false, false), asked("DONE", "", "V1", c.code, 1, 0)}, facts, between, []sqlStep{countOf("SettleChannelLookup", 1)})}}}
		s := authFor(t, nil)
		s.store = New(runs)
		_, err := channelOf(t, s, new([]inbox.Incident)).Learn(t.Context(), kyc.Job{Task: kyc.Poll, ID: "A1", Version: 2, Reference: "V1", Level: "L1", Owner: "w1", Attempt: 3, Lookup: 7},
			port.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 2, Level: "L1", State: c.state, At: walletAt})
		if want := []any{false, []int64(nil), pgtype.Text{String: c.want.result, Valid: c.want.result != ""}, c.want.wait.Microseconds(), inbox.Gap.Microseconds(), int64(7), "w1", int32(3)}; err != nil || !reflect.DeepEqual(runs.args["SettleChannelLookup"], want) {
			t.Error(name, runs.args["SettleChannelLookup"], err)
		}
	}
}

func TestKycHeard(t *testing.T) {
	hook, answer := inbox.Source{Channel: inbox.Webhook, Reference: "E1"}, inbox.Source{Channel: inbox.Query}
	about := inbox.Decision("sim", port.Decision{ApplicationID: "A1", Version: 2, VendorRef: "V1", State: port.Approved})
	unread := inbox.Evidence{Fact: inbox.Fact{Subject: "unreadable:sim:E1"}}
	for name, c := range map[string]struct {
		change inbox.Change
		steps  []sqlStep
		want   string
		calls  int
	}{
		"answer":        {inbox.Change{Evidence: about, Disposition: inbox.Applied, Source: answer}, nil, "kyc:sim:A1:2", 0},
		"contradiction": {inbox.Change{Evidence: about, Disposition: inbox.Divergent, Source: answer}, []sqlStep{countOf("DisputeKycStep", 1)}, "kyc:sim:A1:2", 1},
		"unreadable":    {inbox.Change{Evidence: unread, Disposition: inbox.Unreadable, Source: hook}, nil, "unreadable:sim:E1", 1},
	} {
		for _, broken := range []bool{false, true} {
			if broken {
				if c.steps == nil {
					continue
				}
				c.steps = []sqlStep{sqlError(c.steps[0].name, io.EOF)}
			}
			var alarms []inbox.Incident
			err := walletRun(t, c.steps, nil, func(s *WalletAuth) error {
				return s.store.WithinFacts(t.Context(), func(f *Facts) error {
					got, err := channelOf(t, s, &alarms).Heard(t.Context(), &InboxTx{f, "issuer"}, c.change)
					if got != c.want {
						t.Error(name, got)
					}
					return err
				})
			})
			if (err != nil) != broken || len(alarms) != c.calls || c.calls == 1 && alarms[0].Source != c.change.Source {
				t.Error(name, alarms, err)
			}
		}
	}
}

// A message names a request that this provider has got from here, or nobody asks.
func TestKycListener(t *testing.T) {
	knows, hurry, elsewhere := rowOf("KnowsKycRequest", true, "L1"), countOf("HurryKycStep", 1), rowOf("KnowsKycRequest", true, "L2")
	level := "L1"
	message := func(provider string) inbox.Event {
		return inbox.Event{Key: inbox.Key{Provider: provider, EventID: "E1"}, Kind: ports.EventDecision, Evidence: inbox.Decision(provider, port.Decision{ApplicationID: "A1", Version: 2, Level: level, VendorRef: "V9", State: port.Approved})}
	}
	var got inbox.Standing
	hear := func(provider string) func(*WalletAuth) error {
		return func(s *WalletAuth) error {
			l := channelOf(t, s, new([]inbox.Incident)).Listener()
			rule := l.Rules[ports.EventDecision]
			if l.Environment != "sandbox" || len(l.Rules) != 1 || rule.Lock(message(provider)) != "kyc:A1:2" {
				t.Error(l.Environment, rule.Lock(message(provider)))
			}
			return s.store.WithinFacts(t.Context(), func(f *Facts) (err error) {
				got, err = rule.Knows(t.Context(), &InboxTx{f, "issuer"}, message(provider))
				return err
			})
		}
	}
	for name, c := range map[string]struct {
		provider string
		steps    []sqlStep
		want     inbox.Standing
	}{
		"known":          {"sim", []sqlStep{knows, hurry}, inbox.Recorded},
		"ended":          {"sim", []sqlStep{rowOf("KnowsKycRequest", false, "L1"), hurry}, inbox.Ended},
		"another level":  {"sim", []sqlStep{elsewhere, countOf("DisputeKycStep", 1)}, inbox.Ended},
		"unknown":        {"sim", []sqlStep{sqlError("KnowsKycRequest", pgx.ErrNoRows)}, inbox.Stranger},
		"other provider": {"other", nil, inbox.Stranger},
	} {
		if err := walletRun(t, c.steps, nil, hear(c.provider)); err != nil || got != c.want {
			t.Error(name, got, err)
		}
	}
	level = "" // It says nothing about the level, so it is only a reason to ask.
	if err := walletRun(t, []sqlStep{knows, hurry}, nil, hear("sim")); err != nil || got != inbox.Recorded {
		t.Error("without a level", got, err)
	}
	level = "L1"
	for _, steps := range [][]sqlStep{{sqlError("KnowsKycRequest", io.EOF)}, {knows, sqlError("HurryKycStep", io.EOF)}, {elsewhere, sqlError("DisputeKycStep", io.EOF)}} {
		if err := walletRun(t, steps, nil, hear("sim")); !errors.Is(err, io.EOF) {
			t.Error(err)
		}
	}
}

func TestKycBacklog(t *testing.T) {
	var got kyc.Backlog
	read := func(s *WalletAuth) (err error) {
		got, err = s.KycBacklog(t.Context())
		return err
	}
	steps := []sqlStep{rowOf("KycBacklog", int64(1), int64(2), int64(3), int64(4), int64(5), int64(6), int64(7), int64(8), int64(9), stamp(walletAt))}
	walletPath(t, "backlog", steps, nil, read)
	if err := walletRun(t, steps, nil, read); err != nil || got != (kyc.Backlog{Waiting: 1, Reviewing: 2, Unsent: 3, Failed: 4, Lost: 5, Doubtful: 6, Divergent: 7, Heard: 8, Endless: 9, Oldest: walletAt}) {
		t.Error(got, err)
	}
}
