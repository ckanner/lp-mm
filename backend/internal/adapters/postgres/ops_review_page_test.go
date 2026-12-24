package postgres

import (
	"encoding/json"
	wire "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func reviewExample(booked, pending int) ops.ReviewCase {
	at := "2026-12-12T22:59:00.000Z"
	c := ops.ReviewCase{AsOf: at, ClientID: "original", ExternalID: "H-1", Revision: "2", Account: "demo", Venue: "alpha", Pair: "BTC/USDT",
		Side: "BUY", State: "OPEN", Reason: "CONFIRMED", Requested: "1000", Confirmed: opNumber(int64(booked)),
		Held: opNumber(int64(1000 - booked)), Released: "0", LastEvent: &at, Fills: []ops.Fill{}}
	for i := range booked {
		c.Fills = append(c.Fills, ops.Fill{FillID: fmt.Sprintf("%0128d", booked-i), Quantity: "1", Price: "100", Proof: strings.Repeat("P", 128), At: at})
	}
	if pending != 0 {
		c.Proof, c.CheckedAt = "observation", &at
		c.Preview = &ops.ReviewPreview{RemoteID: "remote", Status: "PARTIAL", At: at, Filled: opNumber(int64(pending))}
		for j := range pending {
			c.Preview.Fills = append(c.Preview.Fills, ops.ReviewFill{FillID: fmt.Sprintf("%0128d", j+1), Quantity: "1", Price: "100", Fee: "0", At: at})
		}
	}
	return c
}

func reviewOutput(t *testing.T, v any) []byte {
	t.Helper()
	b, err := wire.Marshal(v)
	if err != nil {
		t.Fatalf("wire encoding failed: %v", err)
	}
	return b
}

func reviewDenied(t *testing.T, s ops.Operator, q ops.Query, v any, code string) {
	t.Helper()
	out, err := reviewDelivery(s, q, v)
	if out != nil || err == nil || err.Error() != code {
		t.Fatalf("invalid page must return only %s, got %v", code, err)
	}
}

func TestReviewDeliveryPages(t *testing.T) {
	for _, n := range [][2]int{{177, 91}, {81, 193}, {201, 0}, {0, 300}} {
		s, c := opAdmin(), reviewExample(n[0], n[1])
		before := asJSON(c)
		q := ops.Query{Resource: "review", ID: c.ExternalID}
		total := max(n[0], n[1])
		var snapshot string
		for offset := 0; offset < total; {
			got, err := reviewDelivery(s, q, c)
			out, ok := got.(ops.ReviewCase)
			if err != nil || !ok || out.Page == nil || len(reviewOutput(t, got)) > 56<<10 {
				t.Fatal("live projection missing or oversized", n, offset, err)
			}
			p := out.Page
			if snapshot == "" {
				snapshot = p.Snapshot
			}
			if p.Source != "LIVE" || len(snapshot) != 64 || p.Snapshot != snapshot || p.Offset != offset ||
				p.BookedCount != n[0] || p.PreviewCount != n[1] || p.Take != min(50, total-offset) || out.AsOf != c.AsOf {
				t.Fatal("wrong metadata", n, offset)
			}
			stop := offset + p.Take
			if out.Fills == nil || !slices.Equal(out.Fills, c.Fills[min(n[0], offset):min(n[0], stop)]) {
				t.Fatal("wrong booked window")
			}
			if c.Preview == nil {
				if out.Preview != nil {
					t.Fatal("invented venue proof")
				}
			} else if out.Preview == nil || out.Preview.Fills == nil || out.Preview.Filled != c.Preview.Filled ||
				!slices.Equal(out.Preview.Fills, c.Preview.Fills[min(n[1], offset):min(n[1], stop)]) {
				t.Fatal("wrong pending window")
			}
			if (stop == total) != (p.NextCursor == "") || stop < total && !strings.HasPrefix(p.NextCursor, fmt.Sprintf("L.F1.%d.", stop)) {
				t.Fatal("wrong live continuation")
			}
			if !equalRecord(before, asJSON(c)) {
				t.Fatal("projection changed complete evidence")
			}
			q.Cursor, offset = p.NextCursor, stop
			c.AsOf = "2026-12-12T23:00:00.000Z"
			before = asJSON(c)
		}
	}
}

func TestReviewDeliveryFences(t *testing.T) {
	s, c := opAdmin(), reviewExample(160, 130)
	q := ops.Query{Resource: "review", ID: c.ExternalID}
	got, err := reviewDelivery(s, q, c)
	if err != nil || got.(ops.ReviewCase).Page == nil {
		t.Fatal("missing first window", err)
	}
	p := *got.(ops.ReviewCase).Page
	for _, cursor := range []string{
		"bad", "L.50." + p.Snapshot, "L.F1.50." + p.Snapshot,
		reviewCursor(p, 0), reviewCursor(p, 160), "R" + p.NextCursor[1:],
		strings.Replace(p.NextCursor, ".50.", ".51.", 1),
	} {
		q.Cursor = cursor
		reviewDenied(t, s, q, c, "VERSION_CONFLICT")
	}
	q.Cursor = p.NextCursor
	for _, mutate := range []func(*ops.Operator, *ops.ReviewCase){
		func(a *ops.Operator, _ *ops.ReviewCase) { a.Entity = "second" },
		func(a *ops.Operator, _ *ops.ReviewCase) { a.Actor = "second" },
		func(a *ops.Operator, _ *ops.ReviewCase) { a.Revision++ },
		func(_ *ops.Operator, c *ops.ReviewCase) { c.Proof = "superseded" },
		func(_ *ops.Operator, c *ops.ReviewCase) { c.Revision = "4" },
		func(_ *ops.Operator, c *ops.ReviewCase) { c.ExternalID = "H-2" },
		func(_ *ops.Operator, c *ops.ReviewCase) { c.Fills[159].Proof = "later" },
		func(_ *ops.Operator, c *ops.ReviewCase) { c.Preview.Fills[129].Price = "99" },
	} {
		operator, changed := s, reviewExample(160, 130)
		mutate(&operator, &changed)
		reviewDenied(t, operator, q, changed, "VERSION_CONFLICT")
	}
	reviewDenied(t, s, q, reviewExample(2, 0), "VERSION_CONFLICT")
	q.Resource = "operations"
	reviewDenied(t, s, q, ops.Receipt{Audit: &ops.Audit{Kind: "CASH_REGISTER"}}, "INVALID_CONFIG")
}

func TestReviewReceiptPages(t *testing.T) {
	s := opAdmin()
	q := ops.Query{Resource: "operations", ID: "review-1"}
	for _, n := range []int{0, 66, 240} {
		full := ops.Receipt{OperationID: q.ID, Revision: "9", Status: "APPLIED", Audit: &ops.Audit{Kind: "EXTERNAL_REVIEW", OperationID: q.ID, Version: "2", ResourceID: "H-1"},
			Current: reviewExample(214, n)}
		issued, err := reviewDelivery(s, ops.Query{}, full)
		if err != nil {
			t.Fatal(err)
		}
		first := issued.(ops.Receipt).Current.(ops.ReviewCase)
		if first.Page == nil || first.Page.Source != "RECEIPT" || !strings.HasPrefix(first.Page.NextCursor, "R.F1.50.") {
			t.Fatal("wrong receipt continuation")
		}
		var replay ops.Receipt
		if json.Unmarshal(asJSON(full), &replay) != nil {
			t.Fatal("receipt fixture")
		}
		body := replay.Current.(map[string]any)
		q.Cursor = ""
		read, err := reviewDelivery(s, q, replay)
		if err != nil || !equalRecord(asJSON(read), asJSON(issued)) {
			t.Fatal("fresh and archived first pages differ", err)
		}
		q.Cursor = first.Page.NextCursor
		changed := replay
		changed.OperationID = "other"
		reviewDenied(t, s, q, changed, "VERSION_CONFLICT")
		reviewDenied(t, s, q, full.Current, "VERSION_CONFLICT")
		body["asOf"] = "2026-12-12T23:01:00.000Z"
		reviewDenied(t, s, q, replay, "VERSION_CONFLICT")
		if n == 0 {
			delete(body, "clientId")
			delete(body, "preview")
		}
		before := asJSON(replay)
		q.Cursor = ""
		var booked, pending []any
		for {
			page, e := reviewDelivery(s, q, replay)
			if e != nil || len(reviewOutput(t, page)) > 56<<10 {
				t.Fatal("oversized archive", e)
			}
			current := page.(ops.Receipt).Current.(map[string]any)
			meta := current["page"].(ops.ReviewPage)
			_, client := current["clientId"]
			_, preview := current["preview"]
			if client != (n != 0) || preview != client {
				t.Fatal("changed legacy shape")
			}
			booked = append(booked, current["fills"].([]any)...)
			if preview {
				pending = append(pending, current["preview"].(map[string]any)["fills"].([]any)...)
			}
			q.Cursor = meta.NextCursor
			if q.Cursor == "" {
				break
			}
		}
		if !equalRecord(before, asJSON(replay)) || !equalRecord(asJSON(booked), asJSON(body["fills"])) ||
			len(pending) != n || n != 0 && !equalRecord(asJSON(pending), asJSON(body["preview"].(map[string]any)["fills"])) {
			t.Fatal("losing, replacing or mutating receipt rows")
		}
	}
}

func TestReviewDeliveryBounds(t *testing.T) {
	s := opAdmin()
	for _, size := range []int{65535, 65536, 65537} {
		c := reviewExample(200, 0)
		delta := len(reviewOutput(t, c)) - size
		for j := range c.Fills {
			if delta <= 0 {
				break
			}
			trim := min(127, delta)
			c.Fills[j].Proof = c.Fills[j].Proof[trim:]
			delta -= trim
		}
		if len(reviewOutput(t, c)) != size {
			t.Fatal("boundary fixture")
		}
		page, e := reviewDelivery(s, ops.Query{Resource: "review"}, c)
		if e != nil || (page.(ops.ReviewCase).Page != nil) != (size > 65536) || len(reviewOutput(t, page)) > 65536 {
			t.Fatal("incorrect byte threshold", size, e)
		}
	}
	for _, kind := range []string{"HEDGE_RESUME", "EXTERNAL_REVIEW"} {
		large := ops.Receipt{Audit: &ops.Audit{Kind: kind}, Current: reviewExample(200, 0)}
		if part, e := reviewDelivery(s, ops.Query{Resource: "operations"}, large); e != nil || part.(ops.Receipt).Current.(ops.ReviewCase).Page == nil {
			t.Fatal("oversized receipt was not paged", kind, e)
		}
	}
	r := ops.Receipt{Audit: &ops.Audit{Kind: "EXTERNAL_REVIEW"}, Current: reviewExample(200, 0)}
	q := ops.Query{Resource: "operations"}
	// A historic field may be wider than allowed for new records. Budget
	// the entire receipt, not just the arrays.
	r.Audit.Reason = strings.Repeat("核", 15000)
	page, e := reviewDelivery(s, q, r)
	if e != nil || len(reviewOutput(t, page)) > 56<<10 || page.(ops.Receipt).Current.(ops.ReviewCase).Page.Take >= 50 {
		t.Fatal("receipt envelope was not budgeted", e)
	}
	r.Audit.Reason = strings.Repeat("核", 23000)
	reviewDenied(t, s, q, r, "REPORT_TOO_LARGE")
	r.Status = "EXECUTION_MISMATCH"
	reviewDenied(t, s, q, r, "REPORT_TOO_LARGE")
	got, e := reviewDelivery(s, ops.Query{}, r)
	if e != nil || got.(ops.Receipt).Status != "EXECUTION_MISMATCH" {
		t.Fatal("lost committed conflict")
	}
	for _, current := range []any{make(chan int), false, map[string]any{"fills": []any{}, "preview": false}} {
		r.Current = current
		if _, e = reviewDelivery(s, q, r); !errors.Is(e, ErrInvalid) {
			t.Fatal("unreadable receipt", e)
		}
	}
}

func TestReviewDeliverySession(t *testing.T) {
	r := authReq
	r.Surface = id.Operations
	profile := id.Profile{Organization: r.Organization, Principal: "admin", Role: id.Operator, Grants: []string{"EXTERNAL_READ", "EXTERNAL_REVIEW", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}
	ticket := authn.Issue()
	in := ops.Request{Query: ops.Query{Resource: "operations", ID: "review-1"}}
	body := asJSON(ops.Receipt{OperationID: in.Query.ID, Audit: &ops.Audit{Kind: "EXTERNAL_REVIEW"}, Current: reviewExample(210, 0)})
	for _, start := range []int{0, 50} {
		steps := []sqlStep{sessionSQL("LockSession", profile, 320000), meterSQL, auditSQL,
			sessionSQL("ReadSession", profile, 320000), rowOf("ReadOperation", "EXTERNAL_REVIEW", "a", int64(1), "", "", "", true, body, false), activeSQL}
		runAccess(t, steps, func(store *Store) error {
			result, e := store.RunOperations(t.Context(), r, authPolicy, ticket, in)
			if e != nil {
				return e
			}
			current := result.(ops.Receipt).Current.(map[string]any)
			p, ok := current["page"].(ops.ReviewPage)
			if !ok || p.Offset != start || len(current["fills"].([]any)) != 50 || p.NextCursor == "" {
				t.Fatal("authorized receipt was not windowed")
			}
			in.Query.Cursor = p.NextCursor
			return nil
		}, nil, 2)
	}
}
