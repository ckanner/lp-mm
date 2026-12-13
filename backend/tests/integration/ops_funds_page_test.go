//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func checkFundsSize(t *testing.T, value any) int {
	t.Helper()
	raw, e := json.Marshal(value)
	requireOK(t, e)
	if len(raw) > 64<<10 {
		t.Fatalf("wire body too large: %d bytes", len(raw))
	}
	return len(raw)
}

func TestOpsCashGroups(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	ctx := t.Context()
	const total = 48
	var sources []string
	var first ops.Journal
	for i := range total {
		id := fmt.Sprintf("wire-%03d", i) + strings.Repeat("x", 56)
		v := opsVerified(id, "USDT", "3.50", "RECEIPT")
		v.Event.Statement = strings.Repeat("s", 128)
		v.Event.Line = strings.Repeat("l", 64) + id
		v.Event.Proof = strings.Repeat("p", 64) + id
		if i == 0 {
			v.Event.At = "2025-01-02T00:00:00.000Z"
		}
		apply(ctx, d.a, opsTrust(v)).check(t, nil, false)
		x := v.Event
		x.OperationID, x.Reason = id, strings.Repeat("<&", 60)
		r := *opsDo(t, d, s, x, "").Journal
		if i == 0 {
			first = r
		} else {
			proof := strings.Repeat("c", 64) + id
			apply(ctx, d.a, opsCorrection(r.ID, proof)).check(t, nil, false)
			opsDo(t, d, s, ops.Reversal{OperationID: "u" + id[1:], JournalID: r.ID, Proof: proof, Reason: strings.Repeat("汉\"\\>", 30), ExpectedVersion: "1"}, "")
		}
		sources = append(sources, id)
	}
	slices.Reverse(sources[1:])
	// Check SQL ordering before LIMIT separately from byte-based grouping.
	q := ops.Query{Resource: "cash-events", Limit: 1}
	head := opsGet(t, d, s, q, "").(ops.CashPage)
	if len(head.Sources) != 1 || head.Sources[0].ID != first.Source || head.NextCursor == "" {
		t.Fatal("newest payment missing")
	}
	q.Limit = 100
	seed := opsGet(t, d, s, q, "").(ops.CashPage)
	if seed.NextCursor == "" || seed.Sources[0].ID != sources[0] {
		t.Fatal("expected shortened page in descending observation order")
	}
	seen := 0
	for p := seed; ; p = opsGet(t, d, s, q, "").(ops.CashPage) {
		checkFundsSize(t, p)
		if p.AsOf != seed.AsOf || p.Revision != seed.Revision || len(p.Sources) == 0 || len(p.NextCursor) > 512 {
			t.Fatal("inconsistent page")
		}
		rows := p.Journal
		for _, src := range p.Sources {
			if seen >= total || src.ID != sources[seen] || len(rows) == 0 || rows[0].Source != src.ID || rows[0].ID != src.Related {
				t.Fatal("source skipped, duplicated or split", seen)
			}
			rows = rows[1:]
			if seen > 0 {
				if len(rows) == 0 || rows[0].Source != src.ID || rows[0].Reverses != src.Related {
					t.Fatal("missing reversal")
				}
				rows = rows[1:]
			}
			seen++
		}
		if len(rows) != 0 {
			t.Fatal("detached cash journal")
		}
		if p.NextCursor == "" {
			break
		}
		q.Cursor = p.NextCursor
	}
	if seen != total {
		t.Fatal("missing sources", seen)
	}
	q.Cursor = seed.NextCursor
	apply(ctx, d.b, opsCorrection(first.ID, "hold-correction")).check(t, nil, false)
	opsGet(t, d, s, q, "VERSION_CONFLICT")
}

func TestOpsAllocationHistory(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	a := opsRegister(t, d, s, opsVerified("A", "USDT", "200", "RECEIPT"))
	b := opsRegister(t, d, s, opsVerified("B", "USDT", "200", "RECEIPT"))
	opsRegister(t, d, s, opsVerified("C", "USDT", "200", "RECEIPT"))
	for _, name := range []string{"00030_policy_board", "00031_ops_recon", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	o := opsDue(t, d, s)
	var receipts []ops.Receipt
	for i, j := range []ops.Journal{a, b, b, b, b} {
		key := fmt.Sprintf("alloc-%d", i)
		cmd := opsClaim(o, j, key, "1")
		r := opsDo(t, d, s, cmd, "")
		receipts = append(receipts, r)
		sameReceipt(t, r, opsDo(t, d, s, cmd, ""))
		sameReceipt(t, r, opsGet(t, d, s, ops.Query{Resource: "operations", ID: key}, "").(ops.Receipt))
		o = r.Current.(ops.Obligation)
		if !o.AllocationOnly || len(o.Allocations) != 1 || len(o.Sources) != 1 || o.Allocations[0].OperationID != key ||
			o.Sources[0].ID != j.Source || o.Sources[0].Account != "cash" || o.Allocations[0].Source != j.Source || o.NextCursor != "" {
			t.Fatal("receipt includes another source or action", o)
		}
	}
	q := ops.Query{Resource: "obligations", ID: o.ID, Limit: 2}
	var pages []ops.Obligation
	var got []string
	for {
		p := opsGet(t, d, s, q, "").(ops.Obligation)
		checkFundsSize(t, p)
		if p.AllocationOnly || len(pages) > 3 || len(p.Allocations) > 2 || len(p.Sources) > 2 || len(p.NextCursor) > 512 || len(pages) > 0 && p.AsOf != pages[0].AsOf {
			t.Fatal("invalid history page", p)
		}
		for _, src := range p.Sources {
			if src.Account != "cash" {
				t.Fatal("source must expose its authorized ledger alias")
			}
		}
		pages = append(pages, p)
		for _, row := range p.Allocations {
			if !slices.ContainsFunc(p.Sources, func(x ops.Source) bool { return x.ID == row.Source }) {
				t.Fatal("unbound allocation", row)
			}
			got = append(got, row.OperationID)
		}
		if p.NextCursor == "" {
			break
		}
		q.Cursor = p.NextCursor
	}
	if !slices.Equal(got, []string{"alloc-4", "alloc-3", "alloc-2", "alloc-1", "alloc-0"}) || len(pages) != 3 || pages[0].Sources[0].ID != "C" || len(pages[1].Sources) != 1 || pages[1].Sources[0].ID != "B" || pages[2].Sources[1].ID != "A" {
		t.Fatal("history reordered, repeated or lost", got)
	}
	q.Cursor = pages[0].NextCursor
	changed := s
	changed.Revision++
	opsGet(t, d, changed, q, "INVALID_CONFIG")
	changed = s
	changed.Grants = nil
	opsGet(t, d, changed, q, "FORBIDDEN")
	q.Limit = 1
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	q.Limit = 2
	opsDo(t, d, s, opsClaim(o, a, "newer", "1"), "")
	opsGet(t, d, s, q, "VERSION_CONFLICT")
	sameReceipt(t, receipts[0], opsGet(t, d, s, ops.Query{Resource: "operations", ID: "alloc-0"}, "").(ops.Receipt))
}

// Reconstruct the earlier writer's receipt from real assignments. It copied
// every allocation for each source in the first source page into the receipt.
func archiveAllocation(t *testing.T, d *database, s ops.Operator, cmd ops.Allocation, beyondFirst bool) ops.Obligation {
	t.Helper()
	ctx := t.Context()
	raw, err := json.Marshal([]any{s.Entity, s.Actor, "SETTLEMENT_ALLOCATE", "", cmd})
	requireOK(t, err)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	actor := fmt.Sprintf("%x", sha256.Sum256([]byte(s.Actor)))
	rev, err := strconv.ParseInt(cmd.ExpectedVersion, 10, 64)
	requireOK(t, err)
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	q := db.New(tx)
	var old ops.Obligation
	err = postgres.New(paymentTx{tx}).WithinFacts(ctx, func(f *postgres.Facts) error {
		claim, e := q.ClaimOperation(ctx, db.ClaimOperationParams{EntityID: s.Entity, Actor: s.Actor, OperationID: cmd.OperationID, AuthRevision: s.Revision, Action: "SETTLEMENT_ALLOCATE", Fingerprint: digest, RequestID: "old-version", Peer: "127.0.0.1"})
		if e != nil {
			return e
		}
		_, e = f.Allocate(ctx, settlement.Allocation{Command: settlement.Command{Key: settlement.Key{Entity: s.Entity, Institution: "client", ObligationID: 1}, Operation: "ops:" + actor[:32] + "-" + cmd.OperationID, Actor: s.Actor, Expected: rev - 1}, EvidenceID: 1, Quantity: units(t, cmd.Amount)})
		if e != nil {
			return e
		}
		page := ops.Query{Resource: "obligations", ID: cmd.ObligationID, Limit: 100}
		var history []ops.Assigned
		for {
			result, e := f.ReadOperations(ctx, s, page)
			if e != nil {
				return e
			}
			old = result.(ops.Obligation)
			history = append(history, old.Allocations...)
			if old.NextCursor == "" {
				break
			}
			page.Cursor = old.NextCursor
		}
		// The old writer had neither deadline and review metadata nor account aliases.
		old.DueAt, old.ReviewReason = "", ""
		for i := range old.Sources {
			old.Sources[i].Account = ""
		}
		slices.Reverse(history)
		old.Allocations = history
		before := "PARTIAL"
		if beyondFirst {
			before = "RECEIVABLE"
			// The prior writer displayed the first 50 sources in ascending
			// event-ID order, then filtered the actions to those sources.
			slices.SortFunc(old.Sources, func(a, b ops.Source) int { return strings.Compare(a.ID, b.ID) })
			if len(old.Sources) != 51 || old.Sources[50].ID != cmd.Source || len(history) != 1 || history[0].Source != cmd.Source {
				t.Fatal("not an omitted-source case")
			}
			old.Sources, old.Allocations = old.Sources[:50], []ops.Assigned{}
			scope := strings.Join([]string{s.Entity, s.Actor, strconv.FormatInt(s.Revision, 10), "obligations", "", old.ID, "", "", "", "", "", ""}, "|")
			token, e := json.Marshal(struct {
				Scope, Last string
				At          int64
			}{fmt.Sprintf("ops:%x", sha256.Sum256([]byte(scope))), old.Sources[49].ID, math.MaxInt64})
			if e != nil {
				return e
			}
			old.NextCursor = base64.RawURLEncoding.EncodeToString(token)
		}
		receipt := ops.Receipt{OperationID: cmd.OperationID, Revision: strconv.FormatInt(claim.ID, 10), Status: "APPLIED", Current: old,
			Audit: &ops.Audit{Section: "settlement", Kind: "SETTLEMENT_ALLOCATE", OperationID: cmd.OperationID, ResourceID: old.ID, Version: old.Version, Actor: s.Actor, Reason: cmd.Reason, Currency: "USDT", OldValue: before, NewValue: old.State, EffectiveAt: time.UnixMicro(claim.StartedUs).UTC().Format("2006-01-02T15:04:05.000Z")}}
		payload, e := json.Marshal(receipt)
		if e != nil {
			return e
		}
		if (len(payload) <= 64<<10) != beyondFirst {
			t.Fatal("wrong archive size", len(payload))
		}
		t.Logf("stored %d bytes, %d sources, %d assignments", len(payload), len(old.Sources), len(old.Allocations))
		return q.SaveOperation(ctx, db.SaveOperationParams{EntityID: s.Entity, CommandID: claim.ID, Party: old.Party, AccountKey: "cash", Receipt: payload})
	})
	requireOK(t, err)
	return old
}

func TestOpsAllocationArchive(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	j := opsRegister(t, d, s, opsVerified(strings.Repeat("X", 64), "USDT", "3503.5", "RECEIPT"))
	o := opsDue(t, d, s)
	for i := range 350 {
		key := fmt.Sprintf("old-%03d-", i) + strings.Repeat("A", 56)
		r := opsDo(t, d, s, opsClaim(o, j, key, "1"), "")
		checkFundsSize(t, r)
		o = r.Current.(ops.Obligation)
	}
	cmd := opsClaim(o, j, "legacy", "1")
	archived := archiveAllocation(t, d, s, cmd, false)
	if len(archived.Allocations) != 351 || archived.Sources[0].Remaining != "3152.5" {
		t.Fatal("history incomplete")
	}
	for _, name := range []string{"00030_policy_board", "00031_ops_recon", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	fresh := opsDo(t, d, s, opsClaim(archived, j, "later", "2"), "")
	if fresh.Current.(ops.Obligation).Sources[0].Remaining != "3150.5" {
		t.Fatal("new allocation not applied")
	}
	query := ops.Query{Resource: "operations", ID: cmd.OperationID}
	read := opsGet(t, d, s, query, "").(ops.Receipt)
	checkFundsSize(t, read)
	sameReceipt(t, read, opsDo(t, d, s, cmd, ""))
	view := read.Current.(ops.Obligation)
	raw, err := json.Marshal(view)
	requireOK(t, err)
	if strings.Contains(string(raw), `"dueAt"`) || strings.Contains(string(raw), `"reviewReason"`) || fresh.Current.(ops.Obligation).DueAt == "" {
		t.Fatal("the archived reply and the current settlement must keep their respective schemas")
	}
	if !view.AllocationOnly || view.Version != archived.Version || view.AsOf != archived.AsOf || view.NextCursor != "" || !slices.Equal(view.Sources, archived.Sources) || !slices.Equal(view.Allocations, archived.Allocations[350:]) {
		t.Fatal("did not preserve historical terms", view)
	}
	limited := s
	limited.Revision++
	opsGet(t, d, limited, query, "FORBIDDEN")
	cmd.Amount = "2"
	opsDo(t, d, s, cmd, "OPERATION_MISMATCH")
	expect(t, d.a, "(SELECT count(*)=352 FROM settlement_actions) AND (SELECT jsonb_array_length(receipt->'current'->'allocations')=351 FROM ops_receipts JOIN ops_commands ON command_id=id WHERE operation_id='legacy')")
}

func TestOpsAllocationArchiveMissingSource(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	j := opsRegister(t, d, s, opsVerified("Z-last", "USDT", "3503.5", "RECEIPT"))
	for i := range 50 {
		opsRegister(t, d, s, opsVerified(fmt.Sprintf("A-%02d", i), "USDT", "1", "RECEIPT"))
	}
	cmd := opsClaim(opsDue(t, d, s), j, "omitted", "1")
	original := archiveAllocation(t, d, s, cmd, true)
	for _, name := range []string{"00030_policy_board", "00031_ops_recon", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	newer := opsDo(t, d, s, opsClaim(original, j, "subsequent", "2"), "")
	if newer.Current.(ops.Obligation).Sources[0].Remaining != "3500.5" {
		t.Fatal("new allocation not applied")
	}
	q := ops.Query{Resource: "operations", ID: cmd.OperationID}
	got := opsGet(t, d, s, q, "").(ops.Receipt)
	checkFundsSize(t, got)
	sameReceipt(t, got, opsDo(t, d, s, cmd, ""))
	var view struct{ Current ops.Obligation }
	raw, err := json.Marshal(got)
	requireOK(t, err)
	requireOK(t, json.Unmarshal(raw, &view))
	o := view.Current
	if !o.AllocationOnly || o.NextCursor != "" || o.Sources == nil || len(o.Sources) != 0 || len(o.Allocations) != 1 {
		t.Fatalf("incomplete archive returned as success: allocationOnly=%v sources=%d assignments=%d cursor=%t", o.AllocationOnly, len(o.Sources), len(o.Allocations), o.NextCursor != "")
	}
	a := o.Allocations[0]
	if a.OperationID != cmd.OperationID || a.Source != cmd.Source || a.Amount != "1" || got.Audit.Version != original.Version ||
		o.Version != original.Version || o.CashVersion != original.CashVersion || o.PolicyVersion != original.PolicyVersion ||
		o.Incoming != original.Incoming || o.Outgoing != original.Outgoing || o.AsOf != original.AsOf {
		t.Fatal("archive action or financial terms changed")
	}
	expect(t, d.a, `(SELECT count(*)=2 FROM settlement_actions)
 AND (SELECT 'J-'||journal_id=$1 AND delta=1 FROM settlement_actions WHERE revision=1)
 AND (SELECT jsonb_array_length(receipt->'current'->'allocations')=0 AND jsonb_array_length(receipt->'current'->'sources')=50
      FROM ops_receipts JOIN ops_commands ON command_id=id WHERE operation_id='omitted')`, a.Journal)
	// The immutable action is also fenced to the historical revision and
	// posting account, even if an operator has the whole entity in scope.
	selector := db.ArchivedAllocationParams{EntityID: s.Entity, InstitutionID: original.Party, Actor: s.Actor,
		OperationID:  "ops:" + fmt.Sprintf("%x", sha256.Sum256([]byte(s.Actor)))[:32] + "-" + cmd.OperationID,
		ObligationID: 1, AccountKey: "cash", Revision: 1}
	dao := db.New(d.b)
	if entry, e := dao.ArchivedAllocation(t.Context(), selector); e != nil || entry.EventID != a.Source || entry.Journal != a.Journal {
		t.Fatal("original allocation not found", e)
	}
	for _, alter := range []func(*db.ArchivedAllocationParams){
		func(x *db.ArchivedAllocationParams) { x.Revision++ },
		func(x *db.ArchivedAllocationParams) { x.AccountKey = "another-account" },
		func(x *db.ArchivedAllocationParams) { x.InstitutionID = "another-party" },
		func(x *db.ArchivedAllocationParams) { x.Actor = "another-operator" },
	} {
		bad := selector
		alter(&bad)
		if _, e := dao.ArchivedAllocation(t.Context(), bad); !errors.Is(e, pgx.ErrNoRows) {
			t.Fatal("archive search escaped its scope", e)
		}
	}
	for _, restrict := range []func(*ops.Operator){
		func(v *ops.Operator) { v.Revision++ },
		func(v *ops.Operator) { v.AllAccounts = false; v.Accounts = []string{"other"} },
		func(v *ops.Operator) { v.AllParties = false; v.Parties = []string{"other"} },
	} {
		limited := s
		restrict(&limited)
		opsGet(t, d, limited, q, "FORBIDDEN")
		opsDo(t, d, limited, cmd, "FORBIDDEN")
	}
	other := s
	other.Actor = "someone-else"
	opsGet(t, d, other, q, "NOT_FOUND")
	cmd.Amount = "2"
	opsDo(t, d, s, cmd, "OPERATION_MISMATCH")
}
