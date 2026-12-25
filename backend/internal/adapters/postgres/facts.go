package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// ID is the internal hold or journal ID, scoped to the original legal entity.
// A replay reuses it without writing entries, charging capacity or auditing again.
type Result struct {
	ID     int64
	Replay bool
}

type Hold struct {
	Entity, Institution, Reference, Currency, Amount, Actor string
}

// Entry uses "D" for debit and "C" for credit. Amount must be positive.
type Entry struct {
	Account, Currency, Side, Amount string
}

type Journal struct {
	Entity, Kind, Reference, Purpose, Actor string
	Lines                                   []Entry
}

type Reversal struct {
	Entity, Reference, Actor string
	OriginalID               int64
}

var (
	identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
	kind       = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	currency   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,11}$`)
	decimal    = regexp.MustCompile(`^(0|[1-9][0-9]{0,37})([.][0-9]{1,18})?$`)
)

func validAmount(amount string) bool {
	whole, part, _ := strings.Cut(amount, ".")
	return len(whole)+len(part) <= 38 && decimal.MatchString(amount) && strings.Trim(amount, "0.") != ""
}

func validKeys(entity, reference, actor string) bool {
	return identifier.MatchString(entity) && identifier.MatchString(reference) && identifier.MatchString(actor)
}

// Reserve claims a single business reference per institution. Authorization,
// valuation into the configured currency and policy selection precede this call.
func (f *Facts) Reserve(ctx context.Context, h Hold) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(h.Entity, h.Reference, h.Actor) || !identifier.MatchString(h.Institution) || !currency.MatchString(h.Currency) || !validAmount(h.Amount) {
			return Result{}, ErrInvalid
		}
		claim := db.ClaimHoldParams{EntityID: h.Entity, InstitutionID: h.Institution, Reference: h.Reference, Currency: h.Currency, AmountText: h.Amount}
		id, err := f.q.ClaimHold(ctx, claim)
		if errors.Is(err, pgx.ErrNoRows) {
			// READ COMMITTED must use a new statement snapshot after losing a claim.
			return replay(f.q.MatchHold(ctx, db.MatchHoldParams(claim)))
		}
		if err != nil {
			return Result{}, err
		}
		return Result{ID: id}, f.q.AuditHold(ctx, db.AuditHoldParams{EntityID: h.Entity, Actor: h.Actor, HoldID: id})
	})
}

func replay(id int64, err error) (Result, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, ErrConflict
	}
	return Result{ID: id, Replay: true}, err
}

func digest(lines []Entry) ([]byte, error) {
	if len(lines) < 2 || len(lines) > 2147483647 {
		return nil, ErrInvalid
	}
	h := sha256.New()
	for _, line := range lines {
		if !identifier.MatchString(line.Account) || !currency.MatchString(line.Currency) || (line.Side != "D" && line.Side != "C") || !validAmount(line.Amount) {
			return nil, ErrInvalid
		}
		// Delimiters are excluded by the grammar. Keep line order for reversal,
		// ignoring cosmetic decimal scale and the identity of the retrying operator.
		value := line.Amount
		if strings.Contains(value, ".") {
			value = strings.TrimSuffix(strings.TrimRight(value, "0"), ".")
		}
		h.Write([]byte(line.Account + "|" + line.Currency + "|" + line.Side + "|" + value + "\n"))
	}
	return h.Sum(nil), nil
}

// Post appends entries. The deferred database constraint verifies completeness,
// per-currency balance and the matching audit, then updates account balances.
func (f *Facts) Post(ctx context.Context, j Journal) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(j.Entity, j.Reference, j.Actor) || !identifier.MatchString(j.Purpose) || !kind.MatchString(j.Kind) || j.Kind == "REVERSAL" {
			return Result{}, ErrInvalid
		}
		hash, err := digest(j.Lines)
		if err != nil {
			return Result{}, err
		}
		count := int32(len(j.Lines))
		id, err := f.q.ClaimJournal(ctx, db.ClaimJournalParams{
			EntityID: j.Entity, EventKind: j.Kind, Reference: j.Reference, Purpose: j.Purpose, ContentHash: hash, LineCount: count,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchJournal(ctx, db.MatchJournalParams{
				EntityID: j.Entity, EventKind: j.Kind, Reference: j.Reference, Purpose: j.Purpose, ContentHash: hash,
			}))
		}
		if err != nil {
			return Result{}, err
		}
		// Validated ASCII strings only. WITH ORDINALITY uses the same
		// order as digest. Even a short insert must poison this transaction.
		lines, _ := json.Marshal(j.Lines)
		n, err := f.q.WriteEntries(ctx, db.WriteEntriesParams{
			EntityID: j.Entity, JournalID: id, LineCount: count, Lines: lines,
		})
		if err != nil {
			return Result{}, err
		}
		if n != int64(count) {
			return Result{}, ErrUnbalanced
		}
		return Result{ID: id}, f.q.AuditJournal(ctx, db.AuditJournalParams{EntityID: j.Entity, Actor: j.Actor, JournalID: id})
	})
}

// PostAll records several journals of one entity in this unit of work. Each
// journal updates its balances in key order at commit, but two journals can
// still name their accounts crosswise, so every account is locked once, in the
// same order, before the first is written. The posting order stays the caller's.
func (f *Facts) PostAll(ctx context.Context, journals []Journal) ([]Result, error) {
	if _, err := f.record(func() (Result, error) { return Result{}, f.lockAccounts(ctx, journals) }); err != nil {
		return nil, err
	}
	results := make([]Result, len(journals))
	for i, j := range journals {
		var err error
		if results[i], err = f.Post(ctx, j); err != nil {
			return nil, err
		}
	}
	return results, nil
}

func (f *Facts) lockAccounts(ctx context.Context, journals []Journal) error {
	if len(journals) == 0 {
		return ErrInvalid
	}
	var lines []Entry
	accounts := map[[2]string]bool{}
	for _, j := range journals {
		// One lock query covers one entity. Post validates everything else.
		if _, err := digest(j.Lines); err != nil || j.Entity != journals[0].Entity || !identifier.MatchString(j.Entity) {
			return ErrInvalid
		}
		lines = append(lines, j.Lines...)
		for _, line := range j.Lines {
			accounts[[2]string{line.Account, line.Currency}] = true
		}
	}
	keys, _ := json.Marshal(lines)
	locked, err := f.q.LockLedgerAccounts(ctx, db.LockLedgerAccountsParams{EntityID: journals[0].Entity, Lines: keys})
	if err == nil && locked != int64(len(accounts)) {
		return ErrNoAccount
	}
	return err
}

// Reverse derives the opposite entries from the immutable original. The caller
// cannot supply replacement amounts, reverse a reversal or change past holds.
func (f *Facts) Reverse(ctx context.Context, r Reversal) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(r.Entity, r.Reference, r.Actor) || r.OriginalID <= 0 {
			return Result{}, ErrInvalid
		}
		hash := sha256.Sum256([]byte(strconv.FormatInt(r.OriginalID, 10)))
		id, err := f.q.ClaimReversal(ctx, db.ClaimReversalParams{
			EntityID: r.Entity, OriginalID: r.OriginalID, Reference: r.Reference, ContentHash: hash[:],
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchJournal(ctx, db.MatchJournalParams{
				EntityID: r.Entity, EventKind: "REVERSAL", Reference: r.Reference, Purpose: "reverse", ContentHash: hash[:],
			}))
		}
		if err != nil {
			return Result{}, err
		}
		rows, err := f.q.ReverseEntries(ctx, db.ReverseEntriesParams{EntityID: r.Entity, OriginalID: r.OriginalID, JournalID: id})
		if err != nil {
			return Result{}, err
		}
		if rows < 2 {
			return Result{}, ErrUnbalanced
		}
		return Result{ID: id}, f.q.AuditJournal(ctx, db.AuditJournalParams{EntityID: r.Entity, Actor: r.Actor, JournalID: id})
	})
}
