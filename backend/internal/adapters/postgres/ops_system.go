package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reportpage"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (f *Facts) readSystem(ctx context.Context, s ops.Operator, q ops.Query, c opCursor, limit int32) (any, error) {
	if !s.Has("OPS_CONTEXT") || q.Resource == "health" && !s.Has("HEALTH_READ") ||
		q.Resource == "staff" && (!s.Has("STAFF_READ") || !s.EntityWide()) ||
		q.Resource == "audit-log" && (!s.Has("AUDIT_READ") || !s.EntityWide() || q.Scope == "trading" && !s.Has("RISK_READ")) {
		return nil, opForbidden()
	}
	scope, err := f.q.OpsContext(ctx, s.Entity)
	if err != nil {
		return nil, err
	}
	if _, err = time.LoadLocation(scope.BusinessZone); err != nil || scope.BusinessZone == "" || scope.BusinessZone == "Local" || scope.Revision <= 0 || scope.NowUs <= 0 {
		return nil, ErrInvalid
	}
	if c.Last == "" {
		c.Cut = scope.NowUs
	} else if c.Cut <= 0 || c.Cut > scope.NowUs || c.At > c.Cut {
		return nil, opInvalid()
	}
	switch q.Resource {
	case "context":
		return ops.DeskContext{Entity: s.Entity, Zone: scope.BusinessZone, Revision: opNumber(scope.Revision), AsOf: opStamp(scope.NowUs)}, nil
	case "health":
		at, detail := time.UnixMicro(scope.NowUs), s.Has("HEALTH_DETAIL")
		look, err := f.q.OpsKycHealth(ctx, s.Entity)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		page := f.signals.Snapshot(s.Entity, at, opNumber(scope.NowUs), detail)
		return page.Kyc(at, ops.ChannelCheck{Status: look.Status, Code: look.ErrorCode, At: moment(look.CheckedAt), Success: moment(look.LastSuccessAt), Hidden: look.Hidden, Lost: look.Lost}, detail), nil
	case "staff":
		return f.staffList(ctx, s, c, limit)
	default:
		return f.logPage(ctx, s, q, c, limit)
	}
}

type staffInfo struct {
	Principal       string
	Revision        int64
	Enabled, Locked bool
	Profile         json.RawMessage
	Stamp           int64
}

func (f *Facts) staffList(ctx context.Context, s ops.Operator, c opCursor, limit int32) (ops.StaffPage, error) {
	rows, e := f.q.OpsStaff(ctx, db.OpsStaffParams{Entity: s.Entity, Cut: c.Cut, BeforeUs: c.At, BeforeID: c.Last, MaxRows: limit + 1})
	if e != nil {
		return ops.StaffPage{}, e
	}
	var records []staffInfo
	if json.Unmarshal(rows, &records) != nil || records == nil {
		return ops.StaffPage{}, ErrInvalid
	}
	page := ops.StaffPage{AsOf: opStamp(c.Cut), Items: []ops.StaffMember{}}
	for i, row := range records {
		if i == int(limit) {
			page.NextCursor = c.encode()
			break
		}
		p, e := decodeGrants(row.Profile, s.Entity, row.Principal)
		if e != nil || customerRole(p.Role) || row.Revision <= 0 || row.Stamp <= 0 {
			return ops.StaffPage{}, ErrInvalid
		}
		page.Items = append(page.Items, ops.StaffMember{Principal: p.Principal, Role: string(p.Role), Version: opNumber(row.Revision), Enabled: row.Enabled, Locked: row.Locked, TradingLead: p.TradingLead, Editable: s.ManagesStaff(p)})
		c.Last, c.At = p.Principal, row.Stamp
	}
	return page, nil
}

func (f *Facts) changeStaff(ctx context.Context, r id.Request, s ops.Operator, c ops.StaffChange) (ops.Audit, error) {
	role := id.Role(c.Role)
	version := opID(c.ExpectedVersion, "")
	if !id.ValidID(c.Principal) || version == 0 || role != id.Trader && role != id.Operator && role != id.OpsReader {
		return ops.Audit{}, opInvalid()
	}
	if c.Principal == s.Actor {
		return ops.Audit{}, opForbidden()
	}
	row, e := f.q.LockOpsStaff(ctx, db.LockOpsStaffParams{EntityID: s.Entity, Principal: c.Principal})
	if e != nil {
		return ops.Audit{}, e
	}
	p, e := decodeGrants(row.Profile, s.Entity, c.Principal)
	if e != nil || !s.ManagesStaff(p) || p.Surface() != (id.Profile{Role: role}).Surface() {
		return ops.Audit{}, opForbidden()
	}
	if row.Revision != version {
		return ops.Audit{}, opVersion(row.Revision)
	}
	if c.Unlock && !row.Locked || !c.Unlock && p.Role == role && row.Enabled == c.Enabled {
		return ops.Audit{}, opInvalid()
	}
	old := customerStatus(p.Role, row.Enabled, row.Locked)
	if p.Role != role {
		p.Grants = nil
		p.Role = role
	}
	saved, e := f.PutIdentity(ctx, r, s.Actor, IdentityChange{Profile: p, Expected: version, Enabled: c.Enabled, Unlock: c.Unlock})
	if e != nil {
		return ops.Audit{}, e
	}
	return ops.Audit{Section: "users", ResourceID: p.Principal, Version: opNumber(saved.ID), Kind: "STAFF_ADMIN", OldValue: old, NewValue: customerStatus(role, c.Enabled, row.Locked && !c.Unlock)}, nil
}

type auditEvent struct {
	Trade                                         *ops.TradeAudit
	Mark                                          string
	Stamp                                         int64
	RowID                                         string `json:"row_id"`
	OperationID                                   string `json:"operation_id"`
	Actor, Address, Section, Kind, Result, Reason string
	ResourceID                                    string `json:"resource_id"`
	OldValue                                      string `json:"old_value"`
	NewValue                                      string `json:"new_value"`
}

func auditBoundary(raw string, empty int64) int64 {
	if raw == "" {
		return empty
	}
	stamp, e := time.Parse(time.RFC3339Nano, raw)
	if e != nil || opTime(stamp) != raw {
		return -1
	}
	return stamp.UnixMicro()
}

// A historical ledger key can be 128 bytes before adding its currency.
var auditRef = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}|[A-Za-z0-9][A-Za-z0-9_./:-]{0,127}:[A-Z][A-Z0-9]{1,11}|[A-Z][A-Z_]{0,39}:[A-Z][A-Z0-9_]{0,31}(?:/[A-Z][A-Z0-9_]{0,31}){0,2})$`)

func (f *Facts) logPage(ctx context.Context, s ops.Operator, q ops.Query, c opCursor, limit int32) (ops.AuditLog, error) {
	start, end := auditBoundary(q.From, 0), auditBoundary(q.Until, math.MaxInt64)
	if start < 0 || end <= start {
		return ops.AuditLog{}, opInvalid()
	}
	var rows []byte
	var e error
	if q.Scope == "trading" {
		if !validTradeFilter(q) {
			return ops.AuditLog{}, opInvalid()
		}
		rows, e = f.q.OpsTradeAuditEvents(ctx, db.OpsTradeAuditEventsParams{
			Entity: s.Entity, Actor: q.Actor, Kind: q.Action, Resource: q.ResourceID, Party: q.ID, SinceUs: start, UntilUs: end,
			Cut: c.Cut, BeforeUs: c.At, BeforeID: c.Last, MaxRows: limit + 1,
		})
	} else {
		if q.ID != "" || q.Scope != "operations" && q.Scope != "configuration" || q.Actor != "" && !id.ValidID(q.Actor) ||
			q.Action != "" && !id.ValidID(q.Action) || q.ResourceID != "" && !auditRef.MatchString(q.ResourceID) {
			return ops.AuditLog{}, opInvalid()
		}
		rows, e = f.q.OpsAuditEvents(ctx, db.OpsAuditEventsParams{Entity: s.Entity, Scope: q.Scope, Actor: q.Actor, Kind: q.Action, Resource: q.ResourceID, SinceUs: start, UntilUs: end, Cut: c.Cut, BeforeUs: c.At, BeforeID: c.Last, MaxRows: limit + 1})
	}
	if e != nil {
		return ops.AuditLog{}, e
	}
	var records []auditEvent
	if json.Unmarshal(rows, &records) != nil || records == nil {
		return ops.AuditLog{}, ErrInvalid
	}
	// Recheck the cut in the same statement that produced this page. A
	// continuation was only offered when at least one further row existed.
	if c.Last != "" && (len(records) == 0 || c.Mark != records[0].Mark) {
		return ops.AuditLog{}, opError("VERSION_CONFLICT")
	}
	page := ops.AuditLog{AsOf: opStamp(c.Cut), Items: []ops.LogEntry{}}
	for _, x := range records[:min(len(records), int(limit))] {
		if x.Mark == "" || x.Address == "" || x.Section == "" || x.Kind == "" || x.Result == "" || x.Stamp <= 0 || !id.ValidID(x.RowID) || !x.validTrade(s.Entity, q) {
			return ops.AuditLog{}, ErrInvalid
		}
		page.Items = append(page.Items, ops.LogEntry{Trade: x.Trade, OperationID: x.OperationID, Actor: x.Actor, Address: x.Address, Section: x.Section, Kind: x.Kind, ResourceID: x.ResourceID,
			OldValue: x.publicValue(x.OldValue), NewValue: x.publicValue(x.NewValue), At: opStamp(x.Stamp), Result: x.Result, Reason: x.publicReason()})
	}
	n, ok := reportpage.Fit(page.Items)
	if !ok {
		return ops.AuditLog{}, opError("REPORT_TOO_LARGE")
	}
	page.Items = page.Items[:n]
	if n < len(records) {
		last := records[n-1]
		c.Last, c.At, c.Mark = last.RowID, last.Stamp, last.Mark
		page.NextCursor = c.encode()
	}
	return page, nil
}
