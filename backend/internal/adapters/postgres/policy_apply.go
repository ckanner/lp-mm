package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/halts"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// ApprovePolicyBoard is a trusted importer for independently verified policy
// material. It is deliberately unavailable through the browser command API.
func (f *Facts) ApprovePolicyBoard(ctx context.Context, v board.Approval) (Result, error) {
	return f.record(func() (Result, error) {
		if !catalog.ValidSubject(v.Entity) || v.Expected < 0 {
			return Result{}, ErrInvalid
		}
		target := ""
		if len(v.PairSetups) != 0 {
			target = "import"
		}
		b, err := f.lockBoardFrame(ctx, v.Entity, target)
		if err != nil {
			return Result{}, err
		}
		if b.Profile.Revision != v.Expected {
			return Result{}, ErrConflict
		}
		approved := b.Profile.Limits
		b.Profile = board.Runtime{Approval: v, Revision: max(v.Expected, b.MaxRevision) + 1, Actor: v.Verifier, ChangedUS: b.at, ImportedUS: b.at}
		if !b.importable(approved) {
			return Result{}, ErrInvalid
		}
		return f.publishBoard(ctx, b, v.Expected, true)
	})
}

func (f *Facts) publishBoard(ctx context.Context, b boardFrame, expected int64, imported bool) (Result, error) {
	r := b.Profile
	r.BankCurrencies = b.BankCurrencies
	if !b.active() || !r.Valid(b.at) || r.Revision <= b.MaxRevision || !b.validSetupImport() {
		return Result{}, ErrInvalid
	}
	for _, s := range r.Sources {
		if !b.bound(s) {
			return Result{}, ErrInvalid
		}
	}
	raw, _ := json.Marshal(r)
	projection, _ := json.Marshal(r.Snapshot())
	return changed(f.q.SaveBoardPolicy(ctx, db.SaveBoardPolicyParams{Revision: r.Revision, Actor: r.Actor, Proof: r.Proof,
		Imported: imported, SetupUntil: b.setupUntil, Profile: raw, Payload: projection, ChangedUs: b.at, Entity: b.Entity, Expected: expected}))
}

// CaptureBoardResume is available only to the trusted reconciliation worker.
// A proof must identify this exact cut after independent verification.
func (f *Facts) CaptureBoardResume(ctx context.Context, entity string, revision int64) (board.ResumeCut, error) {
	v, err := f.q.CaptureResumeCut(ctx, db.CaptureResumeCutParams{EntityID: entity, Revision: revision})
	return board.ResumeCut{Fingerprint: v.Fingerprint, CapturedUS: v.CapturedUs, Facts: v.Facts}, err
}

// ApproveBoardResume records the verified reconciliation cut. Proof expiry is
// checked again after ChangeExecution has acquired its lock.
func (f *Facts) ApproveBoardResume(ctx context.Context, v board.ResumeProof) (Result, error) {
	return f.record(func() (Result, error) {
		nodes := slices.Clone(v.Nodes)
		slices.Sort(nodes)
		if !v.ValidReference() ||
			!validCommand(hedge.Command{Entity: v.Entity, ID: "check", Actor: v.Verifier, Expected: v.Revision, Writer: v.Writer, Required: nodes, CanResume: true, Reconciled: true}) {
			return Result{}, ErrInvalid
		}
		if err := f.lockResume(ctx, v.Entity); err != nil {
			return Result{}, err
		}
		return changed(f.q.AddResumeProof(ctx, db.AddResumeProofParams{Entity: v.Entity, Verifier: v.Verifier, Proof: v.Proof, Writer: v.Writer,
			Revision: v.Revision, Nodes: nodes, UntilUs: v.UntilUS, CapturedUs: v.CapturedUS, VerifiedUs: v.VerifiedUS, Fingerprint: v.Fingerprint}))
	})
}

// lockResume keeps new facts away until the resume is decided. The transaction has
// the time of a stop and no more, or a resume that hangs would hold up everybody.
func (f *Facts) lockResume(ctx context.Context, entity string) error {
	if err := f.q.LimitResume(ctx, db.LimitResumeParams{Waiting: haltConnect.String(), Altogether: halts.Expiry.String()}); err != nil {
		return err
	}
	return f.q.LockResumeFacts(ctx, entity)
}

func (f *Facts) boardSwitch(ctx context.Context, s ops.Operator, p board.Prepared) (board.Result, error) {
	c := hedge.Command{Entity: s.Entity, Actor: s.Actor, ID: p.CommandID(), Reason: "MANUAL_HALT", CanHalt: true, Halt: true}
	var until int64
	if v, ok := p.Command().(board.Resume); ok {
		if e := f.lockResume(ctx, s.Entity); e != nil {
			return board.Result{}, e
		}
		proof, e := f.q.FindResumeProof(ctx, db.FindResumeProofParams{EntityID: s.Entity, Revision: p.Expected(), Proof: v.Proof, Actor: s.Actor})
		if e != nil {
			return board.Result{}, e
		}
		c = hedge.Command{Entity: s.Entity, Actor: s.Actor, ID: p.CommandID(), Reason: "AUTHORIZED_RESUME", CanResume: true, Reconciled: true, Expected: p.Expected(), Writer: proof.Writer, Required: proof.Required}
		until = proof.UntilUs
	}
	state, err := f.ChangeExecution(ctx, c)
	if err != nil {
		return board.Result{}, err
	}
	old, next := "", "HALTED"
	if !c.Halt {
		if state.ChangedAt.UnixMicro() >= until {
			return board.Result{}, ErrConflict
		}
		old, next = "HALTED", "RUNNING"
	} else if state.Revision > 1 {
		halted, e := f.q.PriorBoardSwitch(ctx, db.PriorBoardSwitchParams{EntityID: s.Entity, Revision: state.Revision - 1})
		if e != nil {
			return board.Result{}, e
		}
		old = "RUNNING"
		if halted {
			old = "HALTED"
		}
	}
	return board.Result{Section: "settings", ResourceID: "HALT", Global: true, OldValue: old, NewValue: next, Version: opNumber(state.Revision)}, nil
}

func (f *Facts) boardRestore(ctx context.Context, s ops.Operator, p board.Prepared, v board.Restore) (board.Result, error) {
	id := ops.ResourceID(s.Entity, "RESUME_RISK", "", "", v.Instrument)
	if !s.CanWrite(id) {
		return board.Result{}, opForbidden()
	}
	at, e := f.q.HedgeClock(ctx)
	if e != nil {
		return board.Result{}, e
	}
	res, e := f.RestoreRisk(ctx, risk.Position{Key: risk.Key{Entity: s.Entity, Instrument: v.Instrument}, Revision: p.Position(), ControlID: p.Expected()}, s.Actor, true, time.UnixMicro(at).UTC())
	if e != nil {
		return board.Result{}, e
	}
	return board.Result{Section: "risk", ResourceID: id, Global: true, OldValue: "STOPPED", NewValue: "RESTORED", Version: opNumber(res.ID)}, nil
}
func (f *Facts) ApplyPolicyBoard(ctx context.Context, s ops.Operator, p board.Prepared) (board.Result, error) {
	return f.applyBoard(ctx, s, p, false)
}

// ApplyLegacyPolicy accepts only fields the legacy API actually advertised.
// It uses its original expected source version, plus the current approved
// allow-list and the same transaction guards as the typed endpoint.
func (f *Facts) ApplyLegacyPolicy(ctx context.Context, s ops.Operator, x ops.Change) (board.Result, error) {
	p, e := board.Prepare(s.Entity, board.Change{OperationID: x.OperationID, ResourceID: x.ResourceID, ExpectedVersion: x.ExpectedVersion, Value: x.Value, Reason: x.Reason})
	if e != nil {
		return board.Result{}, opInvalid()
	}
	return f.applyBoard(ctx, s, p, true)
}
func (f *Facts) applyBoard(ctx context.Context, s ops.Operator, p board.Prepared, legacy bool) (board.Result, error) {
	var out board.Result
	_, err := f.record(func() (Result, error) {
		if p.Entity() != s.Entity || !s.TradingLead || !canReadBoard(s) || !s.CanWrite(p.Action()) {
			return Result{}, opForbidden()
		}
		var e error
		switch x := p.Command().(type) {
		case board.Restore:
			out, e = f.boardRestore(ctx, s, p, x)
		case board.Change:
			out, e = f.editBoard(ctx, s, p, x, legacy)
		default:
			out, e = f.boardSwitch(ctx, s, p)
		}
		return Result{}, e
	})
	if errors.Is(err, ErrInvalid) || errors.Is(err, orders.ErrInvalid) || errors.Is(err, capacity.ErrPolicy) {
		return board.Result{}, opInvalid()
	}
	if err != nil {
		return board.Result{}, opPublicError(err)
	}
	return out, nil
}
func (f *Facts) editBoard(ctx context.Context, s ops.Operator, p board.Prepared, x board.Change, legacy bool) (board.Result, error) {
	if !s.CanWrite(x.ResourceID) {
		return board.Result{}, opForbidden()
	}
	target := ""
	if strings.HasPrefix(x.ResourceID, setupKind+"-") {
		if legacy || !s.Has("REGISTRY_READ") {
			return board.Result{}, opForbidden()
		}
		target = x.ResourceID
	}
	b, e := f.lockBoardFrame(ctx, s.Entity, target)
	if e != nil {
		return board.Result{}, e
	}
	fields, e := b.fields(s)
	if e != nil {
		return board.Result{}, e
	}
	for _, v := range fields {
		if v.ResourceID != x.ResourceID {
			continue
		}
		var selected setupOffer
		if g := v.original.setup; g != nil {
			i := slices.Index(v.Options, x.Value)
			if i < 0 {
				if b.Profile.Revision != p.Expected() {
					return board.Result{}, opVersion(b.Profile.Revision)
				}
				return board.Result{}, opInvalid()
			}
			selected = g.Offers[i]
			if !selected.Allowed {
				return board.Result{}, opForbidden()
			}
			if !selected.Ready {
				return board.Result{}, opVersion(b.Profile.Revision)
			}
		}
		if !v.Editable || legacy && (v.Source != "ops_resources" || namedChoice(v.Kind)) {
			return board.Result{}, opForbidden()
		}
		rev := b.Profile.Revision
		if legacy {
			rev = v.original.Version
			v.Value = v.original.Raw // legacy responses use the displayed fallback.
		}
		if rev != p.Expected() || !legacy && x.OldValue != v.Value {
			return board.Result{}, opVersion(rev)
		}
		// Signed options can change under the same name, independently
		// of a board revision. Rebuild the projection inside the write lock.
		// A replay of a committed operation returns before reaching this point.
		if err := v.describe(b.Entity); err != nil {
			var failure *ops.Failure
			if errors.As(err, &failure) {
				failure.OperationID = x.OperationID
			}
			return board.Result{}, err
		}
		if v.Detail != nil {
			if v.Detail.Fingerprint != x.DetailFingerprint {
				return board.Result{}, opVersion(rev)
			}
		} else if x.DetailFingerprint != "" {
			return board.Result{}, opInvalid()
		}
		if v.Value == x.Value || !slices.Contains(v.Options, x.Value) {
			return board.Result{}, opInvalid()
		}
		var sourceAfter int64
		var grants []string
		var notice string
		updated := b.Profile.Revision + 1
		if v.target != nil {
			*v.target = x.Value
			ok := b.Profile.Valid(b.at)
			if ok {
				notice, ok = b.banded(v.Rule, x.Value)
			}
			if !ok {
				return board.Result{}, opInvalid()
			}
			if v.Kind == "ANCHOR_RATE" || v.Kind == "DEPEG_LOWER" || v.Kind == "DEPEG_UPPER" {
				if e = f.reanchor(ctx, s, b); e != nil {
					return board.Result{}, e
				}
			}
		} else {
			var result Result
			if g := v.original.setup; g != nil {
				b.setupUntil = selected.Until
				grants = PairSetupGrants(s.Entity, selected.Template, g.Fiat == 0)
				result, e = f.installSetup(ctx, s, selected.Template, g.Fiat == 0)
			} else {
				result, e = f.changeBoardSource(ctx, s, b, v, x.Value)
			}
			if e != nil {
				return board.Result{}, e
			}
			sourceAfter = result.ID
			if legacy {
				updated = result.ID
			}
		}
		previous := b.Profile.Revision
		b.Profile.Revision, b.Profile.Actor, b.Profile.ChangedUS = previous+1, s.Actor, b.at
		if b.Profile.Changes == nil {
			b.Profile.Changes = map[string]board.Stamp{}
		}
		b.Profile.Changes[x.ResourceID] = board.Stamp{Actor: s.Actor, AtUS: b.at, SourceAfter: sourceAfter}
		if _, e = f.publishBoard(ctx, b, previous, false); e != nil {
			return board.Result{}, e
		}
		return board.Result{Section: v.Section, ResourceID: v.ResourceID, Party: v.Party, Subject: v.Subject, AccountKey: v.Account, Global: v.Party == "",
			Notice: notice, ChangedUS: b.at, SetupGrants: grants, History: v.appliedRule(x.Value, updated, sourceAfter),
			OldValue: v.Value, NewValue: x.Value, Currency: v.Unit, Version: opNumber(updated)}, nil
	}
	if target != "" {
		return board.Result{}, opVersion(b.Profile.Revision)
	}
	return board.Result{}, opMissing()
}
func (f *Facts) reanchor(ctx context.Context, s ops.Operator, b boardFrame) error {
	for _, o := range b.Resources {
		if o.Kind != "PAIR_ENABLED" || !o.Enabled {
			continue
		}
		var p catalog.Product
		if json.Unmarshal(o.Policy, &p) != nil {
			return ErrInvalid
		}
		if !p.Settlement.PermitAnchor {
			continue
		}
		p.Settlement.Rate, p.Settlement.Lower, p.Settlement.Upper = b.Profile.AnchorRate, b.Profile.DepegLower, b.Profile.DepegUpper
		k := catalog.Key{Entity: b.Entity, Institution: o.Party, Pair: o.Symbol}
		if _, e := f.PutInstrument(ctx, k, p, o.Version, s.Actor); e != nil {
			return e
		}
	}
	return nil
}

// price is what one unit of the pair's base costs right now. Zero is unknown.
func (b boardFrame) price(pair string) amount.Decimal {
	base, _, _ := strings.Cut(pair, "/")
	return b.prices[base]
}

// ladder needs a current price. Without one no quantity tier and no limit can
// be approved. Every quote repeats the check with the price at that moment.
func (b boardFrame) ladder(p orders.Policy, pair, cap string) bool {
	g := b.one("SINGLE_LIMIT", "", "")
	if cap == "" {
		cap = g.Raw
	}
	return b.Profile.WithinSingle(p, pair, b.price(pair), cap, g.Unit)
}

// banded checks an edit of a band or of its dollar limit. Widening a band needs
// a current price at which it still fits. Lowering the limit is a tightening and
// always goes through, price or not. Every decision takes the band down to what
// the limit is worth, and the notice tells the operator so.
func (b boardFrame) banded(v board.Rule, next string) (string, bool) {
	side, term, _ := strings.Cut(v.Kind, "_")
	if side != "LONG" && side != "SHORT" || term != "BAND" && term != "USD" {
		return "", true
	}
	was, _ := amount.Parse(v.Value, amount.MaxScale)
	now, _ := amount.Parse(next, amount.MaxScale)
	if c := now.Cmp(was); term == "BAND" && c < 0 || term == "USD" && c > 0 {
		return "", true
	}
	if b.Profile.WithinBand(v.Instrument, b.price(v.Instrument), side == "LONG") {
		return "", true
	}
	return board.BandTightened, term == "USD"
}

// importable applies the same rule to a whole approval. Only a band wider than
// the one in force needs a price. A renewal, a new currency or an emergency
// cut must not wait for the market, or for a price at which an old band fits.
// The first approval comes before any feed, and so does a new instrument.
func (b boardFrame) importable(approved []board.Limit) bool {
	for _, l := range b.Profile.Limits {
		price := b.price(l.Instrument)
		i := slices.IndexFunc(approved, func(was board.Limit) bool { return was.Instrument == l.Instrument })
		if i < 0 && price.Sign() == 0 {
			continue
		}
		for _, long := range []bool{true, false} {
			if (i < 0 || l.Wider(approved[i], long)) && !b.Profile.WithinBand(l.Instrument, price, long) {
				return false
			}
		}
	}
	return true
}

func (f *Facts) changeBoardSource(ctx context.Context, s ops.Operator, b boardFrame, v boardField, value string) (Result, error) {
	o := v.original.opResource
	if v.Kind == "FIAT_ENABLED" {
		if value == "true" && !slices.Contains(b.BankCurrencies, v.Instrument) {
			return Result{}, opInvalid()
		}
		return f.SetFiat(ctx, s.Entity, v.Instrument, value == "true", o.Version, s.Actor)
	}
	if v.Kind == "SINGLE_LIMIT" {
		for _, item := range b.Resources {
			if item.Kind != "PAIR_BPS" {
				continue
			}
			var p orders.Policy
			if json.Unmarshal(item.Policy, &p) != nil || !b.ladder(p, item.Symbol, value) {
				return Result{}, opInvalid()
			}
		}
	}
	if v.Kind == "QUOTE_TEMPLATE" {
		var p orders.Policy
		var templates map[string][]orders.Tier
		if json.Unmarshal(o.Policy, &p) != nil || json.Unmarshal(o.Choices, &templates) != nil {
			return Result{}, opInvalid()
		}
		p.Tiers = templates[value]
		if !b.ladder(p, o.Symbol, "") {
			return Result{}, opInvalid()
		}
	}
	if v.Kind == "VENUE_ENABLED" && value == "true" {
		if _, ok := b.Profile.Source(o.Route.Venue, o.Route.Pair, o.Route.Account, o.Route.Inventory); !ok {
			return Result{}, opInvalid()
		}
	}
	if v.Source == "ops_resources" {
		view := o.view(s)
		if len(view.Options) == 0 {
			d, e := amount.Parse(value, view.Scale)
			if e != nil || d.String() != value {
				return Result{}, opInvalid()
			}
		}
		return f.changeBound(ctx, s, o, value)
	}
	// These edits leave the tiers and the limit alone. A silent market must not
	// keep an operator from widening a spread or withdrawing a customer rate.
	var p orders.Policy
	if json.Unmarshal(o.Policy, &p) != nil || b.price(o.Symbol).Sign() > 0 && !b.ladder(p, o.Symbol, "") {
		return Result{}, opInvalid()
	}
	switch v.Kind {
	case "GLOBAL_BPS":
		p.GlobalBPS = value
	case "MANUAL_BPS":
		p.ManualBPS = value
	case "QUOTE_TTL":
		p.TTL = board.Duration(value)
	case "CUSTOMER_BPS":
		if p.CustomerBPS == nil {
			p.CustomerBPS = map[string]string{}
		}
		p.CustomerBPS[v.Venue] = value
	case "USD_LONG", "USD_SHORT":
		if _, e := amount.ParsePositive(value, amount.MaxScale); e != nil {
			return Result{}, opInvalid()
		}
		if v.Kind == "USD_LONG" {
			p.LongUSD = value
		} else {
			p.ShortUSD = value
		}
	default:
		return Result{}, opForbidden()
	}
	return f.PutTradingPolicy(ctx, catalog.Key{Entity: s.Entity, Institution: o.Party, Pair: o.Symbol}, o.Subject, p, o.Version, s.Actor)
}
