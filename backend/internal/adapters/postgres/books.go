package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reportpage"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func bookTime(raw string) int64 {
	if raw == "" {
		return 0
	}
	at, err := time.Parse("2006-01-02T15:04:05.000Z", raw)
	if err != nil || at.UnixMicro() <= 0 || opTime(at) != raw {
		return -1
	}
	return at.UnixMicro()
}
func bookScope(s ops.Operator, grant string) bool { return s.Valid() && s.EntityWide() && s.Has(grant) }
func bookFilter(from, until int64, limit int32, currency, party string) bool {
	return from >= 0 && until >= 0 && (until == 0 || from < until) && limit >= 0 && limit <= 200 &&
		(currency == "" || books.ValidCurrency(currency)) && (party == "" || catalog.ValidSubject(party))
}
func bookLimit(n int32) int32 {
	if n == 0 {
		return 50
	}
	return n
}

// Bind pagination to subject, authorization revision, filters and the entire
// selected view. Tokens are drift checks, never grants or database inputs.
func bookDigest(s ops.Operator, values ...any) string {
	b, _ := json.Marshal([]any{s.Entity, s.Actor, s.Role, s.Revision, values})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func bookNumber(raw string) int64 {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || raw != opNumber(n) {
		return 0
	}
	return n
}
func bookJournalID(id string) (int64, bool) {
	if strings.HasPrefix(id, "J-CASH-") {
		return opID(id, "J-CASH-"), true
	}
	return opID(id, "J-"), false
}
func bookArgs(s ops.Operator, q books.JournalQuery, id string) (db.BookJournalsParams, bool) {
	p := db.BookJournalsParams{Org: s.Entity, Kind: q.Kind, Account: q.LedgerKey, Currency: q.Currency, Party: q.Party,
		FromUs: bookTime(q.From), UntilUs: bookTime(q.Until), Ref: q.Reference, RefType: q.ReferenceType, MaxRows: bookLimit(q.Limit) + 1}
	if id != "" {
		p.Journal, p.CashOnly = bookJournalID(id)
		p.MaxRows = 1
		if q.Cursor != "" {
			parts := bookLinkToken.FindStringSubmatch(q.Cursor)
			if parts == nil {
				return p, false
			}
			p.LinkOffset = bookNumber(parts[1])
			if p.LinkOffset > math.MaxInt32 || p.LinkOffset%bookLinkLimit != 0 {
				return p, false
			}
		}
		return p, p.Journal > 0
	}
	if !bookFilter(p.FromUs, p.UntilUs, q.Limit, q.Currency, q.Party) || q.Kind != "" && !books.ValidKind(q.Kind) ||
		q.LedgerKey != "" && !books.ValidLedger(q.LedgerKey) || len(q.Cursor) > 256 {
		return p, false
	}
	switch q.ReferenceType {
	case "":
		return p, q.Reference == ""
	case "JOURNAL":
		p.Root, p.CashOnly = bookJournalID(q.Reference)
		return p, p.Root > 0
	case "ORDER":
		return p, opID(q.Reference, "O") > 0
	case "HEDGE":
		return p, opID(q.Reference, "H-") > 0
	case "CLIENT_ORDER":
		return p, q.Party != "" && orders.ValidID(q.Reference)
	case "OPERATION":
		return p, orders.ValidID(q.Reference)
	}
	return p, false
}

type bookBatch struct {
	AtUS, Watermark int64
	Zone            string
	Items           []books.Posting
}

// The list uses a time/key cursor. A detail continuation can change only
// the link offset within this journal, never the journal's posting lines.
const bookLinkLimit = 50

var bookLinkToken = regexp.MustCompile(`^L\.([1-9][0-9]{0,9})\.[a-f0-9]{64}$`)

func (b bookBatch) linkCursor(s ops.Operator, j books.Journal, total, offset int64) string {
	return "L." + opNumber(offset) + "." + bookDigest(s, "journal-links-v1", j.ID, j.Version,
		j.Reversible, j.BlockedReason, b.Zone, b.Watermark, total, offset)
}

func (b bookBatch) pageLinks(s ops.Operator, j *books.Journal, total, offset int64, token string) error {
	if offset > 0 && (offset >= total || token != b.linkCursor(s, *j, total, offset)) {
		return opError("VERSION_CONFLICT")
	}
	if total < 0 || total > math.MaxInt32 || int64(len(j.Links)) != min(total-offset, bookLinkLimit) {
		return ErrInvalid
	}
	if total > bookLinkLimit {
		j.LinkCount = int(total)
		if offset+bookLinkLimit < total {
			j.NextLinkCursor = b.linkCursor(s, *j, total, offset+bookLinkLimit)
		}
	}
	return nil
}

func (b bookBatch) cursor(s ops.Operator, q books.JournalQuery, at, before, id int64) string {
	q.Cursor = ""
	// FX links widen party-filtered pages without changing the journal watermark.
	// Reject pre-upgrade cursors so the caller cannot skip newly visible entries.
	return strings.Join([]string{opNumber(at), opNumber(before), opNumber(id), bookDigest(s, "journals-fx-v2", q, b.Zone, b.Watermark, at, before, id)}, ".")
}
func (f *Facts) ReadJournals(ctx context.Context, s ops.Operator, q books.JournalQuery) (books.JournalPage, error) {
	return f.readBookJournals(ctx, s, q, "")
}
func (f *Facts) ReadJournal(ctx context.Context, s ops.Operator, id string) (books.Journal, error) {
	return f.readJournal(ctx, s, id, "")
}
func (f *Facts) readJournal(ctx context.Context, s ops.Operator, id, cursor string) (books.Journal, error) {
	if id == "" {
		return books.Journal{}, opInvalid()
	}
	page, err := f.readBookJournals(ctx, s, books.JournalQuery{Cursor: cursor}, id)
	if err != nil {
		return books.Journal{}, err
	}
	if len(page.Items) == 0 {
		return books.Journal{}, opMissing()
	}
	return page.Items[0], nil
}
func (f *Facts) readBookJournals(ctx context.Context, s ops.Operator, q books.JournalQuery, id string) (books.JournalPage, error) {
	var empty books.JournalPage
	if !bookScope(s, "JOURNAL_READ") {
		return empty, opForbidden()
	}
	p, ok := bookArgs(s, q, id)
	if !ok {
		return empty, opInvalid()
	}
	var stamp int64
	if id == "" && q.Cursor != "" {
		parts := strings.Split(q.Cursor, ".")
		if len(parts) != 4 {
			return empty, opInvalid()
		}
		stamp, p.BeforeUs, p.BeforeID = bookNumber(parts[0]), bookNumber(parts[1]), bookNumber(parts[2])
		if stamp == 0 || p.BeforeUs == 0 || p.BeforeUs > 253402300799999999 || p.BeforeID == 0 {
			return empty, opInvalid()
		}
	}
	raw, err := f.q.BookJournals(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, opMissing()
	}
	if err != nil {
		return empty, err
	}
	var b bookBatch
	if json.Unmarshal(raw, &b) != nil || b.AtUS <= 0 || b.Watermark < 0 || b.Zone == "" || b.Zone == "Local" || b.Items == nil {
		return empty, ErrInvalid
	}
	if _, err = time.LoadLocation(b.Zone); err != nil {
		return empty, ErrInvalid
	}
	if id != "" || q.Cursor == "" {
		stamp = b.AtUS
	} else if q.Cursor != b.cursor(s, q, stamp, p.BeforeUs, p.BeforeID) || stamp > b.AtUS {
		return empty, opError("VERSION_CONFLICT")
	}
	page := books.JournalPage{Entity: s.Entity, AsOf: opStamp(stamp), Zone: b.Zone, Items: []books.Journal{}}
	for i, x := range b.Items {
		if i == int(bookLimit(q.Limit)) {
			prev := b.Items[i-1]
			page.NextCursor = b.cursor(s, q, stamp, prev.AtUS, prev.ID)
			break
		}
		j, e := x.Project(s.CanWrite("CASH_REVERSE") && s.Has("CASH_READ") && s.Has("REGISTRY_READ"))
		if e != nil {
			return empty, ErrInvalid
		}
		if e = b.pageLinks(s, &j, x.LinkCount, p.LinkOffset, q.Cursor); e != nil {
			return empty, e
		}
		page.Items = append(page.Items, j)
	}
	n, ok := reportpage.Fit(page.Items)
	if !ok {
		return empty, opError("REPORT_TOO_LARGE")
	}
	if n < len(page.Items) {
		prev := b.Items[n-1]
		page.Items = page.Items[:n]
		page.NextCursor = b.cursor(s, q, stamp, prev.AtUS, prev.ID)
	}
	return page, nil
}

func balanceArgs(s ops.Operator, q books.BalanceQuery, export bool) (db.BookBalancesParams, bool) {
	p := db.BookBalancesParams{Org: s.Entity, Tab: q.Tab, Category: q.Category, Currency: q.Currency, Party: q.Party, Venue: q.Venue,
		FromUs: bookTime(q.From), UntilUs: bookTime(q.Until)}
	if !bookFilter(p.FromUs, p.UntilUs, q.Limit, q.Currency, q.Party) || q.Venue != "" && !catalog.ValidSubject(q.Venue) ||
		len(q.Cursor) > 256 || len(q.Snapshot) > 96 || export != (q.Snapshot != "") || export && (q.Cursor != "" || q.Limit != 0) {
		return p, false
	}
	switch q.Tab {
	case "balances":
		return p, q.Party == "" && q.Venue == "" && q.From == "" && q.Until == "" && (q.Category == "" || books.ValidCategory(q.Category))
	case "settlement":
		return p, q.Category == "" && (q.Party == "" || q.Venue == "") && q.From == "" && q.Until == ""
	case "fees":
		return p, q.Category == "" && q.Party == ""
	}
	return p, false
}
func (f *Facts) ReadBalances(ctx context.Context, s ops.Operator, q books.BalanceQuery) (books.BalancePage, error) {
	return f.bookBalances(ctx, s, q, false)
}
func (f *Facts) ExportBalances(ctx context.Context, s ops.Operator, q books.BalanceQuery) (books.Export, error) {
	x, err := f.bookBalances(ctx, s, q, true)
	if err != nil {
		return books.Export{}, err
	}
	return books.CSV(x.Entity, x.AsOf, x.Zone, x.Tab, x.Items), nil
}
func balanceCursor(s ops.Operator, snapshot string, size int32, at int64) string {
	return snapshot + "." + opNumber(at) + "." + bookDigest(s, snapshot, size, at)
}
func (f *Facts) bookBalances(ctx context.Context, s ops.Operator, q books.BalanceQuery, export bool) (books.BalancePage, error) {
	var empty books.BalancePage
	if !bookScope(s, "BALANCE_READ") || export && !s.CanWrite("BALANCE_EXPORT") {
		return empty, opForbidden()
	}
	p, ok := balanceArgs(s, q, export)
	if !ok {
		return empty, opInvalid()
	}
	var start, stamp int64
	token := q.Snapshot
	if q.Cursor != "" {
		parts := strings.Split(q.Cursor, ".")
		if len(parts) != 4 {
			return empty, opInvalid()
		}
		token = parts[0] + "." + parts[1]
		start = bookNumber(parts[2])
		if start == 0 || balanceCursor(s, token, q.Limit, start) != q.Cursor {
			return empty, opInvalid()
		}
	}
	if token != "" {
		raw, digest, _ := strings.Cut(token, ".")
		stamp = bookNumber(raw)
		if stamp == 0 || len(digest) != 64 {
			return empty, opInvalid()
		}
	}
	raw, err := f.q.BookBalances(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, opMissing()
	}
	if err != nil {
		return empty, err
	}
	var view books.View
	if json.Unmarshal(raw, &view) != nil {
		return empty, ErrInvalid
	}
	items, err := view.Project()
	if err != nil {
		return empty, ErrInvalid
	}
	if token == "" {
		stamp = view.AtUS
	}
	snapshot := opNumber(stamp) + "." + bookDigest(s, p, view.Zone, stamp, items)
	if stamp > view.AtUS || token != "" && token != snapshot || start > int64(len(items)) {
		return empty, opError("VERSION_CONFLICT")
	}
	page := books.BalancePage{Entity: s.Entity, AsOf: opStamp(stamp), Zone: view.Zone, Tab: q.Tab, Snapshot: snapshot, Items: items}
	if !export {
		end := min(int64(len(items)), start+int64(bookLimit(q.Limit)))
		n, fit := reportpage.Fit(items[start:end])
		if !fit {
			return empty, opError("REPORT_TOO_LARGE")
		}
		end = start + int64(n)
		page.Items = items[start:end]
		if end < int64(len(items)) {
			page.NextCursor = balanceCursor(s, snapshot, q.Limit, end)
		}
	}
	return page, nil
}
