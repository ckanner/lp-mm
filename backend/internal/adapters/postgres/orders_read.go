package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func decodeReceipt(data []byte) (orders.Receipt, error) {
	var r orders.Receipt
	if json.Unmarshal(data, &r) != nil || !orders.ValidID(r.OrderID) || !orders.ValidID(r.FillID) || !orders.ValidID(r.ClientOrderID) || r.Revision < 2 || r.FilledAt.IsZero() || r.RemainingLevels == nil {
		return orders.Receipt{}, ErrInvalid
	}
	return r, nil
}
func (f *Facts) receipt(ctx context.Context, s orders.Scope, ref string, client bool) (orders.Receipt, error) {
	data, err := f.q.FindReceipt(ctx, db.FindReceiptParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject, ByClient: client, Reference: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return orders.Receipt{}, orders.ErrMissing
	}
	if err != nil {
		return orders.Receipt{}, err
	}
	return decodeReceipt(data)
}
func (f *Facts) LookupOrder(ctx context.Context, s orders.Scope, clientOrderID string) (orders.Receipt, error) {
	if !s.Valid() || !s.CanRead {
		return orders.Receipt{}, orders.ErrForbidden
	}
	return f.receipt(ctx, s, clientOrderID, true)
}
func (f *Facts) GetOrder(ctx context.Context, s orders.Scope, orderID string) (orders.Receipt, error) {
	if !s.Valid() || !s.CanRead {
		return orders.Receipt{}, orders.ErrForbidden
	}
	return f.receipt(ctx, s, orderID, false)
}
func (f *Facts) Confirmation(ctx context.Context, s orders.Scope, orderID string) (orders.Receipt, error) {
	if !s.CanExport {
		return orders.Receipt{}, orders.ErrForbidden
	}
	r, err := f.GetOrder(ctx, s, orderID)
	if err != nil {
		return orders.Receipt{}, err
	}
	if err = f.auditOrder(ctx, s, r.OrderID, "CONFIRMATION"); err != nil {
		return orders.Receipt{}, err
	}
	return r, nil
}

type orderCursor struct {
	Scope      string
	Micros, ID int64
}

func pageParams(s orders.Scope, filter orders.Filter) (db.ListReceiptsParams, orderCursor, error) {
	since, until := optionalMicros(filter.From), optionalMicros(filter.Until)
	if until == 0 {
		until = math.MaxInt64
	}
	key := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: filter.Pair}
	if filter.Limit < 1 || filter.Limit > 200 || len(filter.Cursor) > 384 || since < 0 || until <= since || filter.Pair != "" && !key.Valid() {
		return db.ListReceiptsParams{}, orderCursor{}, orders.ErrInvalid
	}
	binding := cashReference("page", s.Entity, s.Institution, s.Subject, filter.Pair, strconv.FormatInt(since, 10), strconv.FormatInt(until, 10))
	c := orderCursor{binding, until, math.MaxInt64}
	if filter.Cursor != "" {
		c = orderCursor{}
		data, e := base64.RawURLEncoding.DecodeString(filter.Cursor)
		if e != nil || json.Unmarshal(data, &c) != nil || c.Scope != binding || c.Micros < since || c.Micros >= until || c.ID <= 0 {
			return db.ListReceiptsParams{}, orderCursor{}, orders.ErrInvalid
		}
	}
	return db.ListReceiptsParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject, Symbol: filter.Pair, SinceUs: since, UntilUs: until, BeforeUs: c.Micros, BeforeID: c.ID, MaxRows: filter.Limit + 1}, c, nil
}

func (f *Facts) ListOrders(ctx context.Context, s orders.Scope, filter orders.Filter) (orders.Page, error) {
	if !s.Valid() || !s.CanRead {
		return orders.Page{}, orders.ErrForbidden
	}
	args, c, err := pageParams(s, filter)
	if err != nil {
		return orders.Page{}, err
	}
	rows, err := f.q.ListReceipts(ctx, args)
	if err != nil {
		return orders.Page{}, err
	}
	out := orders.Page{Items: []orders.Receipt{}}
	for i, row := range rows {
		if i == int(filter.Limit) {
			data, _ := json.Marshal(c)
			out.Next = base64.RawURLEncoding.EncodeToString(data)
			break
		}
		r, err := decodeReceipt(row.Receipt)
		if err != nil {
			return orders.Page{}, err
		}
		out.Items = append(out.Items, r)
		c.Micros, c.ID = row.FilledUs, row.IntentID
	}
	return out, nil
}
