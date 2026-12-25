package kyc

import (
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
)

// Channel is the provider that a process works for. Without one nothing is
// sent, and the applications wait after the internal approval.
type Channel struct {
	Provider    string
	Environment string        // sandbox or production.
	Types       []string      // The kinds of applicant that it reviews.
	Lease       time.Duration // How long one attempt has the step to itself.
}

func (c Channel) Valid() bool {
	return number.MatchString(c.Provider) && (c.Environment == "sandbox" || c.Environment == "production") && c.Lease >= time.Second && len(c.Types) > 0 &&
		!slices.ContainsFunc(c.Types, func(t string) bool { return t != "INDIVIDUAL" && t != "BUSINESS" })
}

// Task is what a step needs next.
type Task string

const (
	Send Task = "SEND" // Under the number of the request, whichever attempt it is.
	Find Task = "FIND" // Look the request up by its number. Nobody knows what became of it.
	Poll Task = "POLL" // Ask for the decision by the number of the provider.
)

// Job is one step that the caller has for a while. Owner and Attempt prove that it
// is still his when he reports. Due only says how long that lasts.
type Job struct {
	Task      Task
	ID, Type  string
	Version   int64
	RequestID string
	Reference string // The number of the provider, once it is known.
	Owner     string
	Attempt   int32 // Of this task: which send, which search or which question.
	Due       time.Time
	Lookup    int64 // The question behind a POLL.
}

// Answer is what the caller has found out.
type Answer string

const (
	Filed      Answer = "FILED"      // The provider has everything and reviews it.
	Refused    Answer = "REFUSED"    // It has not taken the request, and would not take it again.
	Postponed  Answer = "POSTPONED"  // It has not taken the request this time, for example for too many.
	Unclear    Answer = "UNCLEAR"    // It may have taken it.
	Absent     Answer = "ABSENT"     // It does not know this request.
	Unfinished Answer = "UNFINISHED" // It knows the applicant, and nothing was handed in for review.
)

// Result reports a SEND or a FIND.
type Result struct {
	Answer    Answer
	Reference string
	Code      string // Why it was refused, postponed or unclear, in one word.
}

// Codes of a step that a caller cannot report himself.
const (
	NotFound     = "NOT_FOUND"
	NotSubmitted = "NOT_SUBMITTED"
	Divergent    = "DIVERGENT" // Two reports contradict each other. A person has to look.
)

// again says how often a request goes out by itself, and how long it waits.
var again = inbox.Retry{Limit: 5, First: time.Minute, Max: time.Hour, Lease: time.Second}

// settled is how long after the last attempt the answer to a search counts. The
// provider refuses a signature that is older than a minute.
const settled = 3*time.Minute + 5*time.Second

// MostSearches is how often a request is looked up before a person hears of it: the
// provider may speak of it for ever and never find it. The search goes on, because a
// request that may be there does not go out again.
const MostSearches = 50

// Endless tells whether this search is one to report. It says so again from time to
// time.
func Endless(search int32) bool { return search > MostSearches && search%MostSearches == 1 }

// Step is where a request stands.
type Step struct {
	Status, Reference, Code string
	Tries                   int           // Since a person has asked for more.
	Since                   time.Duration // Since something may have been sent.
	// Heard means that the provider has sent a message about the request since the
	// caller took it. So it knows the request, whatever a search has found.
	Heard bool
	Asked time.Duration // Since the last search began.
}

// Plan is where it goes. Without a wait a person has to look, or nobody.
type Plan struct {
	Status, Code string
	Wait         time.Duration
	Resend       bool // Failed, and goes again after the wait.
}

// Pace is the time to the next question.
func Pace(since time.Duration) time.Duration {
	switch {
	case since < 10*time.Minute:
		return 30 * time.Second
	case since < 24*time.Hour:
		return 5 * time.Minute
	}
	return time.Hour
}

// Settle decides what a report means for the step. It refuses what does not
// fit: only a search finds nothing, and only an attempt is refused.
func (r Result) Settle(at Step) (Plan, error) {
	reference := r.Reference
	if reference == "" {
		reference = at.Reference
	}
	sent := at.Status == "SENDING"
	named := word.MatchString(r.Code) && !slices.Contains([]string{NotFound, NotSubmitted, Lost, Divergent}, r.Code)
	wrong := r.Reference != "" && !number.MatchString(r.Reference)
	switch r.Answer {
	case Filed:
		wrong = wrong || reference == "" || r.Code != ""
	case Refused, Postponed:
		wrong = wrong || !sent || !named
	case Unclear:
		wrong = wrong || !named
	case Absent:
		wrong = wrong || sent || r.Reference != "" || r.Code != ""
	case Unfinished:
		wrong = wrong || sent || reference == "" || r.Code != ""
	default:
		wrong = true
	}
	if wrong {
		return Plan{}, Refusal{Code: Invalid}
	}
	if at.Reference != "" && reference != at.Reference {
		return Plan{}, Refusal{Code: Conflict} // Two numbers for one request.
	}
	plan := Plan{Status: "UNKNOWN", Code: r.Code, Wait: Pace(at.Since)}
	switch search := r.Answer == Absent || r.Answer == Unfinished; {
	case r.Answer == Filed:
		plan = Plan{Status: "DONE", Wait: Pace(0)}
	case search && (at.Heard || at.Since < settled):
		plan.Code = "UNCONFIRMED" // Whoever has sent it may not be done yet.
	case r.Answer == Unfinished:
		plan = Plan{Status: "FAILED", Code: NotSubmitted}
	case search && reference != "":
		plan = Plan{Status: "FAILED", Code: Lost}
	case search:
		plan = Plan{Status: "FAILED", Code: NotFound}
	case r.Answer != Unclear:
		plan = Plan{Status: "FAILED", Code: r.Code}
	}
	if at.Heard && plan.Status == "UNKNOWN" {
		plan.Wait = max(inbox.Gap-at.Asked, time.Microsecond)
	}
	if at.Code == Divergent {
		plan.Code = Divergent // Nothing else is said about it any more.
	}
	if plan.Status == "FAILED" && r.Answer != Refused && plan.Code != Lost && plan.Code != Divergent && at.Tries < again.Limit {
		plan.Resend, plan.Wait = true, again.Delay(at.Tries)
	}
	if plan.Status == "DONE" && plan.Code == Divergent {
		plan.Wait = 0
	}
	return plan, nil
}

// Backlog is for the monitor. Failed, Lost, Divergent, Heard and Endless above zero
// need a person. Lost is no ordinary failure: the request may never go again.
type Backlog struct {
	Unsent    int64 // Approved here, and not claimed by any process.
	Waiting   int64
	Reviewing int64 // With the provider.
	Failed    int64
	Lost      int64
	Divergent int64
	Heard     int64     // The provider speaks of a request that nobody asks about any more.
	Endless   int64     // Looked up more than MostSearches times, and still or again unknown.
	Oldest    time.Time // Since when the oldest of all these has a step.
}
