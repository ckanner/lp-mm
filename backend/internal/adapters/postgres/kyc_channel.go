package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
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

// Take gives the caller the step that has waited longest, or nothing. The first
// request also moves the application on. What somebody has sent and not reported
// in his time is looked up, and never sent again right away.
func (c *KycChannel) Take(ctx context.Context, worker string) (job kyc.Job, found bool, err error) {
	if !identifier.MatchString(worker) {
		return job, false, walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	err = s.decide(ctx, "take kyc step", func(f *Facts) (walletauth.Refusal, error) {
		job, found = kyc.Job{}, false
		row, err := f.q.DueKycStep(ctx, db.DueKycStepParams{EntityID: s.entity, ApplicantTypes: c.channel.Types, Provider: c.channel.Provider, Environment: c.channel.Environment})
		if errors.Is(err, pgx.ErrNoRows) {
			return granted, nil
		}
		if err != nil {
			return granted, err
		}
		job = kyc.Job{Task: kyc.Find, ID: row.ApplicationID, Type: row.ApplicantType, Version: row.Version, RequestID: row.RequestID, Reference: row.ExternalReference, Owner: worker}
		lease := c.channel.Lease.Microseconds()
		if row.Status != "PENDING" {
			if row.Status == "DONE" {
				job.Task = kyc.Poll
			}
			held, err := f.q.ReserveKycStep(ctx, db.ReserveKycStepParams{EntityID: s.entity, ApplicationID: row.ApplicationID, Version: row.Version, LeaseUs: lease})
			job.Attempt, job.Due, found = held.Attempts, moment(held.DueAt), err == nil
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
			Environment: c.channel.Environment, LeaseOwner: worker, LeaseUs: lease})
		job.Attempt, job.Due, found = claim.Attempts, moment(claim.DueAt), err == nil
		return granted, err
	})
	if err != nil {
		return kyc.Job{}, false, err
	}
	return job, found, nil
}

// taken is the status of a step while somebody has it for the task.
var taken = map[kyc.Task]string{kyc.Send: "SENDING", kyc.Find: "UNKNOWN", kyc.Poll: "DONE"}

// theirs is the step of a job while the caller still has it. Whoever comes too
// late may not write anything: the step belongs to somebody else by now.
func (c *KycChannel) theirs(ctx context.Context, f *Facts, job kyc.Job) (db.LockKycStepRow, bool, error) {
	at, err := c.auth.step(ctx, f, job.ID, job.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, false, nil
	}
	held := at.LeaseOwner == job.Owner
	if job.Task != kyc.Send {
		held = moment(at.DueAt).Equal(job.Due)
	}
	mine := held && at.Status == taken[job.Task] && at.Attempts == job.Attempt && at.Provider.String == c.channel.Provider && at.Environment.String == c.channel.Environment
	return at, mine, err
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

// Settle ends a SEND or a FIND. It says what has become of the step.
func (c *KycChannel) Settle(ctx context.Context, job kyc.Job, r kyc.Result) (plan kyc.Plan, err error) {
	if job.Task != kyc.Send && job.Task != kyc.Find {
		return plan, walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	var wrong error
	err = s.decide(ctx, "settle kyc step", func(f *Facts) (walletauth.Refusal, error) {
		plan, wrong = kyc.Plan{}, nil
		at, mine, err := c.theirs(ctx, f, job)
		if err != nil || !mine {
			return walletauth.ErrConflict, err
		}
		plan, wrong = r.Settle(kyc.Step{Status: at.Status, Reference: at.ExternalReference, Code: at.ErrorCode, Tries: int(at.Attempts - at.Forgiven), Since: at.Now.Time.Sub(at.SentAt.Time)})
		if wrong != nil {
			return granted, nil
		}
		wait := pgtype.Int8{Int64: plan.Wait.Microseconds(), Valid: plan.Wait > 0}
		if err = f.q.SettleKycStep(ctx, db.SettleKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, Status: plan.Status, ErrorCode: plan.Code, ExternalReference: r.Reference, WaitUs: wait}); err != nil {
			return granted, err
		}
		if plan.Resend {
			err = f.q.ResendKycStep(ctx, db.ResendKycStepParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version, Forgiven: at.Forgiven, WaitUs: wait.Int64})
		}
		return granted, err
	})
	if err == nil {
		err = wrong
	}
	if err != nil {
		return kyc.Plan{}, err
	}
	if plan.Status == "FAILED" && !plan.Resend {
		c.needed(ctx, job.ID, job.Version, inbox.Source{Channel: inbox.Query, Reference: plan.Code})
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
// the application on if that was the decision. A message that has said the same
// before changes nothing about it: it has moved nothing. The status is the one
// after this call.
func (c *KycChannel) Learn(ctx context.Context, job kyc.Job, d port.Decision) (status string, err error) {
	if job.Task != kyc.Poll || d.ApplicationID != job.ID || int64(d.Version) != job.Version || d.VendorRef != job.Reference || d.VendorRef == "" {
		return "", walletauth.Refusal{Code: kyc.Invalid}
	}
	s := c.auth
	err = s.decide(ctx, "learn kyc decision", func(f *Facts) (walletauth.Refusal, error) {
		status = ""
		x, seen := &InboxTx{f, s.entity}, inbox.Decision(c.channel.Provider, d)
		if _, err := x.Fact(ctx, seen.Fact.Subject); err != nil {
			return granted, err
		}
		at, err := s.application(ctx, f, job.ID, job.Version)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && at.Status != kyc.PendingVendor {
			return walletauth.ErrConflict, nil
		}
		if err != nil {
			return granted, err
		}
		step, mine, err := c.theirs(ctx, f, job)
		if err != nil || !mine || step.ExternalReference != d.VendorRef {
			return walletauth.ErrConflict, err
		}
		status = at.Status
		result, err := c.merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query}, seen)
		if err != nil || result.Disposition == inbox.Divergent {
			return granted, err // The handler has marked the step. A person decides.
		}
		if err = c.asked(ctx, f, job, d.State, step.Now.Time.Sub(step.SentAt.Time)); err != nil || !d.State.Final() {
			return granted, err
		}
		err = c.decided(ctx, f, &at, d.State, seen.Detail["reason"])
		status = at.Status
		return granted, err
	})
	if err != nil {
		return "", err
	}
	return status, nil
}

// asked says when the next question is due. After the decision there is none.
func (c *KycChannel) asked(ctx context.Context, f *Facts, job kyc.Job, state port.State, since time.Duration) error {
	wait := pgtype.Int8{Int64: kyc.Pace(since).Microseconds(), Valid: !state.Final()}
	return f.q.SettleKycStep(ctx, db.SettleKycStepParams{EntityID: c.auth.entity, ApplicationID: job.ID, Version: job.Version, Status: "DONE", WaitUs: wait})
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

// Heard is the handler for everything that is said about an application. A
// message moves nothing. It only makes the next question come at once.
func (c *KycChannel) Heard(ctx context.Context, x *InboxTx, change inbox.Change) (string, error) {
	id := change.Detail["application_id"]
	version, err := strconv.ParseInt(change.Detail["version"], 10, 64)
	if err != nil || id == "" {
		c.alarm(ctx, inbox.Incident{Kind: inbox.NeedsPerson, Subject: change.Fact.Subject, Source: change.Source})
		return change.Fact.Subject, nil // Nobody can say what it is about.
	}
	if change.Disposition == inbox.Divergent {
		err = x.q.DisputeKycStep(ctx, db.DisputeKycStepParams{EntityID: x.entity, ApplicationID: id, Version: version, Provider: c.channel.Provider})
		return c.needed(ctx, id, version, change.Source), x.fail(err)
	}
	if change.Source.Channel == inbox.Webhook {
		err = x.q.HurryKycStep(ctx, db.HurryKycStepParams{EntityID: x.entity, ApplicationID: id, Version: version, Provider: c.channel.Provider})
	}
	return change.Fact.Subject, x.fail(err)
}

// Merger is for the messages of the provider, beside the questions of Learn.
func (c *KycChannel) Merger() *inbox.Merger[*InboxTx] { return c.merger }

// KycBacklog is for the monitor of every provider, and of none.
func (s *WalletAuth) KycBacklog(ctx context.Context) (out kyc.Backlog, err error) {
	err = s.decide(ctx, "read kyc backlog", func(f *Facts) (walletauth.Refusal, error) {
		row, err := f.q.KycBacklog(ctx, s.entity)
		out = kyc.Backlog{Unsent: row.Unsent, Waiting: row.Waiting, Reviewing: row.Reviewing, Failed: row.Failed, Lost: row.Lost, Divergent: row.Divergent, Oldest: moment(row.Oldest)}
		return granted, err
	})
	return out, err
}
