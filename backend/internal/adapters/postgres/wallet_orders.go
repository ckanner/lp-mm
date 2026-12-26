package postgres

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	orderActor = "wallet-withdrawals"
	orderAdded = "WITHDRAWAL_REQUEST" // In the security log.
	evaluating = "FROZEN_EVALUATING"

	// Every order holds the switch that stops them all. Nobody has decided these numbers
	// for the business: whoever stops waits for stopWait, so an order must be over by then,
	// and two tries of a stop end before the page gives up on it.
	orderWait  = time.Second // For one lock.
	orderWhole = 3 * time.Second
	stopWait   = 3500 * time.Millisecond
)

// errPlaceKeys keeps an order back until the keys are changed everywhere.
var errPlaceKeys = errors.New("a closed target is under another key")

// orderNumbers count apart from those of the payout targets.
var orderNumbers = numbers{"WITHDRAWAL_NUMBER", "wallet_withdrawal_request", orderAdded, "提现单"}

// orderIntent tells a repeat from a conflict. No password, code or token is part of it.
func orderIntent(key []byte, entity, account string, c withdrawals.Content) []byte {
	return keyed(key, append([]string{"withdrawal intent", entity, account}, c.Intent()...)...)
}

// orderPlace is the row that the text of a request belongs to.
func orderPlace(entity, account, id string) []byte {
	return []byte(ports.Canonical("wallet", "withdrawal", entity, account, id).Reveal())
}

func (s *WalletAuth) replayOrder(ctx context.Context, f *Facts, from subject, uid string, e withdrawals.Entry) (out withdrawals.Order, found bool, _ walletauth.Refusal, _ error) {
	row, err := f.q.WalletWithdrawal(ctx, db.WalletWithdrawalParams{EntityID: s.entity, Uid: uid, ClientWithdrawalID: e.Number})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, granted, nil
	}
	if err != nil {
		return out, false, granted, err
	}
	refusal, err := s.repeats(ctx, f, from, uid, orderNumbers, madeBy{row.WithdrawalID, row.IntentHmacKeyVersion, row.IntentHmac},
		func(key []byte) []byte { return orderIntent(key, s.entity, row.WalletAccountID, e.Content) })
	if err != nil || refusal != granted {
		return out, true, refusal, err
	}
	out, err = order(row)
	return out, true, granted, err
}

// FindWithdrawal implements withdrawals.Store.
func (s *WalletAuth) FindWithdrawal(ctx context.Context, from walletauth.Origin, who walletauth.Session, e withdrawals.Entry) (withdrawals.Order, bool, error) {
	by := s.about(from, who.Email)
	return find(ctx, s, "find withdrawal", who, func(f *Facts) (withdrawals.Order, bool, walletauth.Refusal, error) {
		return s.replayOrder(ctx, f, by, who.UID, e)
	})
}

// AddWithdrawal implements withdrawals.Store.
func (s *WalletAuth) AddWithdrawal(ctx context.Context, from walletauth.Origin, who walletauth.Session, e withdrawals.Entry, proof walletauth.Proof) (withdrawals.Order, bool, error) {
	var out withdrawals.Order
	var found bool
	by := s.about(from, who.Email)
	err := s.once(ctx, "submit withdrawal", by, who.UID, orderNumbers, func(f *Facts, free *bool) (walletauth.Refusal, error) {
		var account string
		var refusal walletauth.Refusal
		err := f.bound(ctx, orderWait, orderWhole)
		if err != nil {
			return granted, err
		}
		if out, account, found, refusal, err = claim(ctx, s, f, who, free, func() (withdrawals.Order, bool, walletauth.Refusal, error) {
			return s.replayOrder(ctx, f, by, who.UID, e)
		}); err != nil || found || refusal != granted {
			return refusal, err
		}
		p := &payout{WalletAuth: s, f: f, by: by, who: who, account: account, e: e, proof: proof}
		for _, step := range []func(context.Context) (string, walletauth.Refusal, error){p.secrets, p.open, p.price, p.aim, p.limits, p.hold} {
			reason, refusal, err := step(ctx)
			if err != nil {
				return granted, err
			}
			if refusal != granted {
				if reason == "" {
					return refusal, nil // A lock that runs. The log has its start.
				}
				return refusal, s.log(ctx, f, by, who.UID, orderAdded, reason)
			}
		}
		out, err = p.write(ctx)
		return granted, err
	})
	if err != nil {
		return withdrawals.Order{}, false, err
	}
	return out, found, nil
}

// bound limits how long this transaction waits for one lock, and how long it takes in all.
// The database ends it then, also when this process does not answer any more.
func (f *Facts) bound(ctx context.Context, wait, whole time.Duration) error {
	return f.q.BoundTransaction(ctx, db.BoundTransactionParams{Wait: wait.Milliseconds(), Whole: whole.Milliseconds()})
}

// payout is one try to freeze money. The steps come in the order of their locks: the
// customer, the switch, the fees, the limits of everybody and of the customer, every target
// of the place, the account, the ledger. Each gives a refusal with its reason for the security log, or
// passes. None of them writes anything but mistakes.
type payout struct {
	*WalletAuth
	f     *Facts
	by    subject
	who   walletauth.Session
	e     withdrawals.Entry
	proof walletauth.Proof

	account, link     string // The latter is what the link was for.
	target            string // Its record, which is new when it is that of the typed one.
	ask               withdrawals.Ask
	quote             withdrawals.Quote
	now               withdrawals.Limits
	hours             int32 // How long a verified target has to wait.
	to                withdrawals.Aim
	available, frozen string // Accounts of the ledger.
	renamed           bool   // The saved target of the same place has another holder or bank.
}

func refused(r walletauth.Refusal) (string, walletauth.Refusal, error) { return r.Code, r, nil }

func (p *payout) secrets(ctx context.Context) (string, walletauth.Refusal, error) {
	reason, refusal, err := p.proved(ctx, p.f, p.who, p.proof)
	if err != nil || refusal != granted || !p.e.Content.Save {
		return reason, refusal, err
	}
	p.link, refusal, err = p.confirmed(ctx, p.f, p.by, p.who, p.account, p.e.Typed, p.e.Token)
	return p.link, refusal, err
}

// open holds the switch. Whoever stops the withdrawals waits for this order, and the
// next one sees that they are stopped.
func (p *payout) open(ctx context.Context) (string, walletauth.Refusal, error) {
	if err := p.f.q.LockWalletPolicy(ctx, db.LockWalletPolicyParams{Kind: "WALLET_CONTROL", Entity: p.entity, Key: "WITHDRAWAL"}); err != nil {
		return "", granted, err
	}
	open, err := p.f.q.WithdrawalsOpen(ctx, p.entity)
	if err != nil {
		return "", granted, err
	}
	if !open {
		return refused(withdrawals.ErrHalted)
	}
	if p.target, p.ask.Rail = p.e.Typed.ID, p.e.Typed.Rail; p.e.Content.Payee != "" {
		if refusal, err := p.named(ctx, p.e.Content.Payee); err != nil || refusal != granted {
			return refusal.Code, refusal, err
		}
	}
	p.ask.Bearer, p.ask.Amount = p.e.Content.Bearer, p.e.Content.Amount
	if (p.ask.Rail == "USD_SWIFT") != (p.ask.Bearer != "") {
		return refused(walletauth.ErrInvalid)
	}
	if !p.e.Rails[p.ask.Rail] {
		return refused(withdrawals.ErrHalted)
	}
	return "", granted, nil
}

// named takes a saved target for the order. What it says is kept with the request too.
func (p *payout) named(ctx context.Context, id string) (walletauth.Refusal, error) {
	row, err := p.f.q.WithdrawalPayee(ctx, db.WithdrawalPayeeParams{EntityID: p.entity, WalletAccountID: p.account, BeneficiaryID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return walletauth.ErrMissing, nil
	}
	if err != nil {
		return granted, err
	}
	raw, err := p.vault.unseal(row.TargetKeyVersion, payeePlace(p.entity, p.account, id, row.Rail, row.DisplayTarget), row.TargetCipher)
	if err == nil {
		p.e.Content.Target, err = payees.ReadContent(raw)
	}
	if err != nil {
		p.unread(ctx, payeeNoun, "withdrawal", id, row.TargetKeyVersion, err)
	}
	p.target, p.ask.Rail = id, row.Rail
	return granted, err
}

// price asks for the terms that the customer has agreed to.
func (p *payout) price(ctx context.Context) (string, walletauth.Refusal, error) {
	if err := p.f.q.LockWalletPolicy(ctx, db.LockWalletPolicyParams{Kind: "WITHDRAW_FEES", Entity: p.entity}); err != nil {
		return "", granted, err
	}
	terms, refusal, err := p.terms(ctx, p.f, p.ask)
	if err != nil || refusal != granted {
		return refusal.Code, refusal, err
	}
	if terms.Revision != p.e.Content.FeeRevision {
		return refused(withdrawals.ErrFeeChanged)
	}
	var wrong error
	if p.quote, wrong = p.ask.Price(terms); wrong != nil {
		refusal, _ = errors.AsType[walletauth.Refusal](wrong) // It knows no other error.
		return refused(refusal)
	}
	return "", granted, nil
}

// aim looks at a typed target. Whoever saves the same one again gets the old record, and
// a person looks all the same. Under other names it is not the same, which counts only when
// the place is not closed.
func (p *payout) aim(ctx context.Context) (string, walletauth.Refusal, error) {
	if p.e.Content.Payee != "" {
		return "", granted, nil
	}
	saved, reason, refusal, err := p.placed(ctx, p.f, p.account, p.e.Typed, p.e.Content.Save)
	if err != nil || refusal != granted || saved == "" {
		return reason, refusal, err
	}
	typed := p.e.Content.Target
	refusal, err = p.named(ctx, saved)
	old := p.e.Content.Target.Full
	p.e.Content.Target = typed
	p.renamed = old != typed.Full
	return refusal.Code, refusal, err
}

// limits holds what everybody shares until the end, so that no two orders get the same
// rest of it.
func (p *payout) limits(ctx context.Context) (string, walletauth.Refusal, error) {
	currency := p.ask.Currency()
	row, err := p.f.q.WithdrawLimitsNow(ctx, db.WithdrawLimitsNowParams{EntityID: p.entity, Currency: currency})
	if err != nil {
		return "", granted, err
	}
	if err = p.f.q.LockWalletPolicy(ctx, db.LockWalletPolicyParams{Kind: "WITHDRAW_CLIENT", Entity: p.entity, Key: p.account + "/" + currency, Alone: true}); err != nil {
		return "", granted, err
	}
	used, err := p.f.q.WithdrawUsed(ctx, db.WithdrawUsedParams{EntityID: p.entity, WalletAccountID: p.account, Currency: currency, WithdrawalID: p.e.ID})
	if err != nil {
		return "", granted, err
	}
	var n readings
	p.hours = row.TargetCooldownHours
	p.now = withdrawals.Limits{Version: row.Version, Single: n.amount(row.SingleLimit), ClientDay: n.amount(row.ClientDayLimit), Hour: n.amount(row.GlobalHourLimit), Day: n.amount(row.GlobalDayLimit),
		UsedClientDay: n.amount(used.ClientDay), UsedHour: n.amount(used.GlobalHour), UsedDay: n.amount(used.GlobalDay)}
	return "", granted, n.err
}

// hold takes the rows that this order depends on: the targets, the account, the ledger.
func (p *payout) hold(ctx context.Context) (string, walletauth.Refusal, error) {
	if reason, refusal, err := p.reachable(ctx, p.f, p.e.Content.Target); err != nil || refusal != granted {
		return reason, refusal, err
	}
	if p.renamed {
		return "SAVED_BEFORE", payees.ErrSaved, nil
	}
	if p.target != p.e.Typed.ID {
		row, err := p.f.q.WalletPayeeNow(ctx, db.WalletPayeeNowParams{EntityID: p.entity, BeneficiaryID: p.target, Hours: p.hours})
		switch {
		case err != nil:
			return "", granted, err
		case row.Deleted:
			return refused(walletauth.ErrMissing)
		}
		p.to.Verified, p.to.Settled = row.Verified && p.e.Content.Payee != "", row.Settled
	}
	network := p.ask.Rail
	if p.ask.Currency() == "USD" {
		network = ""
	}
	ours, err := p.f.q.OwnWalletAddress(ctx, db.OwnWalletAddressParams{EntityID: p.entity, Network: network, Address: address.Spelling(network, p.e.Content.Target.Target.Number)})
	if err != nil {
		return "", granted, err
	}
	p.to.Ours = ours
	status, err := p.f.q.HoldWalletAccount(ctx, db.HoldWalletAccountParams{EntityID: p.entity, WalletAccountID: p.account})
	if err != nil {
		return "", granted, err
	}
	if refusal := unopened(status); refusal != granted {
		return refused(refusal)
	}
	owes, err := p.f.q.WalletOwes(ctx, db.WalletOwesParams{EntityID: p.entity, WalletAccountID: p.account})
	if err != nil {
		return "", granted, err
	}
	if owes {
		return refused(withdrawals.ErrOwing)
	}
	return p.covered(ctx)
}

// covered locks both accounts of the ledger before it reads the balance.
func (p *payout) covered(ctx context.Context) (string, walletauth.Refusal, error) {
	currency := p.ask.Currency()
	accounts, err := p.f.q.WithdrawalAccounts(ctx, db.WithdrawalAccountsParams{EntityID: p.entity, WalletAccountID: p.account, Currency: currency})
	if err != nil {
		return "", granted, err
	}
	if accounts.Available == "" || accounts.Frozen == "" {
		return refused(withdrawals.ErrBalance) // Nothing has ever been booked in this currency.
	}
	p.available, p.frozen = accounts.Available, accounts.Frozen
	if err = p.f.lockAccounts(ctx, []Journal{p.journal()}); err != nil {
		return "", granted, err
	}
	text, err := p.f.q.AvailableBalance(ctx, db.AvailableBalanceParams{EntityID: p.entity, AccountKey: p.available, Currency: currency})
	if err != nil {
		return "", granted, err
	}
	var n readings
	if n.amount(text).Cmp(p.quote.Requested) < 0 && n.err == nil {
		return refused(withdrawals.ErrBalance)
	}
	return "", granted, n.err
}

func (p *payout) journal() Journal {
	value, currency := p.quote.Requested.String(), p.ask.Currency()
	return Journal{Entity: p.entity, Kind: "WALLET_WITHDRAW_FREEZE", Reference: p.e.ID, Purpose: "freeze", Actor: orderActor,
		Lines: []Entry{{Side: "D", Account: p.available, Amount: value, Currency: currency}, {Side: "C", Account: p.frozen, Amount: value, Currency: currency}}}
}

// write freezes the money and says who decides next. Nothing calls a provider here.
func (p *payout) write(ctx context.Context) (withdrawals.Order, error) {
	if err := p.spendCode(ctx, p.f, p.who, p.proof); err != nil {
		return withdrawals.Order{}, err
	}
	if p.e.Content.Save {
		if err := p.useLink(ctx, p.f, p.who, p.e.Token, p.link); err != nil {
			return withdrawals.Order{}, err
		}
	}
	if p.target == p.e.Typed.ID {
		if _, err := p.writePayee(ctx, p.f, p.account, p.e.Typed, p.e.Content.Save); err != nil {
			return withdrawals.Order{}, err
		}
	}
	posted, err := p.f.Post(ctx, p.journal())
	if err != nil {
		return withdrawals.Order{}, err
	}
	key, review := p.vault.keys[p.vault.current].digest, p.vault.review
	if err = p.f.q.AddWalletWithdrawal(ctx, db.AddWalletWithdrawalParams{EntityID: p.entity, WithdrawalID: p.e.ID, WalletAccountID: p.account, ClientWithdrawalID: p.e.Number,
		IntentHmac: orderIntent(key, p.entity, p.account, p.e.Content), KeyVersion: p.vault.current, RequestCipher: review.seal(orderPlace(p.entity, p.account, p.e.ID), p.e.Content.Bytes()),
		ContactEmailMasked: authn.MaskEmail(p.e.Content.Contact), BeneficiaryID: p.target, Rail: p.ask.Rail, Currency: p.ask.Currency(), ChargeBearer: pgtype.Text{String: p.ask.Bearer, Valid: p.ask.Bearer != ""},
		FeeRevision: p.quote.Revision, Requested: p.quote.Requested.String(), Fee: p.quote.Fee.String(), FreezeJournalID: posted.ID}); err != nil {
		return withdrawals.Order{}, err
	}
	if err = p.judged(ctx, withdrawals.Judge(p.quote.Requested, p.now, p.to)); err != nil {
		return withdrawals.Order{}, err
	}
	if err = p.log(ctx, p.f, p.by, p.who.UID, orderAdded, ""); err != nil {
		return withdrawals.Order{}, err
	}
	row, err := p.f.q.WalletWithdrawal(ctx, db.WalletWithdrawalParams{EntityID: p.entity, Uid: p.who.UID, WithdrawalID: p.e.ID})
	if err != nil {
		return withdrawals.Order{}, err
	}
	return order(row)
}

// judged writes both events of a new order, and its share of the limits when nobody has to
// look.
func (p *payout) judged(ctx context.Context, reasons []string) error {
	at := db.AddWithdrawalEventParams{EntityID: p.entity, WithdrawalID: p.e.ID, Actor: orderActor, Revision: 1, ToStatus: evaluating}
	if err := p.f.q.AddWithdrawalEvent(ctx, at); err != nil {
		return err
	}
	at.Revision, at.FromStatus, at.ToStatus, at.Reasons, at.PolicyVersion = 2, evaluating, "PENDING_REVIEW", reasons, p.now.Version
	if p.now.Version == 0 {
		slog.WarnContext(ctx, "没有发布自动放行额度，提现一律转人工", "currency", p.ask.Currency())
	}
	if len(reasons) == 0 {
		at.ToStatus = "PENDING_PAYOUT"
		if err := p.f.q.TakeWithdrawQuota(ctx, db.TakeWithdrawQuotaParams{EntityID: p.entity, WithdrawalID: p.e.ID, WalletAccountID: p.account, Currency: p.ask.Currency(), Amount: p.quote.Requested.String(), PolicyVersion: p.now.Version}); err != nil {
			return err
		}
	}
	if err := p.f.q.AddWithdrawalEvent(ctx, at); err != nil {
		return err
	}
	return p.f.q.JudgeWalletWithdrawal(ctx, db.JudgeWalletWithdrawalParams{EntityID: p.entity, WithdrawalID: p.e.ID, Status: at.ToStatus})
}

// WithdrawalBlocks tells everything that keeps an accepted order back, and holds it as it
// is until the end of the transaction, which is bounded like a submission from here on.
// The caller must not have set a transaction_timeout: the database keeps the first one.
//
// The locks come in this order: the switches, every target of the same place by its
// number, the order, the account. Whoever locks the customer does so before the call, and
// has to when a new cooldown must not come in between. Whoever has other rows of these
// already took them in this order too.
//
// It does not look at the state of the order, at whether anybody can pay on the rail, or
// at whether the target in the request is the one of the record. The caller does. That the
// customer has deleted the target since does not matter, nor do fees that nobody publishes
// any more. While the keys are changed it fails if it cannot compare a closed target, or
// if the target of the order gets its next key in between. It then does not hold targets
// of the same place under the other key that are still open. Nor does it ever hold one
// that is written later. Whoever closes a place therefore looks for its orders afterwards.
func (f *Facts) WithdrawalBlocks(ctx context.Context, entity, id string, use withdrawals.Use) ([]string, error) {
	if err := f.bound(ctx, orderWait, orderWhole); err != nil {
		return nil, err
	}
	controls := []string{"PAYOUT"}
	if use == withdrawals.ToApprove {
		controls = []string{"WITHDRAWAL", "PAYOUT"}
	}
	for _, control := range controls {
		if err := f.q.LockWalletPolicy(ctx, db.LockWalletPolicyParams{Kind: "WALLET_CONTROL", Entity: entity, Key: control}); err != nil {
			return nil, err
		}
	}
	target, err := f.q.WithdrawalTarget(ctx, db.WithdrawalTargetParams{EntityID: entity, WithdrawalID: id})
	if err != nil {
		return nil, err
	}
	place := [][]byte{target.TargetHmac}
	if err = f.q.HoldWalletPlace(ctx, db.HoldWalletPlaceParams{EntityID: entity, Digests: place, Own: target.BeneficiaryID}); err != nil {
		return nil, err
	}
	now, err := f.q.WithdrawalTarget(ctx, db.WithdrawalTargetParams{EntityID: entity, WithdrawalID: id})
	if err != nil {
		return nil, err
	}
	shut, version, err := f.closed(ctx, entity, place, []int64{int64(target.TargetHmacKeyVersion)})
	if err != nil {
		return nil, err
	}
	closed := shut(place)
	if now.TargetHmacKeyVersion != target.TargetHmacKeyVersion {
		version, closed = now.TargetHmacKeyVersion, false
	}
	if !closed && version != 0 {
		slog.ErrorContext(ctx, "已撤销的收款方式属于另一密钥版本，无法核对，须先完成换密钥", "withdrawal", id, "version", version)
		return nil, errPlaceKeys
	}
	if err = f.q.HoldWithdrawal(ctx, db.HoldWithdrawalParams{EntityID: entity, WithdrawalID: id}); err != nil {
		return nil, err
	}
	status, err := f.q.HoldWalletAccount(ctx, db.HoldWalletAccountParams{EntityID: entity, WalletAccountID: target.WalletAccountID})
	if err != nil {
		return nil, err
	}
	holds, err := f.q.WithdrawalHolds(ctx, db.WithdrawalHoldsParams{EntityID: entity, WalletAccountID: target.WalletAccountID, Controls: controls})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, x := range []struct {
		is     bool
		reason string
	}{{holds.Halted, withdrawals.Halted}, {closed, withdrawals.Revoked}, {status != "ACTIVE", withdrawals.Suspended}, {holds.Owes, withdrawals.Owing}, {holds.Cooling, withdrawals.Unsafe}} {
		if x.is {
			out = append(out, x.reason)
		}
	}
	return out, nil
}

func (s *WalletAuth) rekeyOrder(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextWalletOrderKey(ctx, db.NextWalletOrderKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	raw, sealed, ok := s.vault.review.again(row.RequestKeyVersion, orderPlace(s.entity, row.WalletAccountID, row.WithdrawalID), row.RequestCipher)
	c, broken := withdrawals.ReadContent(raw)
	intent := func(key []byte) []byte { return orderIntent(key, s.entity, row.WalletAccountID, c) }
	// Only the digest of this very request is made again.
	if !ok || broken != nil || !s.matches(row.IntentHmacKeyVersion, row.IntentHmac, intent) {
		return row.WithdrawalID, nil, nil
	}
	return row.WithdrawalID, []int64{1}, f.q.RekeyWalletOrder(ctx, db.RekeyWalletOrderParams{EntityID: s.entity, WithdrawalID: row.WithdrawalID, KeyVersion: s.vault.current,
		IntentHmac: intent(s.vault.keys[s.vault.current].digest), RequestCipher: sealed})
}
