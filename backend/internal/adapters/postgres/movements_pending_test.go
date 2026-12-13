package postgres

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestPendingMovementRead(t *testing.T) {
	s := movementAdmin()
	s.Role = "ops-reader"
	s.Grants = []string{"OPS_CONTEXT", "CASH_READ", "REGISTRY_READ"}
	q := ops.Query{Resource: "pending-movements", Limit: 1}
	var page mv.PendingPage
	read := func(f *Facts) (e error) { page, e = f.ReadPendingMovements(t.Context(), s, q); return e }
	_, v, _ := paymentSample("RECEIPT")
	a := pendingMovement{"P-" + strings.Repeat("b", 32), orderUS, paymentEvidence(t, v)}
	b := a
	b.Token = "P-" + strings.Repeat("a", 32)
	mark := strings.Repeat("1", 64)
	query := func(data []byte) []sqlStep { return []sqlStep{rowOf("PendingMovementPage", orderUS, mark, data)} }
	set := query(asJSON([]pendingMovement{a, b}))
	orderInterrupt(t, set, read)
	orderRun(t, set, read, nil)
	if len(page.Items) != 1 || page.Items[0].PendingID != a.Token || page.NextCursor == "" || len(page.NextCursor) > 512 {
		t.Fatal(page)
	}
	q.Cursor = page.NextCursor
	original := q
	orderRun(t, []sqlStep{rowOf("PendingMovementPage", orderUS+10000, mark, asJSON([]pendingMovement{b}))}, read, nil)
	if len(page.Items) != 1 || page.Items[0].PendingID != b.Token || page.AsOf != opStamp(orderUS) || page.NextCursor != "" {
		t.Fatal("lost cut", page)
	}
	opFail(t, []sqlStep{rowOf("PendingMovementPage", orderUS, strings.Repeat("a", 64), []byte("[]"))}, read, "VERSION_CONFLICT")
	for _, bad := range []string{"bad", q.Cursor + "a", strings.Replace(q.Cursor, a.Token, b.Token, 1), strings.Replace(q.Cursor, mark, strings.Repeat("9", 64), 1)} {
		q.Cursor = bad
		opFail(t, nil, read, "INVALID_CONFIG")
	}
	q = original
	q.Limit++
	opFail(t, nil, read, "INVALID_CONFIG")
	q = original
	s.Revision++
	opFail(t, nil, read, "INVALID_CONFIG")
	s.Revision--
	s.Actor = "someone-else"
	opFail(t, nil, read, "INVALID_CONFIG")
	s.Actor = movementAdmin().Actor
	q = ops.Query{Kind: "BROKER_CLOSE"}
	opFail(t, nil, read, "INVALID_CONFIG")
	q = ops.Query{Limit: 201}
	opFail(t, nil, read, "INVALID_CONFIG")
	q = ops.Query{}
	grants := s.Grants
	for i := range grants {
		s.Grants = slices.Delete(slices.Clone(grants), i, i+1)
		opFail(t, nil, read, "FORBIDDEN")
	}
	s.Grants = grants
	for _, data := range [][]byte{[]byte("null"), []byte("{"), asJSON([]pendingMovement{{}})} {
		orderRun(t, query(data), read, ErrInvalid)
	}
	// Do not sign a cursor beyond a regressed read clock or display
	// a proof which purports to predate the underlying payment.
	for _, offset := range []int64{-1000, 1000} {
		bad := b
		bad.Micros = orderUS + offset
		orderRun(t, query(asJSON([]pendingMovement{bad})), read, ErrInvalid)
	}
	b.Token = "raw-label"
	orderRun(t, query(asJSON([]pendingMovement{b})), read, ErrInvalid)
	s.Entity = "neighbor"
	opFail(t, set, read, "FORBIDDEN")
	s.Entity = a.Body.Entity
	s.AllAccounts = false
	s.Accounts = []string{"bank"}
	opFail(t, set, read, "FORBIDDEN")
	s.Accounts = append(s.Accounts, "suspense")
	orderRun(t, set, read, nil)
	s.AllParties = false
	s.Parties = []string{"other"}
	opFail(t, set, read, "FORBIDDEN")
	q.Party = "client"
	opFail(t, nil, read, "FORBIDDEN")
}

func TestPendingMovementBytes(t *testing.T) {
	s := movementAdmin()
	_, v, _ := paymentSample("TRANSFER")
	a := pendingMovement{"", orderUS, paymentEvidence(t, v)}
	rows := slices.Repeat([]pendingMovement{a}, 200)
	for i := range rows {
		rows[i].Token = fmt.Sprintf("P-%032x", 200-i)
	}
	mark := strings.Repeat("f", 64)
	set := []sqlStep{rowOf("PendingMovementPage", orderUS, mark, asJSON(rows))}
	var page mv.PendingPage
	q := ops.Query{Limit: 200}
	read := func(f *Facts) (e error) { page, e = f.ReadPendingMovements(t.Context(), s, q); return e }
	s.AllParties = false
	opFail(t, set, read, "FORBIDDEN")
	s.AllParties = true
	orderRun(t, set, read, nil)
	n := len(page.Items)
	if n == 0 || n >= 200 || len(asJSON(page)) > 64<<10 || page.NextCursor != pendingCursor(s, q, orderUS, rows[n-1].Token, mark, orderUS) {
		t.Fatal("byte cap or continuation lost", n)
	}
}
