package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

type paymentRow struct {
	Operation string `json:"operation_id"`
	Journal   int64  `json:"journal_id"`
	Micros    int64
	Reversed  bool
	Body      mv.Verification
}

func (r paymentRow) project(s ops.Operator) (mv.Item, error) {
	v := r.Body
	if r.Journal < 1 || r.Micros < 1 || !orders.ValidID(r.Operation) || v.Entity != s.Entity || v.Party == "" && !s.EntityWide() || len(v.Legs) < 1 || len(v.Legs) > 2 {
		return mv.Item{}, ErrInvalid
	}
	item := mv.Item{OperationID: r.Operation, JournalID: opCashID(r.Journal), Kind: v.Kind, Party: v.Party, Status: "POSTED", At: opStamp(r.Micros), Fee: v.Fee}
	if r.Reversed {
		item.Status = "REVERSED"
	}
	for _, l := range v.Legs {
		if !s.Within(v.Party, l.Leg.LedgerKey) {
			return mv.Item{}, opForbidden()
		}
		item.Legs = append(item.Legs, l.View())
	}
	return item, nil
}
func (f *Facts) ReadMovements(ctx context.Context, s ops.Operator, q ops.Query) (mv.Page, error) {
	if !s.Valid() || !s.Has("CASH_READ") || !s.Has("REGISTRY_READ") || !s.Within(q.Party, "") {
		return mv.Page{}, opForbidden()
	}
	from, until := bookTime(q.From), bookTime(q.Until)
	if !bookFilter(from, until, q.Limit, q.Currency, q.Party) || !slices.Contains([]string{"", "RECEIPT", "DELIVERY", "DEPOSIT", "CAPITAL_IN", "CAPITAL_OUT", "TRANSFER", "TOP_UP", "EXCHANGE"}, q.Kind) {
		return mv.Page{}, opInvalid()
	}
	scope := bookDigest(s, "movements", q.Kind, q.Party, q.Currency, q.From, q.Until)
	cursor := opCursor{Scope: scope}
	if q.Cursor != "" {
		data, e := base64.RawURLEncoding.DecodeString(q.Cursor)
		cursor = opCursor{}
		if e != nil || json.Unmarshal(data, &cursor) != nil || cursor.Scope != scope || cursor.At <= 0 || cursor.Cut <= 0 || opID(cursor.Last, "") == 0 {
			return mv.Page{}, opInvalid()
		}
	}
	size := bookLimit(q.Limit)
	row, e := f.q.MovementPage(ctx, db.MovementPageParams{Entity: s.Entity, Party: q.Party, Kind: q.Kind, Currency: q.Currency, FromUs: from, UntilUs: until, BeforeUs: cursor.At, BeforeID: opID(cursor.Last, ""),
		EntityWide: s.EntityWide(), AllParties: s.AllParties, AllAccounts: s.AllAccounts, Parties: s.Parties, Accounts: s.Accounts, MaxRows: size + 1})
	if e != nil {
		return mv.Page{}, e
	}
	if cursor.Cut != 0 && cursor.Cut != row.Cut {
		return mv.Page{}, opError("VERSION_CONFLICT")
	}
	var items []paymentRow
	if json.Unmarshal(row.Items, &items) != nil || items == nil {
		return mv.Page{}, ErrInvalid
	}
	page := mv.Page{AsOf: opStamp(row.AtUs), Items: []mv.Item{}}
	used := 0
	for i, r := range items {
		item, err := r.project(s)
		if err != nil {
			return mv.Page{}, err
		}
		raw, _ := json.Marshal(item)
		used += len(raw) + 1
		if i == int(size) || used > 52<<10 {
			if i == 0 {
				return mv.Page{}, ErrInvalid
			}
			page.NextCursor = cursor.encode()
			break
		}
		page.Items = append(page.Items, item)
		cursor.At, cursor.Last, cursor.Cut = r.Micros, opNumber(r.Journal), row.Cut
	}
	return page, nil
}
