package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// KycChannel hands out the requests to one provider and records its answers. It
// sends nothing itself. Any number of processes may work on the same steps. A
// crash at any point leaves the request under its number, for the next Take.
type KycChannel struct {
	auth    *WalletAuth
	channel kyc.Channel
	merger  *inbox.Merger[*InboxTx]
	alarm   inbox.Alarm
}

// NewKycChannel refuses to work without a provider. Then the applications stay
// where the internal approval has left them.
func NewKycChannel(auth *WalletAuth, sealer *inbox.Sealer, alarm inbox.Alarm, channel kyc.Channel) (*KycChannel, error) {
	c := &KycChannel{auth: auth, channel: channel, alarm: alarm}
	var err error
	if auth == nil || !channel.Valid() {
		return nil, inbox.ErrUnconfigured
	}
	c.merger, err = inbox.NewMerger(sealer, c.Heard, alarm)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// kycRequest is the number of a version at the provider, for all attempts.
func kycRequest(id string, version int64) string { return fmt.Sprintf("%s:%d", id, version) }

// guard keeps everybody else away from the request: other answers, messages and
// the staff.
func (d kycDesk) guard(ctx context.Context, f *Facts, id string, version int64) error {
	return f.guard(ctx, d.entity, "kyc:"+kycRequest(id, version))
}

// Take gives the caller the step that has waited longest, or nothing. Sending and
// searching come before the questions about a decision. The first request also
// moves the application on. What somebody has sent and not reported in his time is
// looked up, and never sent again right away. So is what waits to go out again while
// the provider speaks of it. Without sends nothing is handed out to go.
func (c *KycChannel) Take(ctx context.Context, worker string, sends bool) (job kyc.Job, found bool, err error) {
	if !identifier.MatchString(worker) {
		return job, false, walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	var endless bool
	err = s.decide(ctx, "take kyc step", func(f *Facts) (walletauth.Refusal, error) {
		job, found, endless = kyc.Job{}, false, false
		row, err := f.q.DueKycStep(ctx, db.DueKycStepParams{EntityID: s.entity, ApplicantTypes: c.channel.Types, Provider: c.channel.Provider, Environment: c.channel.Environment, Sends: sends})
		if errors.Is(err, pgx.ErrNoRows) {
			job, err = c.question(ctx, f, worker)
			found = err == nil && job.Task != ""
			return granted, err
		}
		if err != nil {
			return granted, err
		}
		job = kyc.Job{Task: kyc.Find, ID: row.ApplicationID, Type: row.ApplicantType, Version: row.Version, RequestID: row.RequestID, Reference: row.ExternalReference, Level: row.Level, Owner: worker}
		lease := c.channel.Lease.Microseconds()
		if row.Status != "PENDING" || row.Heard {
			held, err := f.q.ReserveKycStep(ctx, db.ReserveKycStepParams{EntityID: s.entity, ApplicationID: row.ApplicationID, Version: row.Version, LeaseOwner: worker, LeaseUs: lease})
			job.Attempt, job.Due, found = held.Searches, moment(held.DueAt), err == nil
			endless = kyc.Endless(held.Searches)
			return granted, err
		}
		job.Task = kyc.Send
		if row.Stands == kyc.ApprovedInternal {
			at := application{db.LockKycApplicationRow{Status: row.Stands, Revision: row.Revision}, row.ApplicationID, row.Version}
			if _, err = s.advance(ctx, f, &at, db.MoveKycApplicationParams{Status: kyc.PendingVendor}, db.AddKycReviewParams{Actor: worker, Source: bySystem}); err != nil {
				return granted, err
			}
		}
		claim, err := f.q.ClaimKycStep(ctx, db.ClaimKycStepParams{EntityID: s.entity, ApplicationID: row.ApplicationID, Version: row.Version, Provider: c.channel.Provider,
			Environment: c.channel.Environment, Level: c.channel.Level, LeaseOwner: worker, LeaseUs: lease})
		job.Attempt, job.Due, job.Level, found = claim.Attempts, moment(claim.DueAt), claim.Level, err == nil
		return granted, err
	})
	if err != nil {
		return kyc.Job{}, false, err
	}
	if endless {
		c.needed(ctx, job.ID, job.Version, inbox.Source{Channel: inbox.Query, Reference: "ENDLESS_SEARCH"})
	}
	return job, found, nil
}

// question gives the caller the next decision to ask for, or an empty job.
func (c *KycChannel) question(ctx context.Context, f *Facts, worker string) (kyc.Job, error) {
	row, err := f.q.DueKycLookup(ctx, db.DueKycLookupParams{EntityID: c.auth.entity, ApplicantTypes: c.channel.Types, Provider: c.channel.Provider, Environment: c.channel.Environment})
	if errors.Is(err, pgx.ErrNoRows) {
		return kyc.Job{}, nil
	}
	if err != nil {
		return kyc.Job{}, err
	}
	claim, err := f.q.ClaimChannelLookup(ctx, db.ClaimChannelLookupParams{LookupID: row.LookupID, ClaimedBy: worker, LeaseUs: c.channel.Lease.Microseconds()})
	return kyc.Job{Task: kyc.Poll, ID: row.ApplicationID, Type: row.ApplicantType, Version: row.Version, RequestID: row.RequestID, Reference: row.ExternalReference, Level: row.Level,
		Owner: worker, Attempt: claim.Attempts, Due: moment(claim.ClaimedUntil), Lookup: row.LookupID}, err
}

// taken is the status of a step while somebody has it for the task.
var taken = map[kyc.Task]string{kyc.Send: "SENDING", kyc.Find: "UNKNOWN"}

// theirs is the step of a job while the caller still has it. Whoever comes too
// late may not write anything: the step belongs to somebody else by now. The number
// of the claim says so, and never a time, which others may move.
func (c *KycChannel) theirs(ctx context.Context, f *Facts, job kyc.Job) (db.LockKycStepRow, bool, error) {
	at, err := c.auth.step(ctx, f, job.ID, job.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, false, nil
	}
	number := at.Attempts
	if job.Task == kyc.Find {
		number = at.Searches
	}
	return at, at.LeaseOwner == job.Owner && at.Status == taken[job.Task] && number == job.Attempt && c.has(at), err
}

// has tells whether the request went to this provider.
func (c *KycChannel) has(at db.LockKycStepRow) bool {
	return at.Provider.String == c.channel.Provider && at.Environment.String == c.channel.Environment
}

// Renew keeps a SEND for another while. The number of the provider goes in as
// soon as it is known, before anything else is sent under it.
func (c *KycChannel) Renew(ctx context.Context, job kyc.Job, reference string) (kyc.Job, error) {
	if job.Task != kyc.Send || reference != "" && !identifier.MatchString(reference) {
		return kyc.Job{}, walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	err := s.decide(ctx, "renew kyc step", func(f *Facts) (walletauth.Refusal, error) {
		at, mine, err := c.theirs(ctx, f, job)
		if err != nil || !mine || reference != "" && at.ExternalReference != "" && at.ExternalReference != reference {
			return walletauth.ErrConflict, err
		}
		due, err := f.q.RenewKycStep(ctx, db.RenewKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, LeaseUs: c.channel.Lease.Microseconds(), ExternalReference: reference})
		job.Due = moment(due)
		return granted, err
	})
	if err != nil {
		return kyc.Job{}, err
	}
	if reference != "" {
		job.Reference = reference
	}
	return job, nil
}

// Settle ends a SEND or a FIND. It says what has become of the step. Once the
// provider has the request, its decision is the next question.
func (c *KycChannel) Settle(ctx context.Context, job kyc.Job, r kyc.Result) (plan kyc.Plan, err error) {
	if job.Task != kyc.Send && job.Task != kyc.Find {
		return plan, walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	var wrong error
	var over bool   // Nobody can ask about it any more.
	var hidden bool // Since this answer.
	err = s.decide(ctx, "settle kyc step", func(f *Facts) (walletauth.Refusal, error) {
		plan, wrong = kyc.Plan{}, nil
		if err := s.guard(ctx, f, job.ID, job.Version); err != nil {
			return granted, err
		}
		at, mine, err := c.theirs(ctx, f, job)
		if err != nil || !mine {
			return walletauth.ErrConflict, err
		}
		plan, wrong = r.Settle(kyc.Step{Status: at.Status, Reference: at.ExternalReference, Code: at.ErrorCode, Tries: int(at.Attempts - at.Forgiven), Since: at.Now.Time.Sub(at.SentAt.Time),
			Heard: at.Heard, Asked: at.Now.Time.Sub(at.SearchedAt.Time)})
		if wrong != nil {
			return granted, nil
		}
		done := plan.Status == "DONE"
		over = plan.Status == "FAILED" && !plan.Resend
		hidden = plan.Code == kyc.Hidden && at.ErrorCode != kyc.Hidden
		wait := pgtype.Int8{Int64: plan.Wait.Microseconds(), Valid: plan.Wait > 0 && !done}
		if err = f.q.SettleKycStep(ctx, db.SettleKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, Status: plan.Status, ErrorCode: plan.Code, ExternalReference: r.Reference, WaitUs: wait}); err != nil {
			return granted, err
		}
		if plan.Resend {
			if plan.Forgive {
				at.Forgiven++
			}
			err = f.q.ResendKycStep(ctx, db.ResendKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, Forgiven: at.Forgiven, WaitUs: wait.Int64})
		}
		if done && plan.Wait > 0 {
			_, err = f.q.AskChannelLookup(ctx, db.AskChannelLookupParams{EntityID: s.entity, Provider: c.channel.Provider, Environment: c.channel.Environment, Kind: string(ports.EventDecision),
				Reference: kycRequest(job.ID, job.Version), Recorded: true, WaitUs: plan.Wait.Microseconds(), GapUs: inbox.Gap.Microseconds()})
		}
		if over {
			// A message that comes later is counted at the step.
			err = f.q.CloseChannelLookup(ctx, db.CloseChannelLookupParams{EntityID: s.entity, Kind: string(ports.EventDecision), Reference: kycRequest(job.ID, job.Version)})
		}
		return granted, err
	})
	if err == nil {
		err = wrong
	}
	if err != nil {
		return kyc.Plan{}, err
	}
	if over || hidden {
		why := plan.Code
		if r.Answer == kyc.Mismatched {
			why = r.Code
		}
		c.needed(ctx, job.ID, job.Version, inbox.Source{Channel: inbox.Query, Reference: why})
	}
	return plan, nil
}

// needed calls a person. The numbers name the application and nobody in it.
func (c *KycChannel) needed(ctx context.Context, id string, version int64, from inbox.Source) string {
	subject := inbox.Decision(c.channel.Provider, port.Decision{ApplicationID: id, Version: int(version)}).Fact.Subject
	c.alarm(ctx, inbox.Incident{Kind: inbox.NeedsPerson, Subject: subject, Source: from})
	return subject
}

// Learn records what the provider has answered to our own question, and moves
// the application on if that was the decision. A question that a message has
// caused may be about an application that is decided or closed. Then the answer is
// only compared. An answer at another level than the request was sent for is none, and
// stops the application. The status is the one after this call.
func (c *KycChannel) Learn(ctx context.Context, job kyc.Job, d port.Decision) (status string, err error) {
	if job.Task != kyc.Poll || d.ApplicationID != job.ID || int64(d.Version) != job.Version || d.VendorRef != job.Reference || d.VendorRef == "" || d.Level == "" {
		return "", walletauth.Refusal{Code: kyc.Invalid}
	}
	if d.Level != job.Level {
		return "", c.Stall(ctx, job, kyc.LevelChanged)
	}
	s := c.auth
	err = s.decide(ctx, "learn kyc decision", func(f *Facts) (walletauth.Refusal, error) {
		status = ""
		if err := s.guard(ctx, f, job.ID, job.Version); err != nil {
			return granted, err
		}
		x, seen := &InboxTx{f, s.entity}, inbox.Decision(c.channel.Provider, d)
		if _, err := x.Fact(ctx, seen.Fact.Subject); err != nil {
			return granted, err
		}
		at, step, theirs, err := c.asked(ctx, f, job)
		if err != nil || !theirs {
			return walletauth.ErrConflict, err
		}
		known, err := c.merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query}, seen)
		if err != nil {
			return granted, err
		}
		waits := at.Status == kyc.PendingVendor && step.ErrorCode != kyc.Divergent && known.Disposition != inbox.Divergent
		result, wait := lookupClosed, time.Duration(0)
		switch {
		case known.Disposition == inbox.Divergent:
			result = lookupDivergent // The handler has marked the step. A person decides.
		case d.State.Final():
			result = lookupFinal
		case waits:
			result, wait = "", kyc.Pace(step.Now.Time.Sub(step.SentAt.Time))
		}
		if waits && d.State.Final() {
			if err = c.decided(ctx, f, &at, d.State, seen.Detail["reason"]); err != nil {
				return granted, err
			}
		}
		if step.ErrorCode != "" && step.ErrorCode != kyc.Divergent {
			// It is there after all, and the answer can be read.
			if _, err = f.q.DoubtKycStep(ctx, db.DoubtKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version}); err != nil {
				return granted, err
			}
		}
		status = at.Status
		return granted, f.answer(ctx, inquiry{job.Lookup, job.Owner, job.Attempt}, deposits.End{Result: result, Wait: wait})
	})
	if err != nil {
		return "", err
	}
	return status, nil
}

// asked is what a question is about, locked, as long as the provider has the request
// under the number of the job.
func (c *KycChannel) asked(ctx context.Context, f *Facts, job kyc.Job) (at application, step db.LockKycStepRow, ok bool, err error) {
	at, err = c.auth.application(ctx, f, job.ID, job.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, step, false, nil
	}
	if err == nil {
		step, err = c.auth.step(ctx, f, job.ID, job.Version)
	}
	return at, step, step.Status == "DONE" && c.has(step) && step.ExternalReference == job.Reference, err
}

// Stall notes that the answer to a question was of no use, and calls a person when
// that is news. The application stays where it is and is asked about again, but nothing
// goes out a second time. A review at another level stops it for good.
func (c *KycChannel) Stall(ctx context.Context, job kyc.Job, code string) error {
	if job.Task != kyc.Poll || code == kyc.Divergent || !kyc.Named(code) {
		return walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	var news bool
	err := s.decide(ctx, "stall kyc decision", func(f *Facts) (walletauth.Refusal, error) {
		if err := s.guard(ctx, f, job.ID, job.Version); err != nil {
			return granted, err
		}
		at, step, theirs, err := c.asked(ctx, f, job)
		if err != nil || !theirs {
			return walletauth.ErrConflict, err
		}
		result, wait := lookupMissing, time.Duration(0)
		news = true
		switch {
		case code == kyc.LevelChanged:
			result, news = lookupMismatch, step.ErrorCode != kyc.Divergent
			err = f.q.DisputeKycStep(ctx, db.DisputeKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, Provider: c.channel.Provider})
		case at.Status == kyc.PendingVendor && step.ErrorCode != kyc.Divergent:
			var n int64
			n, err = f.q.DoubtKycStep(ctx, db.DoubtKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, ErrorCode: code})
			result, wait, news = "", kyc.Pace(step.Now.Time.Sub(step.SentAt.Time)), n == 1
		}
		if err != nil {
			return granted, err
		}
		return granted, f.answer(ctx, inquiry{job.Lookup, job.Owner, job.Attempt}, deposits.End{Result: result, Wait: wait})
	})
	if err != nil {
		return err
	}
	if news {
		c.needed(ctx, job.ID, job.Version, inbox.Source{Channel: inbox.Query, Reference: code})
	}
	return nil
}

func (c *KycChannel) decided(ctx context.Context, f *Facts, at *application, state port.State, reason string) error {
	event := db.AddKycReviewParams{Actor: c.channel.Provider, Source: byVendor, ReasonCode: reason}
	if state != port.Approved {
		event.CustomerReason = kyc.Declined(at.Locale, reason)
		_, err := c.auth.advance(ctx, f, at, db.MoveKycApplicationParams{Status: kyc.RejectedVendor, RefusalFinal: state == port.RejectedFinal}, event)
		return err
	}
	_, err := c.auth.advance(ctx, f, at, db.MoveKycApplicationParams{Status: kyc.ApprovedVendor}, event)
	if err == nil && at.Purpose == "RENEWAL" {
		_, err = c.auth.advance(ctx, f, at, db.MoveKycApplicationParams{Status: kyc.Renewed}, db.AddKycReviewParams{Actor: c.channel.Provider, Source: bySystem})
	}
	return err
}

// Heard is the handler for the answers about an application and for the messages
// that nobody can read. Only a contradiction between two answers needs more than
// what Learn does.
func (c *KycChannel) Heard(ctx context.Context, x *InboxTx, change inbox.Change) (string, error) {
	id := change.Detail["application_id"]
	version, err := strconv.ParseInt(change.Detail["version"], 10, 64)
	if err != nil || id == "" {
		c.alarm(ctx, inbox.Incident{Kind: inbox.NeedsPerson, Subject: change.Fact.Subject, Source: change.Source})
		return change.Fact.Subject, nil // Nobody can say what it is about.
	}
	if change.Disposition != inbox.Divergent {
		return change.Fact.Subject, nil
	}
	err = x.q.DisputeKycStep(ctx, db.DisputeKycStepParams{EntityID: x.entity, ApplicationID: id, Version: version, Provider: c.channel.Provider})
	return c.needed(ctx, id, version, change.Source), x.fail(err)
}

// knows makes a search come sooner if the provider speaks of a request that nobody
// here knows the end of. Everything else about it is a question, unless the request
// has failed or was closed before it arrived. Nobody would ever ask that one. A message
// about a review at another level than the request was sent for proves nothing, but the
// application stops there until a person has looked. One that names no level only asks.
func (c *KycChannel) knows(ctx context.Context, x *InboxTx, e inbox.Event) (inbox.Standing, error) {
	if e.Key.Provider != c.channel.Provider {
		return inbox.Stranger, nil
	}
	request := e.Detail["application_id"] + ":" + e.Detail["version"]
	known, err := x.q.KnowsKycRequest(ctx, db.KnowsKycRequestParams{EntityID: x.entity, RequestID: request, Provider: c.channel.Provider, Environment: c.channel.Environment})
	if errors.Is(err, pgx.ErrNoRows) {
		return inbox.Stranger, nil
	}
	if level := e.Detail["level"]; err == nil && level != "" && level != known.Level {
		// Parsed once already, when the message was read.
		version, _ := strconv.ParseInt(e.Detail["version"], 10, 64)
		err = x.q.DisputeKycStep(ctx, db.DisputeKycStepParams{EntityID: x.entity, ApplicationID: e.Detail["application_id"], Version: version, Provider: c.channel.Provider})
		return inbox.Ended, x.fail(err)
	}
	if err == nil {
		err = x.q.HurryKycStep(ctx, db.HurryKycStepParams{EntityID: x.entity, RequestID: request, GapUs: inbox.Gap.Microseconds()})
	}
	if !known.Open {
		return inbox.Ended, x.fail(err)
	}
	return inbox.Recorded, x.fail(err)
}

// Listener is for the messages of the provider. They move nothing, and only make
// the next question come sooner.
func (c *KycChannel) Listener() inbox.Listener[*InboxTx] {
	return inbox.Listener[*InboxTx]{Environment: c.channel.Environment, Rules: map[ports.EventKind]inbox.Rule[*InboxTx]{ports.EventDecision: {
		Lock:  func(e inbox.Event) string { return "kyc:" + e.Detail["application_id"] + ":" + e.Detail["version"] },
		Knows: c.knows,
	}}}
}

// Merger reviews the messages that nobody can read. The answers go through Learn.
func (c *KycChannel) Merger() *inbox.Merger[*InboxTx] { return c.merger }

// KycBacklog is for the monitor of every provider, and of none.
func (s *WalletAuth) KycBacklog(ctx context.Context) (out kyc.Backlog, err error) {
	err = s.decide(ctx, "read kyc backlog", func(f *Facts) (walletauth.Refusal, error) {
		row, err := f.q.KycBacklog(ctx, db.KycBacklogParams{EntityID: s.entity, MostSearches: kyc.MostSearches})
		out = kyc.Backlog{Unsent: row.Unsent, Waiting: row.Waiting, Reviewing: row.Reviewing, Failed: row.Failed, Lost: row.Lost, Doubtful: row.Doubtful, Divergent: row.Divergent, Heard: row.Heard, Endless: row.Endless, Oldest: moment(row.Oldest)}
		return granted, err
	})
	return out, err
}
