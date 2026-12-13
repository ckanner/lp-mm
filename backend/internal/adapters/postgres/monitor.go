package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/monitor"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

const monitorLimit = 500

func canMonitor(s ops.Operator) bool {
	return s.Valid() && s.EntityWide() && s.Has("OPS_ALL_PARTIES") && s.Has("OPS_ALL_ACCOUNTS") &&
		s.Has("OPS_CONTEXT") && s.Has("AUDIT_READ") && s.Has("STAFF_READ") &&
		s.Has("CASH_READ") && s.Has("SETTLEMENT_READ") && s.Has("RISK_READ")
}

// ReadMonitor is server-only. Its caller supplies the authenticated operator,
// never request data. Verify current grants again inside the same snapshot.
// Replay a window with overlap to cover in-flight logins. Neither sequence
// assignment nor occurred_at orders transactions by commit time.
func (s *Store) ReadMonitor(ctx context.Context, who ops.Operator, locksSinceUS int64) (monitor.Frame, error) {
	if !canMonitor(who) {
		return monitor.Frame{}, opForbidden()
	}
	var out monitor.Frame
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, s.source, opts, func(tx pgx.Tx) error {
		f := Facts{tx: tx, q: db.New(tx)}
		row, err := f.q.MonitorAccess(ctx, db.MonitorAccessParams{EntityID: who.Entity, Principal: who.Actor, Revision: who.Revision})
		if errors.Is(err, pgx.ErrNoRows) {
			return opForbidden()
		}
		if err != nil {
			return err
		}
		p, err := decodeGrants(row.Profile, who.Entity, who.Actor)
		if err != nil || string(p.Role) != who.Role || !canMonitor(ops.Scope(identity.Session{Profile: p, Revision: who.Revision})) {
			return opForbidden()
		}
		if row.AtUs <= 0 || locksSinceUS < 0 || locksSinceUS > row.AtUs {
			return ErrInvalid
		}
		source, err := f.q.MonitorFacts(ctx, db.MonitorFactsParams{Entity: who.Entity, AtUs: row.AtUs, SinceUs: locksSinceUS, Batch: monitorLimit + 1})
		if err != nil {
			return err
		}
		risk, err := f.readRiskFrame(ctx, who.Entity, true)
		if err != nil {
			return err
		}
		out = monitor.Frame{Entity: monitorKey(who.Entity, "ENTITY", ""), AtUS: row.AtUs, Active: []monitor.Fact{}, Locks: []monitor.Fact{}}
		return projectMonitor(&out, source, risk)
	})
	if err != nil {
		return monitor.Frame{}, err
	}
	return out, nil
}

func monitorKey(entity, code, source string) string {
	sum := sha256.Sum256([]byte("lpmm-monitor-v1\x00" + entity + "\x00" + code + "\x00" + source))
	return hex.EncodeToString(sum[:])
}

type monitorParty struct {
	Party, Used string
	Policy      capacity.Policy
}
type monitorLot struct {
	Party string
	capacity.Lot
}
type monitorDue struct {
	ID               int64
	Receive, Deliver bool
}
type monitorEvent struct {
	ID   int64
	AtUS int64 `json:"at_us"`
}

func completeMonitorList[T any](raw []byte, list *[]T) bool {
	return json.Unmarshal(raw, list) == nil && *list != nil && len(*list) <= monitorLimit
}

func projectMonitor(out *monitor.Frame, row db.MonitorFactsRow, risk ops.Risk) error {
	var parties []monitorParty
	var deposits []monitorLot
	var due []monitorDue
	var locked []int64
	var events []monitorEvent
	if !completeMonitorList(row.Parties, &parties) || !completeMonitorList(row.Lots, &deposits) ||
		!completeMonitorList(row.Overdue, &due) || !completeMonitorList(row.Locked, &locked) || !completeMonitorList(row.History, &events) {
		return ErrInvalid
	}
	add := func(code, source string) {
		out.Active = append(out.Active, monitor.Fact{Code: code, Reference: monitorKey(out.Entity, code, source), AtUS: out.AtUS})
	}
	lots := make(map[string][]capacity.Lot)
	for _, item := range deposits {
		lots[item.Party] = append(lots[item.Party], item.Lot)
	}
	for _, party := range parties {
		state, err := party.Policy.Assess(party.Used, lots[party.Party], time.UnixMicro(out.AtUS))
		if party.Party == "" || (err != nil && !errors.Is(err, capacity.ErrFrozen)) {
			return ErrInvalid
		}
		// Available is also zero for a frozen policy. Compare actual amounts.
		switch {
		case state.Deficit.Sign() > 0:
			add("DOWNGRADE_GAP", party.Party)
		case state.Used.Sign() > 0 && state.Used.Cmp(state.Ceiling.Min(state.Near)) >= 0:
			add("NEAR_LIMIT", party.Party)
		}
	}
	for _, d := range due {
		if d.ID <= 0 || (!d.Receive && !d.Deliver) {
			return ErrInvalid
		}
		if d.Receive {
			add("LATE_RECEIVE", opNumber(d.ID))
		}
		if d.Deliver {
			add("LATE_DELIVER", opNumber(d.ID))
		}
	}
	for _, id := range locked {
		if id <= 0 {
			return ErrInvalid // No corresponding immutable lock event.
		}
		add("LOGIN_LOCK", opNumber(id))
	}
	for _, e := range events {
		if e.ID <= 0 || e.AtUS <= 0 || e.AtUS > out.AtUS {
			return ErrInvalid
		}
		out.Locks = append(out.Locks, monitor.Fact{Code: "LOGIN_LOCK", Reference: monitorKey(out.Entity, "LOGIN_LOCK", opNumber(e.ID)), AtUS: e.AtUS})
	}
	if risk.Halted {
		add("HALTED", opNumber(row.Control))
	}
	for _, a := range risk.Alerts {
		switch a.ID {
		case "USD-NET", "USD-RULES":
			return ErrInvalid
		case "USD-LONG", "USD-SHORT":
			add("USD_LIMIT", a.ID)
		}
	}
	return nil
}
