package postgres

import (
	"errors"
	"io"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func TestIncrementalPosition(t *testing.T) {
	ctx := t.Context()
	x := risk.Fill{Key: riskKey, ID: 2, Quantity: decimalValue(t, "1"), Price: decimalValue(t, "99"), At: sampleTime}
	write := func(f *Facts) error { _, e := f.ApplyExecution(ctx, x); return e }
	setup := func() *riskTx {
		tx := mockRisk(t, riskLock, "AddRiskEvent", "LockDecisionPosition", "SavePositionLeg")
		tx.steps[0].id, tx.steps[3].id = 2, 1
		tx.position = []any{int64(0), "0", "0", "0", "0", false, int64(0), int64(0), int64(0), false,
			"", int64(0), "0", int64(0), int64(0), int64(0), []byte("[]")}
		return tx
	}
	setup().check(t, nil, write)
	for _, i := range []int{2, 3} {
		tx := setup()
		tx.failed(i, io.EOF)
		tx.check(t, io.EOF, write)
	}
	tx := setup()
	tx.failed(3, pgx.ErrNoRows)
	tx.check(t, ErrConflict, write)
	tx = setup()
	tx.steps[3].id++
	tx.check(t, ErrConflict, write)
	tx = setup()
	tx.steps = tx.steps[:3]
	x.Quantity, x.Price = decimalValue(t, "0.000000000000000001"), decimalValue(t, "0.01")
	tx.check(t, risk.ErrInvalid, write)

	// Even on a migrated book the public API must give audit the full lots.
	tx = mockRisk(t, positionRead...)
	tx.steps[0].id = 2
	tx.check(t, nil, func(f *Facts) error { _, err := f.LockPosition(ctx, riskKey); return err })
}

func TestDecisionPositionFields(t *testing.T) {
	r := db.LockDecisionPositionRow{Revision: 2, PNet: "-3", PAverage: "2", POpenCost: "6", PRealized: "-1",
		ConfigRevision: 9, ControlID: 14, Stopped: true, RouteBlocked: true, ExcessUs: 28,
		LotCount: 2, Total: "3", LastOpened: 20, FirstImmediate: 20, FirstDelayed: 35,
		Pending: asJSON([]storedLot{{1, 8, 35, "1"}})}
	p, err := loadDecisionPosition(riskKey, r)
	if err != nil || !p.Valid() || p.Net.String() != "-3" || p.Revision != 2 || p.Realized.String() != "-1" ||
		p.ConfigRevision != 9 || p.ControlID != 14 || !p.Stopped || !p.RouteBlocked || p.ExcessSince.UnixMicro() != 28 {
		t.Fatal(p, err)
	}
	for _, change := range []func(*db.LockDecisionPositionRow){
		func(x *db.LockDecisionPositionRow) { x.Pending = []byte("null") },
		func(x *db.LockDecisionPositionRow) { x.Total = "x" },
		func(x *db.LockDecisionPositionRow) { x.Total = "-3" },
		func(x *db.LockDecisionPositionRow) { x.LastOpened = 0 },
		func(x *db.LockDecisionPositionRow) { x.FirstDelayed = 36 },
		func(x *db.LockDecisionPositionRow) { x.LotCount = 1 },
	} {
		v := r
		change(&v)
		if _, err := loadDecisionPosition(riskKey, v); err == nil {
			t.Fatal("invalid summary accepted")
		}
	}
	r = db.LockDecisionPositionRow{PNet: "0", PAverage: "0", POpenCost: "0", PRealized: "0", Pending: []byte("[]"), Total: "0", FirstImmediate: 1}
	if _, err := loadDecisionPosition(riskKey, r); !errors.Is(err, ErrInvalid) {
		t.Fatal("flat with open lots", err)
	}
}

// A current customer order must use summaries on both locked reads. The
// second read must reflect the committed-to-be open leg, even if no old lots
// survived. A failed or inconsistent read cannot grant a receipt.
func TestOrderDecisionReads(t *testing.T) {
	m := orderFixture(t)
	place := func(f *Facts) error { _, err := f.PlaceOrder(t.Context(), m.scope, m.intent); return err }
	steps := m.steps()
	second := -1
	for i, step := range steps {
		switch step.name {
		case riskLock:
			steps[i] = rowOf(riskLock, int64(2))
		case "SaveRiskLeg":
			steps[i] = rowOf("SavePositionLeg", int64(1))
			second = i + 1
		case "LockRiskPosition":
			if i != second {
				steps[i] = rowOf("LockDecisionPosition", int64(0), "0", "0", "0", "0", false,
					int64(0), int64(0), int64(0), false, "", int64(0), "0", int64(0), int64(0), int64(0), []byte("[]"))
			} else {
				steps[i] = rowOf("LockDecisionPosition", int64(1), "-1", "100.1", "100.1", "0", false,
					int64(0), int64(0), int64(0), false, "", int64(1), "1", orderUS, orderUS, int64(0), []byte("[]"))
			}
		}
	}
	orderRun(t, steps, place, nil)
	orderInterrupt(t, steps, place)
	steps[second].values[12] = "0.9"
	orderRun(t, steps[:second+1], place, ErrInvalid)
}
