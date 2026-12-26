package postgres

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// orderEntry is an order to a bank account that is typed for it, and saved.
func orderEntry() withdrawals.Entry {
	return withdrawals.Entry{ID: "W-1", Number: "N1", Typed: payees.Entry{ID: "B1", Rail: "USD_ABA", Currency: "USD", Shown: "****6789", Content: payeeContent}, Token: payeeToken, Rails: map[string]bool{"USD_ABA": true, "USD_SWIFT": true, "TRC20": true},
		Content: withdrawals.Content{Amount: "100", FeeRevision: 7, Save: true, Target: payeeContent, Contact: "ann@example.test"}}
}

func orderRow(t *testing.T, version int32, c withdrawals.Content) sqlStep {
	t.Helper()
	s := newKeyFor(t, New(nil), "issuer", version)
	return rowOf("WalletWithdrawal", "W1", "W-1", "N1", orderIntent(s.vault.keys[version].digest, "issuer", "W1", c), version, "USD_ABA", "USD", pgtype.Text{}, "****6789", "100", "2.5", "0", "0", "0", "0", "PENDING_REVIEW", "",
		stamp(walletAt), pgtype.Timestamptz{})
}

func isOrder(t *testing.T, name string, o withdrawals.Order) {
	t.Helper()
	if o.ID != "W-1" || o.Number != "N1" || o.Net != quantity(t, "97.5") || o.Status != "PENDING_REVIEW" || !o.CreatedAt.Equal(walletAt) {
		t.Error(name, "another order", o.ID, o.Net, o.Status)
	}
}

func TestWalletOrderNumber(t *testing.T) {
	var got withdrawals.Order
	var found bool
	e := orderEntry()
	find := func(s *WalletAuth) (err error) {
		got, found, err = s.FindWithdrawal(t.Context(), walletWho, payeeOwner, e)
		return err
	}
	live := userRow("ACTIVE", 3, 1, true)
	free := []sqlStep{live, sqlError("WalletWithdrawal", pgx.ErrNoRows), payerRow("ACTIVE", true, true, noTime)}
	numberedPath(t, "free", 2, free, nil, find)
	if err := walletRun(t, free, nil, find); err != nil || found || got.ID != "" {
		t.Error("free", found, err)
	}
	again := []sqlStep{live, orderRow(t, 1, e.Content), further(notLocked), further(notLocked)}
	numberedPath(t, "again", len(again), again, nil, find)
	if err := walletRun(t, again, nil, find); err != nil || !found {
		t.Error("again", found, err)
	}
	isOrder(t, "again", got)
	event := countOf("AddWalletEvent", 1)
	other := orderEntry().Content
	other.Contact = "bob@example.test"
	clash := slices.Concat([]sqlStep{live, orderRow(t, 1, other), further(notLocked), further(notLocked)}, counted(notLocked, false), counted(notLocked, false), []sqlStep{event})
	numberedPath(t, "another content", len(clash), clash, walletauth.ErrConflict, find)
	out := textLog(t)
	unread := []sqlStep{live, orderRow(t, 9, e.Content), further(notLocked), further(notLocked), event}
	numberedPath(t, "no key", len(unread), unread, walletauth.ErrUnknown, find)
	if text := out.String(); !strings.Contains(text, "提现单所用的密钥版本读不到 what=number record=W-1 version=9\n") {
		t.Error("nobody hears of the key", text)
	}
}

// freezing are the statements of an order, up to its first write and from there on.
type freezing struct {
	who, link, open, named, price, place, limits, targets, held, ours, account, spent, saved, booked, share, end []sqlStep
}

func (f freezing) before() []sqlStep {
	return slices.Concat(f.who, f.link, f.open, f.named, f.price, f.place, f.limits, f.targets, f.held, f.ours, f.account)
}

func (f freezing) writes() []sqlStep {
	return slices.Concat(f.spent, f.saved, f.booked, f.share, f.end)
}

func (f freezing) all() []sqlStep { return slices.Concat(f.before(), f.writes()) }

// placeIs is what is known about the destination of payeeContent.
func placeIs(t *testing.T, closed bool, unreadable int32) []sqlStep {
	t.Helper()
	var digests [][]byte
	if closed {
		digests = authFor(t, nil).places(payeeContent).all
	}
	return []sqlStep{countOf("HoldWalletPlace", 2), rowOf("WalletPlacesClosed", digests, unreadable)}
}

func freezes(t *testing.T) freezing {
	t.Helper()
	s := authFor(t, nil)
	hold := countOf("LockWalletPolicy", 1)
	return freezing{
		who:     []sqlStep{countOf("BoundTransaction", 1), userRow("ACTIVE", 3, 1, true), sqlError("WalletWithdrawal", pgx.ErrNoRows), payerRow("ACTIVE", true, true, noTime), rowOf("WalletCodeFresh", true)},
		link:    []sqlStep{further(notLocked), further(notLocked), rowOf("WalletTargetToken", s.linkFor(1, "W1", payeeContent))},
		open:    []sqlStep{hold, rowOf("WithdrawalsOpen", true)},
		price:   []sqlStep{hold, rowOf("WithdrawalTerms", int64(7), "2.5", "0", "10", "1000")},
		place:   []sqlStep{rowOf("WalletPayeePlace", "", int32(0))},
		targets: placeIs(t, false, 0),
		ours:    []sqlStep{rowOf("OwnWalletAddress", false)},
		limits:  []sqlStep{rowOf("WithdrawLimitsNow", int64(3), "1000", "2000", "3000", "4000", int32(24)), hold, rowOf("WithdrawUsed", "0", "0", "0")},
		account: []sqlStep{rowOf("HoldWalletAccount", "ACTIVE"), rowOf("WalletOwes", false), rowOf("WithdrawalAccounts", "wallet:w1", "wallet:w1:frozen"), countOf("LockLedgerAccounts", 2), rowOf("AvailableBalance", "100")},
		spent:   []sqlStep{countOf("SpendWalletCode", 1)},
		saved:   []sqlStep{countOf("UseWalletToken", 1), rowOf("AddWalletPayee", stamp(walletAt))},
		booked:  []sqlStep{rowOf("ClaimJournal", int64(5)), countOf("WriteEntries", 2), countOf("AuditJournal", 1), countOf("AddWalletWithdrawal", 1), countOf("AddWithdrawalEvent", 1)},
		end:     []sqlStep{countOf("AddWithdrawalEvent", 1), countOf("JudgeWalletWithdrawal", 1), countOf("AddWalletEvent", 1), orderRow(t, 1, orderEntry().Content)},
	}
}

func storedTarget(t *testing.T, version int32, rail, shown string, c payees.Content) sqlStep {
	t.Helper()
	s := newKeyFor(t, New(nil), "issuer", version)
	return rowOf("WithdrawalPayee", rail, shown, s.vault.seal(payeePlace("issuer", "W1", "B7", rail, shown), c.Bytes()), version)
}

func TestWalletOrderAdd(t *testing.T) {
	var got withdrawals.Order
	var found bool
	e, proof := orderEntry(), payeeProof
	add := func(s *WalletAuth) (err error) {
		got, found, err = s.AddWithdrawal(t.Context(), walletWho, payeeOwner, e, proof)
		return err
	}
	runs := func(name string, f freezing) {
		t.Helper()
		numberedPath(t, name, 3, f.all(), nil, add)
		if err := walletRun(t, f.all(), nil, add); err != nil || found {
			t.Error(name, found, err)
		}
		isOrder(t, name, got)
	}
	good := freezes(t)
	runs("typed and saved", good)

	// It was saved before: the old record is used, and nothing but the link is spent.
	reused := good
	reused.place = []sqlStep{rowOf("WalletPayeePlace", "B7", int32(0)), storedTarget(t, 1, "USD_ABA", "****6789", payeeContent)}
	reused.held = []sqlStep{rowOf("WalletPayeeNow", false, true, true)}
	reused.saved = good.saved[:1]
	runs("saved before", reused)

	e.Content.Save, e.Token = false, nil
	once := good
	once.link, once.place, once.saved = nil, nil, good.saved[1:]
	runs("typed for once", once)

	e = orderEntry()
	e.Content.Save, e.Token, e.Content.Payee, e.Content.Target, e.Typed = false, nil, "B7", payees.Content{}, payees.Entry{}
	named := good
	named.link, named.place, named.saved = nil, nil, nil
	named.named = []sqlStep{storedTarget(t, 1, "USD_ABA", "****6789", payeeContent)}
	named.held = []sqlStep{rowOf("WalletPayeeNow", false, true, true)}
	named.share = []sqlStep{countOf("TakeWithdrawQuota", 1)}
	runs("by itself", named)
	wire := payeeContent
	wire.Target = payees.Target{Rail: "USD_SWIFT", Number: "0123"}
	swift := named
	swift.named = []sqlStep{storedTarget(t, 1, "USD_SWIFT", "****0123", wire)}
	e.Content.Bearer = "OUR"
	runs("by wire", swift)
	e.Content.Bearer = ""
	coins := payeeContent
	coins.Target = payees.Target{Rail: "TRC20", Number: "Tsomewhere"}
	chain := named
	chain.named, chain.ours, chain.share = []sqlStep{storedTarget(t, 1, "TRC20", "Tsomewhere", coins)}, []sqlStep{rowOf("OwnWalletAddress", true)}, nil
	runs("to ourselves", chain)

	event := countOf("AddWalletEvent", 1)
	refused := func(name string, steps []sqlStep, want error) {
		t.Helper()
		numberedPath(t, name, 3, append(slices.Clone(steps), event), want, add)
		if got.ID != "" {
			t.Error(name, "an order all the same")
		}
	}
	upTo := func(f freezing, cut string, last ...sqlStep) []sqlStep {
		all := f.before()
		at := slices.IndexFunc(all, func(k sqlStep) bool { return k.name == cut })
		return append(slices.Clone(all[:at]), last...)
	}
	missing := upTo(named, "WithdrawalPayee", sqlError("WithdrawalPayee", pgx.ErrNoRows))
	refused("no such target", missing, walletauth.ErrMissing)
	refused("a bank without who pays it", upTo(swift, "WithdrawalPayee", swift.named...), walletauth.ErrInvalid)
	e.Content.Bearer = "SHA"
	refused("a rail that knows no such question", upTo(named, "WithdrawalPayee", named.named...), walletauth.ErrInvalid)
	e.Content.Bearer = ""
	refused("stopped", upTo(named, "WithdrawalsOpen", rowOf("WithdrawalsOpen", false)), withdrawals.ErrHalted)
	e.Rails = map[string]bool{"SOL": true}
	refused("no provider", upTo(named, "WithdrawalPayee", named.named...), withdrawals.ErrHalted)
	e.Rails = orderEntry().Rails
	refused("no fees", upTo(named, "WithdrawalTerms", sqlError("WithdrawalTerms", pgx.ErrNoRows)), withdrawals.ErrHalted)
	refused("other fees", upTo(named, "WithdrawalTerms", rowOf("WithdrawalTerms", int64(8), "2.5", "0", "10", "1000")), withdrawals.ErrFeeChanged)
	refused("too little", upTo(named, "WithdrawalTerms", rowOf("WithdrawalTerms", int64(7), "2.5", "0", "100.01", "1000")), walletauth.Refusal{Code: "AMOUNT_BELOW_MINIMUM", Limit: "100.01", Currency: "USD"})
	refused("deleted meanwhile", upTo(named, "WalletPayeeNow", rowOf("WalletPayeeNow", true, true, true)), walletauth.ErrMissing)
	refused("closed by the staff", upTo(named, "HoldWalletPlace", placeIs(t, true, 9)...), payees.ErrTarget)
	refused("suspended meanwhile", upTo(named, "HoldWalletAccount", rowOf("HoldWalletAccount", "SUSPENDED")), errSuspended)
	refused("owing", upTo(named, "WalletOwes", rowOf("WalletOwes", true)), withdrawals.ErrOwing)
	refused("no account for the frozen", upTo(named, "WithdrawalAccounts", rowOf("WithdrawalAccounts", "wallet:w1", "")), withdrawals.ErrBalance)
	refused("no account for the rest", upTo(named, "WithdrawalAccounts", rowOf("WithdrawalAccounts", "", "wallet:w1:frozen")), withdrawals.ErrBalance)
	refused("one step too little", upTo(named, "AvailableBalance", rowOf("AvailableBalance", "99.99")), withdrawals.ErrBalance)

	out := textLog(t)
	nobody := slices.Clone(good.limits)
	nobody[0] = rowOf("WithdrawLimitsNow", int64(0), "0", "0", "0", "0", int32(0))
	unlimited := named
	unlimited.limits, unlimited.share = nobody, nil
	runs("without limits", unlimited)
	if !strings.Contains(out.String(), "没有发布自动放行额度，提现一律转人工 currency=USD\n") {
		t.Error("nobody hears that there are no limits", out)
	}
	refused("a closed place that cannot be compared", upTo(named, "HoldWalletPlace", placeIs(t, false, 9)...), walletauth.ErrUnavailable)
	if !strings.Contains(out.String(), "密钥版本读不到 what=\"closed targets\" record=\"\" version=9\n") {
		t.Error("nobody hears of the key", out)
	}
	for name, c := range map[string]struct {
		steps []sqlStep
		says  string
	}{
		"a target without its key": {upTo(named, "WithdrawalPayee", storedTarget(t, 9, "USD_ABA", "****6789", payeeContent)), "收款方式所用的密钥版本读不到 what=withdrawal record=B7 version=9"},
		"a target of another row":  {upTo(named, "WithdrawalPayee", rowOf("WithdrawalPayee", "USD_ABA", "****0000", named.named[0].values[2], int32(1))), "收款方式的密文打不开 what=withdrawal record=B7 version=1"},
		"no limit":                 {upTo(named, "WithdrawLimitsNow", rowOf("WithdrawLimitsNow", int64(3), "x", "0", "0", "0", int32(0)), good.limits[1], good.limits[2]), ""},
		"no balance":               {upTo(named, "AvailableBalance", rowOf("AvailableBalance", "x")), ""},
	} {
		if err := walletRun(t, c.steps, nil, add); err != walletauth.ErrUnavailable || !strings.Contains(out.String(), c.says) {
			t.Error(name, err, out)
		}
	}

	e = orderEntry()
	soon := stamp(walletAt.Add(time.Hour))
	numberedPath(t, "no looks at links left", 3, append(slices.Clone(good.who), further(soon), further(notLocked)), walletauth.Limited(soon.Time), add)
	refused("no link", slices.Concat(good.who, good.link[:2], []sqlStep{rowOf("WalletTargetToken", "")}, counted(notLocked, false), counted(notLocked, false)), walletauth.ErrToken)
	refused("used code", append(slices.Clone(good.who[:4]), rowOf("WalletCodeFresh", false)), walletauth.ErrCode)
	refused("typed, and closed by the staff", upTo(good, "HoldWalletPlace", placeIs(t, true, 0)...), payees.ErrTarget)
	{
		old := payeeContent
		old.Full = ports.NewSecret("another name")
		refused("saved with another name", upTo(good, "WalletPayeePlace", reused.place[0], storedTarget(t, 1, "USD_ABA", "****6789", old), good.limits[0], good.limits[1], good.limits[2], good.targets[0], good.targets[1]), payees.ErrSaved)
		// Whoever has the target that was closed, the name does not count any more.
		closed := placeIs(t, true, 0)
		refused("saved with another name, and closed", upTo(good, "WalletPayeePlace", reused.place[0], storedTarget(t, 1, "USD_ABA", "****6789", old), good.limits[0], good.limits[1], good.limits[2], closed[0], closed[1]), payees.ErrTarget)
	}
	e.Typed.Wrong = payees.ErrTarget
	refused("no such place", upTo(good, "WalletPayeePlace"), payees.ErrTarget)
	e = orderEntry()

	row := orderRow(t, 1, e.Content)
	again := []sqlStep{good.who[0], good.who[1], row, further(notLocked), further(notLocked)}
	proof.Refusal, proof.Reason = walletauth.ErrCode, "BAD_CODE"
	numberedPath(t, "again", len(again), again, nil, add)
	if err := walletRun(t, again, nil, add); err != nil || !found {
		t.Error("again", found, err)
	}
	isOrder(t, "again", got)
	refused("wrong code", good.who[:4], walletauth.ErrCode)
	proof = walletauth.Proof{Refusal: walletauth.Limited(soon.Time)}
	numberedPath(t, "no looks at secrets left", 3, good.who[:4], walletauth.Limited(soon.Time), add)
	proof = payeeProof

	// What the writes find takes everything back.
	for name, c := range map[string]struct {
		at   int
		want error
	}{"code": {0, walletauth.ErrCode}, "link": {1, walletauth.ErrToken}} {
		late := slices.Concat(good.before(), good.writes()[:c.at], []sqlStep{countOf(good.writes()[c.at].name, 0)})
		for _, trace := range []sqlStep{event, sqlError("AddWalletEvent", io.EOF)} {
			if err := walletRun(t, append(slices.Clone(late), trace), nil, add); err != c.want || got.ID != "" {
				t.Error(name, "was used meanwhile", err)
			}
		}
	}
	clash := &pgconn.PgError{Code: "23505", ConstraintName: "wallet_withdrawal_request"}
	if err := walletRun(t, slices.Concat(good.before(), good.spent, good.saved, good.booked[:3], []sqlStep{sqlError("AddWalletWithdrawal", clash)}), nil, add); err != walletauth.ErrUnknown {
		t.Error("the number was taken meanwhile", err)
	}
}

// Nothing that a customer has typed is stored in the open, and one text opens nowhere else.
func TestWalletOrderSeal(t *testing.T) {
	s := authFor(t, nil)
	c := orderEntry().Content
	sealed := s.vault.review.seal(orderPlace("issuer", "W1", "W-1"), c.Bytes())
	raw, err := s.vault.review.unseal(1, orderPlace("issuer", "W1", "W-1"), sealed)
	if err != nil {
		t.Fatal(err)
	}
	if back, err := withdrawals.ReadContent(raw); err != nil || back != c {
		t.Error("another text", err)
	}
	for name, at := range map[string][]byte{"entity": orderPlace("other", "W1", "W-1"), "account": orderPlace("issuer", "W2", "W-1"), "order": orderPlace("issuer", "W1", "W-2")} {
		if _, err := s.vault.review.unseal(1, at, sealed); err == nil {
			t.Error("opens for another", name)
		}
	}
	if _, err := s.vault.unseal(1, orderPlace("issuer", "W1", "W-1"), sealed); err == nil {
		t.Error("opens with the keys of the wallet")
	}
	key := s.vault.keys[1].digest
	mine := orderIntent(key, "issuer", "W1", c)
	for name, other := range map[string][]byte{"entity": orderIntent(key, "other", "W1", c), "account": orderIntent(key, "issuer", "W2", c), "key": orderIntent(s.vault.keys[2].digest, "issuer", "W1", c)} {
		if slices.Equal(mine, other) {
			t.Error("the same intent for another", name)
		}
	}
}

// Whoever reviews an order reads the whole target from it, also when the customer has only
// named one that may be deleted since.
func TestWalletOrderKeeps(t *testing.T) {
	e := orderEntry()
	e.Content.Save, e.Token, e.Content.Payee, e.Content.Target, e.Typed = false, nil, "B7", payees.Content{}, payees.Entry{}
	f := freezes(t)
	f.link, f.place, f.saved = nil, nil, nil
	f.named, f.held, f.share = []sqlStep{storedTarget(t, 1, "USD_ABA", "****6789", payeeContent)}, []sqlStep{rowOf("WalletPayeeNow", false, true, true)}, []sqlStep{countOf("TakeWithdrawQuota", 1)}
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: f.all(), heard: map[string][]any{"AddWalletWithdrawal": nil}}
	for _, k := range f.all() {
		tx.steps = append(tx.steps, k.step)
	}
	s := authFor(t, tx)
	if _, _, err := s.AddWithdrawal(t.Context(), walletWho, payeeOwner, e, payeeProof); err != nil {
		t.Fatal(err)
	}
	said, sealed := false, false
	for _, arg := range tx.heard["AddWalletWithdrawal"] {
		text, _ := arg.([]byte)
		said = said || slices.Equal(text, orderIntent(s.vault.keys[1].digest, "issuer", "W1", e.Content))
		if raw, err := s.vault.review.unseal(1, orderPlace("issuer", "W1", "W-1"), text); err == nil {
			back, err := withdrawals.ReadContent(raw)
			sealed = err == nil && back.Payee == "B7" && back.Contact == "ann@example.test" && back.Target == payeeContent
		}
	}
	if !said || !sealed {
		t.Error("the order does not say what was asked for", said, sealed)
	}
}

func TestWithdrawalBlocks(t *testing.T) {
	var got []string
	use := withdrawals.ToSend
	look := func(s *WalletAuth) error {
		return s.store.WithinFacts(t.Context(), func(f *Facts) (err error) {
			got, err = f.WithdrawalBlocks(t.Context(), "issuer", "W-1", use)
			return err
		})
	}
	hold := countOf("LockWalletPolicy", 1)
	bound := countOf("BoundTransaction", 1)
	target := func(version int32) sqlStep {
		return rowOf("WithdrawalTarget", "W1", "B1", []byte("place"), version)
	}
	steps := func(revoked bool, status string, halted, owes, cooling bool) []sqlStep {
		digests, unreadable := [][]byte(nil), int32(0)
		if revoked {
			digests, unreadable = [][]byte{[]byte("place")}, 1
		}
		return []sqlStep{bound, hold, target(2), countOf("HoldWalletPlace", 2), target(2), rowOf("WalletPlacesClosed", digests, unreadable), countOf("HoldWithdrawal", 1), rowOf("HoldWalletAccount", status), rowOf("WithdrawalHolds", halted, owes, cooling)}
	}
	for name, c := range map[string]struct {
		steps []sqlStep
		want  string
	}{
		"nothing":    {steps(false, "ACTIVE", false, false, false), ""},
		"everything": {steps(true, "SUSPENDED", true, true, true), "HALTED TARGET_REVOKED ACCOUNT_SUSPENDED OUTSTANDING_DUE SECURITY_COOLDOWN"},
		"stopped":    {steps(false, "ACTIVE", true, false, false), "HALTED"},
		"closed":     {steps(true, "ACTIVE", false, false, false), "TARGET_REVOKED"},
		"suspended":  {steps(false, "SUSPENDED", false, false, false), "ACCOUNT_SUSPENDED"},
		"owing":      {steps(false, "ACTIVE", false, true, false), "OUTSTANDING_DUE"},
		"cooling":    {steps(false, "ACTIVE", false, false, true), "SECURITY_COOLDOWN"},
	} {
		if err := walletRun(t, c.steps, nil, look); err != nil || strings.Join(got, " ") != c.want {
			t.Error(name, got, err)
		}
	}
	use = withdrawals.ToApprove
	all := append([]sqlStep{bound, hold}, steps(true, "ACTIVE", false, false, false)[1:]...)
	if err := walletRun(t, all, nil, look); err != nil || len(got) != 1 {
		t.Error("to approve", got, err)
	}
	for i, k := range all {
		if err := walletRun(t, append(slices.Clone(all[:i]), sqlError(k.name, io.EOF)), nil, look); !errors.Is(err, io.EOF) || got != nil {
			t.Error("a failure passes", k.name, got, err)
		}
	}
	// A closed target under another key might be this place. Nobody goes on by guessing, nor
	// with what was compared before the target itself got its next key.
	for says, last := range map[string][]sqlStep{
		"version=1\n": {target(2), rowOf("WalletPlacesClosed", [][]byte{[]byte("elsewhere")}, int32(1))},
		"version=3\n": {target(3), rowOf("WalletPlacesClosed", [][]byte{[]byte("place")}, int32(0))},
	} {
		out := textLog(t)
		if err := walletRun(t, append(slices.Clone(all[:5]), last...), nil, look); !errors.Is(err, errPlaceKeys) || got != nil || !strings.Contains(out.String(), "无法核对，须先完成换密钥 withdrawal=W-1 "+says) {
			t.Error("a target that cannot be compared passes", got, err, out)
		}
	}
}
