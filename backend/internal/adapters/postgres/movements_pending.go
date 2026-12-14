package postgres

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

var pendingID = regexp.MustCompile(`^P-[0-9a-f]{32}$`)
var pendingMark = regexp.MustCompile(`^[0-9a-f]{64}$`)

type pendingMovement struct {
	Token  string
	Micros int64
	Body   mv.Verification
}

func (r pendingMovement) project(s ops.Operator, asOf int64) (mv.PendingItem, error) {
	v := r.Body
	// Reuse the importer's shape checks only. Keep the already sealed
	// verification private and never send proof metadata to a browser.
	if _, err := v.Seal(); err != nil || !pendingID.MatchString(r.Token) || r.Micros <= 0 || r.Micros > asOf || r.Micros%1000 != 0 {
		return mv.PendingItem{}, ErrInvalid
	}
	if v.Entity != s.Entity || v.Party == "" && !s.EntityWide() {
		return mv.PendingItem{}, opForbidden()
	}
	for _, key := range v.Accounts() {
		if !s.Within(v.Party, key) {
			return mv.PendingItem{}, opForbidden()
		}
	}
	item := mv.PendingItem{PendingID: r.Token, RecordedAt: opStamp(r.Micros), Party: v.Party, Kind: v.Kind}
	for _, e := range v.Legs {
		if e.OccurredAt > item.RecordedAt {
			return mv.PendingItem{}, ErrInvalid
		}
		l := e.Leg
		item.Legs = append(item.Legs, mv.PendingLeg{LegID: l.LegID, ExternalID: l.ExternalID, LedgerKey: l.LedgerKey,
			Channel: l.Channel, Network: l.Network, Currency: l.Currency, Amount: l.Amount, OccurredAt: e.OccurredAt})
	}
	return item, nil
}

// A cursor binds a public sort key to the actor, grants, filters and visible
// queue fingerprint. It conveys no authority. SQL reapplies the entire scope.
func pendingCursor(s ops.Operator, q ops.Query, at int64, id, mark string, asOf int64) string {
	q.Cursor = ""
	digest := bookDigest(s, "pending-movements-v1", s.AllParties, s.Parties, s.AllAccounts, s.Accounts, s.Grants, q, at, id, mark, asOf)
	return strings.Join([]string{opNumber(at), id, mark, opNumber(asOf), digest}, ".")
}

func (f *Facts) ReadPendingMovements(ctx context.Context, s ops.Operator, q ops.Query) (mv.PendingPage, error) {
	if !s.Valid() || !s.Has("OPS_CONTEXT") || !s.Has("CASH_READ") || !s.Has("REGISTRY_READ") || !s.Within(q.Party, "") {
		return mv.PendingPage{}, opForbidden()
	}
	from, until := bookTime(q.From), bookTime(q.Until)
	if !bookFilter(from, until, q.Limit, q.Currency, q.Party) || !slices.Contains([]string{"", "RECEIPT", "DELIVERY", "DEPOSIT", "CAPITAL_IN", "CAPITAL_OUT", "TRANSFER", "TOP_UP", "EXCHANGE"}, q.Kind) {
		return mv.PendingPage{}, opInvalid()
	}
	size := bookLimit(q.Limit)
	params := db.PendingMovementPageParams{Entity: s.Entity, EntityWide: s.EntityWide(), AllParties: s.AllParties, Parties: s.Parties,
		AllAccounts: s.AllAccounts, Accounts: s.Accounts, Party: q.Party, Kind: q.Kind, Currency: q.Currency,
		FromUs: from, UntilUs: until, MaxRows: size + 1}
	var mark string
	var asOf int64
	if q.Cursor != "" {
		parts := strings.SplitN(q.Cursor, ".", 5)
		if len(parts) != 5 {
			return mv.PendingPage{}, opInvalid()
		}
		params.BeforeUs, params.BeforeID, mark, asOf = bookNumber(parts[0]), parts[1], parts[2], bookNumber(parts[3])
		if asOf < params.BeforeUs || params.BeforeUs == 0 || params.BeforeUs%1000 != 0 || !pendingID.MatchString(params.BeforeID) || !pendingMark.MatchString(mark) ||
			q.Cursor != pendingCursor(s, q, params.BeforeUs, params.BeforeID, mark, asOf) {
			return mv.PendingPage{}, opInvalid()
		}
	}
	row, err := f.q.PendingMovementPage(ctx, params)
	if err != nil {
		return mv.PendingPage{}, err
	}
	if mark == "" {
		asOf = row.AtUs
	} else if mark != row.Mark || asOf > row.AtUs {
		return mv.PendingPage{}, opError("VERSION_CONFLICT")
	}
	var rows []pendingMovement
	if row.AtUs <= 0 || !pendingMark.MatchString(row.Mark) || json.Unmarshal(row.Items, &rows) != nil || rows == nil {
		return mv.PendingPage{}, ErrInvalid
	}
	page := mv.PendingPage{AsOf: opStamp(asOf), Items: []mv.PendingItem{}}
	used := 0
	for i, r := range rows {
		item, err := r.project(s, asOf)
		if err != nil {
			return mv.PendingPage{}, err
		}
		raw, _ := json.Marshal(item)
		used += len(raw) + 1
		// A valid single group has at most two bounded legs. Reserve the
		// remainder of the 64 KiB response for the envelope and cursor.
		if i > 0 && (i >= int(size) || used > 52<<10) {
			last := rows[i-1]
			page.NextCursor = pendingCursor(s, q, last.Micros, last.Token, row.Mark, asOf)
			break
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
