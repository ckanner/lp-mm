package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// ReceiveBroker advances the inbound cursor only with its durable receipt,
// fill, position, per-currency journal and follow-up task. A high Logon
// authorizes a bounded resend REQUEST, never a replay of NewOrderSingle.
func (s *Store) ReceiveBroker(ctx context.Context, e broker.Inbound) (broker.Outbound, error) {
	if !e.Valid() {
		return broker.Outbound{}, ErrInvalid
	}
	var out broker.Outbound
	var conflict bool
	err := s.WithinFacts(ctx, func(f *Facts) error {
		if e.Kind == broker.Exec {
			if _, err := f.lockPosition(ctx, risk.Key{Entity: e.Entity, Instrument: e.Pair}, true); err != nil {
				return err
			}
		}
		h, err := f.lockBroker(ctx, e.Session)
		if err != nil {
			return err
		}
		input := db.RecordBrokerInputParams{HeadID: h.ID, Generation: e.Generation, Kind: e.Kind, Seq: e.Sequence, NextIn: h.NextIn, LogonSeq: h.LogonSeq,
			SentUs: e.SentAt.UnixMicro(), OriginalUs: optionalMicros(e.Original), Proof: []byte{}, Filled: "0", Outcome: "LOGON"}
		if e.Kind == broker.Admin {
			if h.LogonSeq != 0 || e.Sequence < h.NextIn {
				return venue.ErrConflict
			}
			input.LogonSeq = e.Sequence
			if e.Sequence == h.NextIn {
				input.NextIn++
			} else {
				out, err = f.brokerOutput(ctx, h.ID, 0, broker.Outbound{Session: e.Session, Kind: broker.Resend, First: h.NextIn, Last: e.Sequence - 1})
				if err != nil {
					return err
				}
			}
		} else {
			if h.LogonSeq == 0 || e.Sequence > h.NextIn || e.Sequence == h.LogonSeq || e.Original.IsZero() && (h.NextIn < h.LogonSeq || e.Sequence < h.NextIn) {
				return venue.ErrConflict
			}
			if err = f.resolveBroker(ctx, h, e, &input); err != nil {
				return err
			}
			conflict = input.Outcome == "CONFLICT"
			if e.Sequence == h.NextIn {
				input.NextIn, err = f.q.BrokerSkipLogons(ctx, db.BrokerSkipLogonsParams{HeadID: h.ID, NextIn: h.NextIn + 1})
				if err != nil {
					return err
				}
			}
		}
		_, err = f.q.RecordBrokerInput(ctx, input)
		return err
	})
	if err != nil {
		return broker.Outbound{}, err
	}
	if conflict {
		return broker.Outbound{}, venue.ErrConflict
	}
	return out, nil
}

func (f *Facts) resolveBroker(ctx context.Context, h db.LockBrokerRow, e broker.Inbound, input *db.RecordBrokerInputParams) error {
	x := e.Report
	input.ExecutionKey, input.Proof, input.RemoteID, input.EventType = x.Key(), x.Digest(), x.OrderID, x.Type
	input.State, input.Filled, input.Reason, input.Outcome = string(x.State), x.Filled.String(), x.Reason, "CONFLICT"
	id, p, queried, err := f.brokerOrder(ctx, e.Account, h.ID, x.Order.Key.ClientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	input.OrderID = id
	prev, err := f.q.BrokerPrevious(ctx, db.BrokerPreviousParams{HeadID: h.ID, Seq: e.Sequence, Proof: input.Proof, OriginalUs: input.OriginalUs, ExecutionKey: input.ExecutionKey})
	if err != nil {
		return err
	}
	if prev.Conflict || e.Sequence < h.NextIn && !prev.SeqMatch {
		return nil
	}
	if prev.SeqMatch || prev.Same {
		input.Outcome = "DUPLICATE"
		return nil
	}
	fill, ok := x.Resolve(p)
	if !ok || h.Review || x.Type == "I" && !queried {
		return nil
	}
	if x.Type == "I" {
		input.Outcome = "STATUS"
		return nil
	}
	input.Outcome = "APPLIED"
	if x.State == venue.Accepted {
		return nil
	}
	if x.Type == "F" {
		// The venue trading account maps to the broker position subledger.
		// Only the separately verified margin account can cover a new claim.
		plan := hedge.Plan{Intent: hedge.Intent{Key: risk.Key{Entity: e.Entity, Instrument: e.Pair}}, Order: x.Order,
			Inventory: e.Position, Trading: e.Trading, Expense: e.Expense}
		if err = f.bookVenueFill(ctx, plan, id, "fix-replay", "broker", fill); err != nil {
			return err
		}
	}
	_, err = changed(f.q.ConfirmVenueOrder(ctx, db.ConfirmVenueOrderParams{
		EntityID: e.Entity, OrderID: id, ExternalID: x.OrderID, NextState: string(x.State), Total: x.Filled.String()}))
	if err != nil {
		return err
	}
	if x.State == venue.Rejected || x.State == venue.Canceled {
		base, _, _ := strings.Cut(e.Pair, "/")
		if err = f.q.RecomputeResidual(ctx, db.RecomputeResidualParams{EntityID: e.Entity, Asset: base, OrderID: id}); err != nil {
			return err
		}
		_, err = f.q.WakeHedgePosition(ctx, db.WakeHedgePositionParams{EntityID: e.Entity, Instrument: e.Pair})
	}
	return err
}
