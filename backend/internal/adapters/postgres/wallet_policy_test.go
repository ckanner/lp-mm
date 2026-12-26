package postgres

import (
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func contentOf(raw string) walletpolicy.Columns {
	var out walletpolicy.Columns
	if json.Unmarshal([]byte(raw), &out) != nil {
		panic(raw)
	}
	return out
}

const (
	limitsNow  = `{"client_day_limit":"200","global_day_limit":"400","global_hour_limit":"300","review_single_limit":null,"single_limit":"100","target_cooldown_hours":"24"}`
	limitsNext = `{"client_day_limit":"200","global_day_limit":"400","global_hour_limit":"300","review_single_limit":"5","single_limit":"150","target_cooldown_hours":"24"}`
	limitsNone = `{"client_day_limit":"0","global_day_limit":"0","global_hour_limit":"0","review_single_limit":null,"single_limit":"0","target_cooldown_hours":"24"}`
	feesNext   = `{"fee_rate":"0.001","fixed_fee":"1","max_amount":"20","min_amount":"10"}`
	reconNext  = `{"booked_ahead_seconds":null,"confirming_lag_seconds":"600","cost_listed_seconds":null,"health_seconds":"300","kyt_pending_seconds":"3600","payout_listed_seconds":null,"platform_unclaimed_seconds":null,"return_listed_seconds":null,"statement_seconds":"43200","window_seconds":"7200","zone":"Asia/Hong_Kong"}`
	running    = `{"halted":"false"}`
	halted     = `{"halted":"true"}`
)

func applies(kind, key string, version int64, content string) sqlStep {
	return listOf("WalletPolicies", db.WalletPoliciesRow{Kind: kind, Key: key, Version: version, Content: []byte(content), ProposalID: "P-0", Reason: "case 0", RequestedBy: "ops-2", DecidedBy: "ops-3", DecidedUs: orderUS})
}

var (
	noPolicy   = listOf[db.WalletPoliciesRow]("WalletPolicies")
	policyLock = countOf("LockWalletPolicy", 1)
	policyTime = rowOf("HedgeClock", orderUS)
)

// alarmed says whether somebody is told while fn runs.
func alarmed(t *testing.T, fn func()) bool {
	t.Helper()
	var text strings.Builder
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&text, nil)))
	defer slog.SetDefault(before)
	fn()
	return strings.Contains(text.String(), "钱包策略")
}

func policyAudit(t *testing.T, got ops.Receipt, status, action, resource, version, before, after string) {
	t.Helper()
	if a := got.Audit; got.Status != status || a == nil || a.Section != "wallet-policy" || a.Kind != action || a.ResourceID != resource || a.Version != version || a.OldValue != before || a.NewValue != after {
		t.Errorf("another receipt %+v %+v", got, got.Audit)
	}
}

func TestPolicyProposal(t *testing.T) {
	s := reviewerOf("operator", id.WalletPolicies)
	good := ops.PolicyProposal{OperationID: "P-1", Kind: walletpolicy.Limits, Key: "USD", ExpectedVersion: "3", Content: contentOf(limitsNext), Reason: "case 1"}
	in := good
	var got ops.Receipt
	propose := func(f *Facts) (err error) {
		got, err = f.proposePolicy(t.Context(), s, in)
		return err
	}
	now, write := applies(walletpolicy.Limits, "USD", 3, limitsNow), countOf("ProposeWalletPolicy", 1)
	path := []sqlStep{opClaim(), policyLock, now, write, opSave()}
	deskPath(t, path, propose)
	runSQL(t, path, propose, nil)
	policyAudit(t, got, "PROPOSED", "WALLET_POLICY_PROPOSE", "WITHDRAW_LIMITS:USD", "3", limitsNow, limitsNext)
	in.ExpectedVersion = "0"
	runSQL(t, []sqlStep{opClaim(), policyLock, noPolicy, write, opSave()}, propose, nil)
	policyAudit(t, got, "PROPOSED", "WALLET_POLICY_PROPOSE", "WITHDRAW_LIMITS:USD", "0", "", limitsNext)
	in = good
	in.Content = contentOf(strings.Replace(limitsNow, `"100"`, `"100.00"`, 1))
	deskFail(t, []sqlStep{opClaim(), policyLock, now}, propose, ops.PolicySame)
	in = good
	deskFail(t, []sqlStep{opClaim(), policyLock, applies(walletpolicy.Limits, "USD", 4, limitsNow)}, propose, "VERSION_CONFLICT")
	deskFail(t, []sqlStep{opClaim(), policyLock, applies(walletpolicy.Limits, "USD", 3, "[]")}, propose, ops.PolicyRefused)
	for name, change := range map[string]func(*ops.PolicyProposal){
		"another kind": func(c *ops.PolicyProposal) { c.Kind = "OTHER" }, "a series of another kind": func(c *ops.PolicyProposal) { c.Key = "ERC20" }, "a version with a sign": func(c *ops.PolicyProposal) { c.ExpectedVersion = "-3" },
		"a padded one": func(c *ops.PolicyProposal) { c.ExpectedVersion = "00" }, "no content": func(c *ops.PolicyProposal) { c.Content = nil }, "a contradiction": func(c *ops.PolicyProposal) {
			c.Content = contentOf(strings.Replace(limitsNext, `"150"`, `"250"`, 1))
		}, "no reason": func(c *ops.PolicyProposal) { c.Reason = "" }, "a long one": func(c *ops.PolicyProposal) { c.Reason = strings.Repeat("a", 121) }, "no number": func(c *ops.PolicyProposal) { c.OperationID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			in = good
			change(&in)
			deskFail(t, nil, propose, "INVALID_CONFIG")
		})
	}
	in = good
	s = reviewerOf("operator", id.WalletStops)
	deskFail(t, nil, propose, "FORBIDDEN")
}

func proposalOf(change func(*db.LockWalletProposalRow)) sqlStep {
	row := db.LockWalletProposalRow{Kind: walletpolicy.Limits, Key: "USD", ExpectedVersion: 3, Content: []byte(limitsNext), Status: "PROPOSED", RequestedBy: "ops-2"}
	if change != nil {
		change(&row)
	}
	return rowOf("LockWalletProposal", rowValues(row)...)
}

func TestPolicyDecision(t *testing.T) {
	s := reviewerOf("operator", id.WalletPolicies)
	in := ops.PolicyDecision{OperationID: "yes-1", ProposalID: "P-1", Consent: ops.Agree, Reason: "compared"}
	var got ops.Receipt
	decide := func(f *Facts) (err error) {
		got, err = f.decidePolicy(t.Context(), s, in)
		return err
	}
	series, there, still, now, decided := rowOf("WalletProposalSeries", walletpolicy.Limits, "USD"), countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", false), applies(walletpolicy.Limits, "USD", 3, limitsNow), rowOf("DecideWalletProposal", true)
	path := []sqlStep{opClaim(), series, policyLock, now, proposalOf(nil), there, still, decided, rowOf("PublishWithdrawLimits", int64(4)), opSave()}
	deskPath(t, path, decide)
	runSQL(t, path, decide, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_APPROVE", "WITHDRAW_LIMITS:USD", "4", limitsNow, limitsNext)
	other := func(kind, key string, expected int64, content string) sqlStep {
		return proposalOf(func(row *db.LockWalletProposalRow) {
			row.Kind, row.Key, row.ExpectedVersion, row.Content = kind, key, expected, []byte(content)
		})
	}
	runSQL(t, []sqlStep{opClaim(), rowOf("WalletProposalSeries", walletpolicy.Fees, "USD_SWIFT/OUR"), policyLock, noPolicy, other(walletpolicy.Fees, "USD_SWIFT/OUR", 0, feesNext), there, still, decided, rowOf("PublishWithdrawFees", int64(1)), opSave()}, decide, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_APPROVE", "WITHDRAW_FEES:USD_SWIFT/OUR", "1", "", feesNext)
	runSQL(t, []sqlStep{opClaim(), rowOf("WalletProposalSeries", walletpolicy.Recon, "WALLET"), policyLock, noPolicy, other(walletpolicy.Recon, "WALLET", 0, reconNext), there, still, decided, rowOf("PublishReconLimits", int64(1)), opSave()}, decide, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_APPROVE", "RECON_LIMITS:WALLET", "1", "", reconNext)
	runSQL(t, []sqlStep{opClaim(), rowOf("WalletProposalSeries", walletpolicy.Control, "PAYOUT"), policyLock, noPolicy, other(walletpolicy.Control, "PAYOUT", 0, running), there, still, decided, rowOf("StartWalletControl", int64(1)), opSave()}, decide, nil)
	runSQL(t, []sqlStep{opClaim(), rowOf("WalletProposalSeries", walletpolicy.Control, "PAYOUT"), policyLock, applies(walletpolicy.Control, "PAYOUT", 3, halted), other(walletpolicy.Control, "PAYOUT", 3, running), there, still, decided, rowOf("MoveWalletControl", int64(4)), opSave()}, decide, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_APPROVE", "WALLET_CONTROL:PAYOUT", "4", halted, running)
	held := []sqlStep{there, still}
	for name, c := range map[string]struct {
		change func(*db.LockWalletProposalRow)
		then   []sqlStep
		code   string
	}{
		"decided":                    {func(row *db.LockWalletProposalRow) { row.Status = "REJECTED" }, nil, ops.PolicyDecided},
		"stopped":                    {func(row *db.LockWalletProposalRow) { row.Status = "STALE" }, nil, "VERSION_CONFLICT"},
		"the same person":            {func(row *db.LockWalletProposalRow) { row.RequestedBy = "ops-1" }, nil, kyc.SamePerson},
		"has been without the right": {nil, []sqlStep{there, rowOf("ReviewerLapsed", true)}, kyc.Lapsed},
		"overtaken":                  {func(row *db.LockWalletProposalRow) { row.ExpectedVersion = 2 }, held, "VERSION_CONFLICT"},
		"too late":                   {nil, append(slices.Clone(held), rowOf("DecideWalletProposal", false)), ops.PolicyLate},
		"unreadable":                 {func(row *db.LockWalletProposalRow) { row.Content = []byte("null") }, held, ops.PolicyRefused},
		"of an unknown series":       {func(row *db.LockWalletProposalRow) { row.Key = "EUR" }, held, "INVALID_CONFIG"},
		"against today's rule":       {func(row *db.LockWalletProposalRow) { row.Content = []byte(running) }, held, "INVALID_CONFIG"},
		"written another way": {func(row *db.LockWalletProposalRow) {
			row.Content = []byte(strings.Replace(limitsNext, `"150"`, `"150.0"`, 1))
		}, held, "INVALID_CONFIG"},
	} {
		t.Run(name, func(t *testing.T) {
			deskFail(t, append([]sqlStep{opClaim(), series, policyLock, now, proposalOf(c.change)}, c.then...), decide, c.code)
		})
	}
	// Refusing needs neither the lock nor what applies, and its author may do it.
	in.Consent = ops.Refuse
	deskFail(t, []sqlStep{opClaim(), proposalOf(func(row *db.LockWalletProposalRow) { row.Status = "STALE" })}, decide, ops.PolicyDecided)
	for _, by := range []string{"ops-1", "ops-2"} {
		runSQL(t, []sqlStep{opClaim(), proposalOf(func(row *db.LockWalletProposalRow) { row.RequestedBy = by }), rowOf("DecideWalletProposal", false), opSave()}, decide, nil)
		policyAudit(t, got, "REJECTED", "WALLET_POLICY_REJECT", "WITHDRAW_LIMITS:USD", "3", "PROPOSED", "REJECTED")
	}
	for _, bad := range []ops.PolicyDecision{{OperationID: "yes-1", ProposalID: "P-1", Consent: "MAYBE", Reason: "a"}, {OperationID: "yes-1", ProposalID: "P 1", Consent: ops.Agree, Reason: "a"}, {OperationID: "yes-1", ProposalID: "P-1", Consent: ops.Agree}} {
		in = bad
		deskFail(t, nil, decide, "INVALID_CONFIG")
	}
}

var stopBound = countOf("BoundTransaction", 1)

// Whoever stops hears it when nothing is stopped, after a second try.
func TestPolicyStopHeld(t *testing.T) {
	in := ops.PolicyStop{OperationID: "halt-1", Kind: walletpolicy.Control, Key: "PAYOUT", Reason: "on duty"}
	late := &pgconn.PgError{Code: "55P03"}
	stop := func(f *Facts) error {
		_, err := f.stopPolicy(t.Context(), reviewerOf("operator", id.WalletStops), in)
		return err
	}
	if !alarmed(t, func() {
		deskFail(t, []sqlStep{opClaim(), stopBound, sqlError("LockWalletPolicy", late)}, stop, ops.PolicyHeld)
	}) {
		t.Error("nobody is told")
	}
	for _, c := range []struct {
		err   error
		tries int
	}{{errStopHeld, 2}, {late, 1}, {&pgconn.PgError{Code: "40P01"}, 3}} {
		n := 0
		if err := retry(t.Context(), false, func() error { n++; return c.err }); err != c.err || n != c.tries {
			t.Error("wrong number of tries", c.err, n, err)
		}
	}
}

func TestPolicyStop(t *testing.T) {
	s := reviewerOf("operator", id.WalletStops)
	in := ops.PolicyStop{OperationID: "halt-1", Kind: walletpolicy.Limits, Key: "USD", Reason: "on duty"}
	var got ops.Receipt
	stop := func(f *Facts) (err error) {
		got, err = f.stopPolicy(t.Context(), s, in)
		return err
	}
	write, ends := countOf("StopWalletPolicy", 1), countOf("EndWalletProposals", 2)
	path := []sqlStep{opClaim(), stopBound, policyLock, applies(walletpolicy.Limits, "USD", 3, limitsNow), ends, write, rowOf("PublishWithdrawLimits", int64(4)), opSave()}
	deskPath(t, path, stop)
	runSQL(t, path, stop, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_STOP", "WITHDRAW_LIMITS:USD", "4", limitsNow, limitsNone)
	runSQL(t, []sqlStep{opClaim(), stopBound, policyLock, applies(walletpolicy.Limits, "USD", 3, limitsNone), ends, opSave()}, stop, nil)
	policyAudit(t, got, "UNCHANGED", "WALLET_POLICY_STOP", "WITHDRAW_LIMITS:USD", "3", limitsNone, limitsNone)
	in.Kind, in.Key = walletpolicy.Control, "PAYOUT"
	runSQL(t, []sqlStep{opClaim(), stopBound, policyLock, noPolicy, ends, opSave()}, stop, nil)
	policyAudit(t, got, "UNCHANGED", "WALLET_POLICY_STOP", "WALLET_CONTROL:PAYOUT", "0", "", "")
	runSQL(t, []sqlStep{opClaim(), stopBound, policyLock, applies(walletpolicy.Control, "PAYOUT", 3, running), ends, write, rowOf("MoveWalletControl", int64(4)), opSave()}, stop, nil)
	policyAudit(t, got, "PUBLISHED", "WALLET_POLICY_STOP", "WALLET_CONTROL:PAYOUT", "4", running, halted)
	in.Kind, in.Key = walletpolicy.Fees, "ERC20"
	deskFail(t, nil, stop, "INVALID_CONFIG")
	in.Kind, in.Key = walletpolicy.Limits, "EUR"
	deskFail(t, nil, stop, "INVALID_CONFIG")
	in.Key, s = "USD", reviewerOf("operator", id.WalletPolicies)
	deskFail(t, nil, stop, "FORBIDDEN")
}

// The database has the same rules. When it refuses, somebody has to look: the page
// would show a conflict that no reload removes.
func TestPolicyRefusal(t *testing.T) {
	s := reviewerOf("operator", id.WalletStops)
	in := ops.PolicyStop{OperationID: "halt-1", Kind: walletpolicy.Limits, Key: "USD", Reason: "on duty"}
	for code, refused := range map[string]bool{"LP013": true, "LP014": true, "23514": true, "23505": true, "40P01": false, "57014": false} {
		want := &pgconn.PgError{Code: code}
		steps := []sqlStep{opClaim(), stopBound, policyLock, applies(walletpolicy.Limits, "USD", 3, limitsNow), countOf("EndWalletProposals", 0), sqlError("StopWalletPolicy", want)}
		stop := func(f *Facts) error {
			_, err := f.stopPolicy(t.Context(), s, in)
			return err
		}
		if told := alarmed(t, func() {
			if refused {
				deskFail(t, steps, stop, ops.PolicyRefused)
			} else {
				runSQL(t, steps, stop, want)
			}
		}); told != refused {
			t.Error(code, "somebody is told", told)
		}
	}
	if alarmed(t, func() {
		deskFail(t, []sqlStep{opClaim(), sqlError("WalletProposalSeries", pgx.ErrNoRows)}, func(f *Facts) error {
			_, err := f.decidePolicy(t.Context(), reviewerOf("operator", id.WalletPolicies), ops.PolicyDecision{OperationID: "yes-1", ProposalID: "P-1", Consent: ops.Agree, Reason: "a"})
			return err
		}, "NOT_FOUND")
	}) {
		t.Error("an unknown number is no accident")
	}
}

func TestPolicySeries(t *testing.T) {
	s := reviewerOf("ops-reader", id.WalletPayoutsRead)
	var got ops.WalletPolicyPage
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, reviewDesk{}, ops.Query{Resource: "wallet-policies"})
		got, _ = out.(ops.WalletPolicyPage)
		return err
	}
	row := func(kind, key, content string, stop bool) db.WalletPoliciesRow {
		return db.WalletPoliciesRow{Kind: kind, Key: key, Version: 3, Content: []byte(content), ProposalID: "P-0", Stop: stop, Reason: "case 0", RequestedBy: "ops-2", DecidedBy: "ops-3", DecidedUs: orderUS}
	}
	path := []sqlStep{policyTime, listOf("WalletPolicies", row(walletpolicy.Control, "PAYOUT", halted, true), row(walletpolicy.Fees, "ERC20", feesNext, false), row(walletpolicy.Limits, "USD", limitsNow, false), row(walletpolicy.Recon, "WALLET", reconNext, false))}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	at := opStamp(orderUS)
	want := ops.WalletPolicyPage{AsOf: at}
	for _, kind := range walletpolicy.Kinds {
		for _, key := range kind.Keys {
			item := ops.WalletPolicy{Kind: kind.Name, Key: key, Version: "0", Stoppable: kind.Stop != nil, Stopped: kind.Stop != nil}
			published := func(content, by string, stopped bool) {
				item.Version, item.Content, item.Stopped, item.ProposalID, item.Reason, item.RequestedBy, item.ApprovedBy, item.PublishedAt = "3", contentOf(content), stopped, "P-0", "case 0", "ops-2", by, &at
			}
			switch key {
			case "USD":
				published(limitsNow, "ops-3", false)
			case "ERC20":
				published(feesNext, "ops-3", false)
			case "PAYOUT":
				published(halted, "", true)
			case "WALLET":
				published(reconNext, "ops-3", false)
			}
			want.Items = append(want.Items, item)
		}
	}
	if len(want.Items) != 11 || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	runSQL(t, []sqlStep{policyTime, listOf("WalletPolicies", row(walletpolicy.Limits, "USD", "7", false))}, read, ErrInvalid)
	s = reviewerOf("operator", id.WalletCompliance)
	deskFail(t, nil, read, "FORBIDDEN")
}

func TestPolicyProposals(t *testing.T) {
	s := reviewerOf("operator", id.WalletPolicies)
	q := ops.Query{Resource: "wallet-proposals", Limit: 2, Kind: walletpolicy.Limits, ResourceID: "USD"}
	var got ops.WalletProposalPage
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, reviewDesk{}, q)
		got, _ = out.(ops.WalletProposalPage)
		return err
	}
	row := db.WalletProposalsRow{ProposalID: "P-9", Kind: walletpolicy.Limits, Key: "USD", ExpectedVersion: 3, Content: []byte(limitsNext), Reason: "case 1", RequestedBy: "ops-2", RequestedUs: orderUS, ExpiresUs: orderUS + 2000, CurrentVersion: 3, State: "PROPOSED"}
	mine, old, done := row, row, row
	mine.ProposalID, mine.RequestedBy, mine.RequestedUs = "P-8", "ops-1", orderUS-1000
	old.ProposalID, old.State, old.CurrentVersion = "P-7", "STALE", 4
	done.ProposalID, done.State, done.DecidedBy, done.DecidedUs, done.DecisionReason, done.PublishedVersion, done.Stop = "P-6", "PUBLISHED", "ops-3", orderUS+1000, "compared", 4, true
	path := []sqlStep{policyTime, listOf("WalletProposals", row, mine)}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	at := opStamp(orderUS)
	want := ops.WalletProposal{ProposalID: "P-9", Kind: walletpolicy.Limits, Key: "USD", ExpectedVersion: "3", CurrentVersion: "3", PublishedVersion: "0", Content: contentOf(limitsNext), Reason: "case 1", Status: "PROPOSED", RequestedBy: "ops-2", RequestedAt: at, ExpiresAt: opStamp(orderUS + 2000), Actions: []string{"AGREE", "REFUSE"}}
	if got.AsOf != at || got.NextCursor != "" || len(got.Items) != 2 || !reflect.DeepEqual(got.Items[0], want) || !slices.Equal(got.Items[1].Actions, []string{"REFUSE"}) {
		t.Errorf("%+v", got)
	}
	// The next page begins behind the last one shown, for this list only.
	runSQL(t, []sqlStep{policyTime, listOf("WalletProposals", row, mine, old)}, read, nil)
	if len(got.Items) != 2 || got.NextCursor == "" {
		t.Fatalf("%+v", got)
	}
	q.Cursor = got.NextCursor
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: []sqlStep{policyTime, listOf("WalletProposals", old, done)}, heard: map[string][]any{"WalletProposals": nil}}
	for _, k := range tx.script {
		tx.steps = append(tx.steps, k.step)
	}
	if err := New(tx).WithinFacts(t.Context(), read); err != nil {
		t.Fatal(err)
	}
	if heard := tx.heard["WalletProposals"]; !slices.Contains(heard, any("P-8")) || !slices.Contains(heard, any(orderUS-1000)) || !slices.Contains(heard, any(int32(3))) {
		t.Error("another page", heard)
	}
	decidedAt := opStamp(orderUS + 1000)
	if last := got.Items[1]; !slices.Equal(got.Items[0].Actions, []string{"REFUSE"}) || last.Actions == nil || len(last.Actions) != 0 || last.DecidedBy != "ops-3" || *last.DecidedAt != decidedAt || last.DecisionReason != "compared" || last.PublishedVersion != "4" || !last.Stop {
		t.Errorf("%+v", got.Items)
	}
	runSQL(t, []sqlStep{policyTime, listOf("WalletProposals", db.WalletProposalsRow{Content: []byte("no")})}, read, ErrInvalid)
	for name, change := range map[string]func(*ops.Query){
		"status": func(q *ops.Query) { q.Status = "OPEN" }, "kind alone": func(q *ops.Query) { q.ResourceID = "" }, "series alone": func(q *ops.Query) { q.Kind = "" }, "series of another kind": func(q *ops.Query) { q.ResourceID = "ERC20" },
		"cursor of another list": func(q *ops.Query) { q.Status = "STALE" }, "limit": func(q *ops.Query) { q.Limit = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			before := q
			defer func() { q = before }()
			if name != "cursor of another list" {
				q.Cursor = ""
			}
			change(&q)
			deskFail(t, nil, read, "INVALID_CONFIG")
		})
	}
	// Whoever only stops sees what is open, and decides nothing.
	q.Cursor, s = "", reviewerOf("operator", id.WalletStops)
	runSQL(t, path, read, nil)
	if len(got.Items[0].Actions) != 0 {
		t.Error("may decide", got.Items[0].Actions)
	}
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, read, "FORBIDDEN")
}
