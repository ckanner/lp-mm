package postgres

import (
	"context"
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// An account-level filter cannot turn a firm-wide financial report into
// an authorized partial view. Recheck the same scope on every receipt read.
func financeScope(s ops.Operator) bool {
	return s.Valid() && s.Has("OPS_CONTEXT") && s.EntityWide()
}
func (f *Facts) financePage(ctx context.Context, s ops.Operator, q ops.Query) (any, error) {
	if !financeScope(s) {
		return nil, opForbidden()
	}
	switch q.Resource {
	case "journal":
		return f.readJournal(ctx, s, q.ID, q.Cursor)
	case "journals":
		return f.ReadJournals(ctx, s, books.JournalQuery{Kind: q.Kind, From: q.From, Until: q.Until, Currency: q.Currency, LedgerKey: q.LedgerKey, Party: q.Party, ReferenceType: q.ReferenceType, Reference: q.Reference, Cursor: q.Cursor, Limit: q.Limit})
	case "balances":
		return f.ReadBalances(ctx, s, books.BalanceQuery{Tab: q.Tab, Category: q.BookCategory, Currency: q.Currency, Party: q.Party, Venue: q.Venue, From: q.From, Until: q.Until, Cursor: q.Cursor, Limit: q.Limit})
	default:
		return f.ReadReconBoard(ctx, s, reconboard.Query{Batch: q.ID, View: q.View, Layer: q.Layer, Asset: q.Asset, Cursor: q.Cursor, Limit: q.Limit})
	}
}

func (f *Facts) writeFinance(ctx context.Context, s ops.Operator, x ops.Command) (any, error) {
	if !financeScope(s) {
		return nil, opForbidden()
	}
	if export, ok := x.(ops.BalanceExport); ok {
		return f.exportReceipt(ctx, s, export)
	}
	p, e := reconboard.Prepare(s.Entity, x)
	if e != nil {
		return nil, opInvalid()
	}
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: p, apply: func(ctx context.Context) (opResult, error) {
		v, err := f.ApplyReconBoard(ctx, s, p)
		if err != nil {
			return opResult{}, err
		}
		a := ops.Audit{Section: v.Section, Kind: p.Action(), ResourceID: v.ResourceID, Currency: v.Currency, Version: v.Version, OldValue: v.OldValue, NewValue: v.NewValue}
		return opResult{Receipt: ops.Receipt{Audit: &a}, party: v.Party, account: v.AccountKey, global: v.Global}, nil
	}})
}

type exportIntent struct {
	ops.BalanceExport
	digest string
}

func (p exportIntent) Action() string      { return "BALANCE_EXPORT" }
func (p exportIntent) ReadGrant() string   { return "BALANCE_READ" }
func (p exportIntent) Reason() string      { return "导出已核对的余额快照" }
func (p exportIntent) Fingerprint() string { return p.digest }

const maxBookFile = 8 << 20

// Delivery is one-shot. A concurrent retry or a later receipt lookup cannot
// retrieve the file. A rollback discards both the file and its audit.
func (f *Facts) exportReceipt(ctx context.Context, s ops.Operator, x ops.BalanceExport) (ops.ExportReceipt, error) {
	q := books.BalanceQuery{Tab: x.Tab, Category: x.Category, Currency: x.Currency, Party: x.Party, Venue: x.Venue, From: x.From, Until: x.Until, Snapshot: x.Snapshot}
	p := exportIntent{x, bookDigest(s, q)}
	var payload *ops.Download
	r, e := f.WriteOperations(ctx, s, preparedCommand{protectedIntent: p, apply: func(ctx context.Context) (opResult, error) {
		file, err := f.ExportBalances(ctx, s, q)
		if err != nil {
			return opResult{}, err
		}
		if len(file.Data) > maxBookFile {
			return opResult{}, opError("EXPORT_TOO_LARGE")
		}
		filters, _ := json.Marshal(q)
		err = f.q.RecordBookExport(ctx, db.RecordBookExportParams{Entity: s.Entity, Intent: p.CommandID(), Filters: filters, RowCount: int64(file.Rows), FileDigest: file.SHA256})
		if err != nil {
			return opResult{}, err
		}
		payload = &ops.Download{Filename: file.Filename, ContentType: file.ContentType, SHA256: file.SHA256, Rows: file.Rows, Data: file.Data}
		a := ops.Audit{Section: "balances", Kind: p.Action(), ResourceID: x.Tab, Version: "1", OldValue: p.digest, NewValue: file.SHA256}
		return opResult{Receipt: ops.Receipt{Audit: &a}, global: true}, nil
	}})
	if e != nil {
		return ops.ExportReceipt{}, e
	}
	return ops.ExportReceipt{Receipt: r, Download: payload}, nil
}
