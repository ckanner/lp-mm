package postgres

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (f *Facts) BankBindings(ctx context.Context, s ops.Operator, currency string) ([]registry.Account, error) {
	if !s.Valid() || !s.Has("REGISTRY_READ") {
		return nil, opForbidden()
	}
	rows, e := f.q.RegistryBankBindings(ctx, db.RegistryBankBindingsParams{Entity: s.Entity, Currency: currency, AllAccounts: s.AllAccounts, Accounts: s.Accounts})
	if e != nil {
		return nil, e
	}
	return registryItems(rows, (*registry.Account).Redact)
}

func registryItems[T any](rows [][]byte, redact func(*T)) ([]T, error) {
	items := make([]T, len(rows))
	for i, b := range rows {
		if e := json.Unmarshal(b, &items[i]); e != nil {
			return nil, ErrInvalid
		}
		redact(&items[i])
	}
	return items, nil
}

func (f *Facts) ReadRegistry(ctx context.Context, s ops.Operator, q registry.Query) (registry.Page, error) {
	var page registry.Page
	grant := "REGISTRY_READ"
	if q.Resource == "recipients" {
		grant = "BENEFICIARY_READ"
	}
	if !s.Valid() || !s.Has(grant) || !s.Within(q.Party, "") || q.OwnerKind == "OWN" && !s.EntityWide() {
		return page, opForbidden()
	}
	if !q.Valid() {
		return page, opInvalid()
	}
	cursor, size, e := pageFor(s, ops.Query{Resource: q.Resource, Section: q.Scope(), Cursor: q.Cursor, Limit: q.Limit})
	if e != nil {
		return page, e
	}
	last := int64(math.MaxInt64)
	if cursor.Last != "" {
		last = opID(cursor.Last, "")
		if last == 0 {
			return page, opInvalid()
		}
	}
	r, e := f.q.FetchRegistryPage(ctx, db.FetchRegistryPageParams{Entity: s.Entity, Resource: q.Resource, ID: q.ID, Kind: q.Kind, Status: q.Status, Search: q.Search,
		OwnerKind: q.OwnerKind, Party: q.Party, Currency: q.Currency, Channel: q.Channel, GlobalAccess: s.EntityWide(),
		AllParties: s.AllParties, Parties: s.Parties, AllAccounts: s.AllAccounts, Accounts: s.Accounts,
		AtUs: cursor.At, LastID: last, PageSize: size + 1})
	if e != nil {
		return page, e
	}
	var rows []struct {
		ID, At int64
		Item   json.RawMessage
	}
	if json.Unmarshal(r.Items, &rows) != nil {
		return page, ErrInvalid
	}
	// Keep space for the page envelope and cursor below the browser's
	// 64 KiB response ceiling. JSONB text may expand when HTML-escaped.
	remaining := 60 << 10
	for i, row := range rows[:min(len(rows), int(size))] {
		wire, _ := json.Marshal(row.Item)
		remaining -= len(wire) + 1
		if remaining < 0 {
			if i == 0 {
				return page, ErrInvalid
			}
			size = int32(i)
			break
		}
	}
	if len(rows) > int(size) {
		rows = rows[:size]
		cursor.Last, cursor.At = opNumber(rows[size-1].ID), rows[size-1].At
		page.NextCursor = cursor.encode()
	}
	items := make([][]byte, len(rows))
	for i, v := range rows {
		items[i] = v.Item
	}
	page.Entity, page.AsOf = s.Entity, opStamp(r.Captured)
	switch q.Resource {
	case "dictionaries":
		page.Items, e = registryItems(items, (*registry.Dictionary).Redact)
	case "externals":
		var accounts []registry.External
		accounts, e = registryItems(items, (*registry.External).Redact)
		// An older display name may have matched only a hidden fragment.
		// Keep the cursor over the underlying rows, even on an empty page.
		term := strings.ToLower(q.Search)
		page.Items = slices.DeleteFunc(accounts, func(x registry.External) bool {
			return x.Name == registry.HiddenName && !strings.Contains(strings.ToLower(x.ID), term) && !strings.Contains(x.Name, term)
		})
	case "accounts":
		page.Items, e = registryItems(items, (*registry.Account).Redact)
	case "recipients":
		page.Items, e = registryItems(items, (*registry.Recipient).Redact)
	}
	return page, e
}
