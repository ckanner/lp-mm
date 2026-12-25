//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type depositTx = *postgres.DepositTx

// The published contracts of USDT.
var usdtContracts = map[string]string{"TRC20": "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", "ERC20": "0xdac17f958d2ee523a2206206994597c13d831ec7", "SOL": "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB"}

// depositDesk is one process that writes down what the providers say. The first
// customer is Ada Example, and the second one Example Trading Ltd.
type depositDesk struct {
	*walletTables
	*deposits.Service[depositTx]
	books *postgres.Deposits
	inbox *postgres.Inbox
	keys  inboxKeys

	lock sync.Mutex
	told []string
}

func openDeposits(t *testing.T, contracts map[string]string) *depositDesk {
	t.Helper()
	d := openTables(t, "00043_wallet_recon")
	d.cashflows(t)
	d.verified(t, "u1", "INDIVIDUAL", "1", "ACTIVE", `{"digest":"d1","fields":{"firstName":"Ada","lastName":"Example"}}`)
	d.verified(t, "u2", "BUSINESS", "1", "ACTIVE", `{"digest":"d1","fields":{"companyName":"Example Trading Ltd"}}`)
	return d.deposits(t, newInboxKeys(), contracts)
}

// verified is a customer whose identity the provider has confirmed. The content is
// sealed from the written rule, as in the tests of the keys.
func (d *walletTables) verified(t *testing.T, uid, applicant, version, status, content string) {
	t.Helper()
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	place := ports.Canonical("kyc_applications", "payload", "issuer", uid, "app-"+uid, version, applicant, "3").Reveal()
	sealed := "'\\x" + hex.EncodeToString(paperSeal(t, 1).Seal(nonce, nonce, []byte(content), []byte(place))) + "'"
	owners := map[string]string{"INDIVIDUAL": "0", "BUSINESS": "1"}[applicant]
	purpose := "OPENING"
	if version != "1" {
		purpose = "RENEWAL"
	}
	d.past(t, strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose,status,submitted_at)", 1)+"'app-"+uid+"',"+version+",'"+uid+"','"+applicant+"','sub"+version+"',1,#x#,1,"+sealed+",1,"+owners+",1,3,'"+
		purpose+"','"+status+"',now()+"+version+"*interval '1 second')")
}

func (d *walletTables) deposits(t *testing.T, keys inboxKeys, contracts map[string]string) *depositDesk {
	t.Helper()
	return (&depositDesk{walletTables: d, keys: keys}).on(t, inboxPool(t, d.cfg.RuntimeParams["search_path"]), contracts)
}

// on uses a pool that belongs to the process alone.
func (d *depositDesk) on(t *testing.T, pool postgres.Beginner, contracts map[string]string) *depositDesk {
	t.Helper()
	out := &depositDesk{walletTables: d.walletTables, keys: d.keys}
	vault, err := postgres.NewWalletVault(walletKey(1))
	requireOK(t, err)
	store := postgres.New(pool)
	out.books, err = postgres.NewDeposits(store, "issuer", vault)
	requireOK(t, err)
	out.inbox, err = postgres.NewInbox(store, "issuer", d.keys.vault(t, 1), quick)
	requireOK(t, err)
	out.Service, err = deposits.New(out.books, "SIMULATED", d.keys.sealer(t, 1), out.hear, inbox.Retry{Limit: 2, First: time.Minute, Max: time.Hour, Lease: time.Minute}, contracts)
	requireOK(t, err)
	return out
}

func (d *depositDesk) hear(_ context.Context, i inbox.Incident) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.told = append(d.told, string(i.Kind)+" "+i.Subject)
}

// news gives the alarms since the last call.
func (d *depositDesk) news() []string {
	d.lock.Lock()
	defer d.lock.Unlock()
	out := d.told
	d.told = nil
	return out
}

func depositValue(text string) amount.Decimal {
	out, err := amount.Parse(text, 18)
	if err != nil {
		panic(err)
	}
	return out
}

// coin is a transfer of USDT that nothing is wrong with, and wire a payment.
func coin(account, network, tx, value string) ports.Transfer {
	return ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "pool", Asset: "USDT", Network: network, ExternalTxID: tx}, Kind: ports.Deposit, Status: ports.Booked,
		Amount: depositValue(value), Counterparty: ports.NewSecret("sender-of-" + tx), Destination: walletReceivers[account+"/"+network], Contract: usdtContracts[network], Risk: ports.RiskClear, Confirmations: 3,
		At: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)}
}

func wire(account, tx, value, payer string) ports.Transfer {
	return ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "bank-1", Asset: "USD", Network: "USD_ABA", ExternalTxID: tx}, Kind: ports.Deposit, Status: ports.Booked,
		Amount: depositValue(value), Counterparty: ports.NewSecret(payer), Destination: "acct-" + account, Risk: ports.RiskClear, At: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)}
}

func accountOf(t ports.Transfer) deposits.Account {
	provider := "cobo"
	if t.ID.Asset == "USD" {
		provider = "bank"
	}
	return deposits.Account{Provider: provider, Environment: t.ID.Env, Number: t.ID.ProviderAccount}
}

// lists takes the transfer from a statement.
func (d *depositDesk) lists(t *testing.T, transfers ...ports.Transfer) {
	t.Helper()
	for _, x := range transfers {
		requireOK(t, d.Line(t.Context(), accountOf(x), "page-1", x))
	}
}

// question gives the one about the transfer to a worker, whenever it was due.
func (d *depositDesk) question(t *testing.T, x ports.Transfer) inbox.Question {
	t.Helper()
	d.past(t, "UPDATE channel_lookups SET due_at=now()-interval '1 second',asked_at=asked_at-interval '1 minute',claimed_until=NULL,claimed_by=NULL WHERE ended_at IS NULL AND reference='"+x.ID.Key()+"'")
	q, found, err := d.inbox.Question(t.Context(), "w1", postgres.Wanted{Provider: accountOf(x).Provider, Environment: "SIMULATED", Kind: ports.EventTransfer}, time.Minute)
	requireOK(t, err)
	if !found || q.Reference != x.ID.Key() || q.Transfer != x.ID {
		t.Fatal("no question about", x.ID, q)
	}
	return q
}

// says answers the question about the transfer.
func (d *depositDesk) says(t *testing.T, x ports.Transfer) {
	t.Helper()
	requireOK(t, d.Answer(t.Context(), d.question(t, x), x, nil))
}

// depositState is everything that can be seen of the deposit of a transfer: the
// deposit, its events, what is booked, and whether somebody will ask again.
const depositState = `SELECT coalesce((SELECT concat_ws(' ',d.status,coalesce(d.wallet_account_id,'-'),coalesce(d.kyt_result,'-'),coalesce(d.name_result,'-'),
 coalesce(d.confirmations||'/'||d.required_confirmations||'/v'||coalesce(d.policy_version,0),'-'),d.hold_reasons::text,
 (SELECT string_agg(v.to_status,'>' ORDER BY v.revision) FROM wallet_deposit_events v WHERE v.deposit_id=d.deposit_id),
 coalesce((SELECT string_agg(j.event_kind||':'||e.side||':'||e.account_key||':'||trim_scale(e.amount),',' ORDER BY e.line_no) FROM journals j JOIN entries e ON e.journal_id=j.id WHERE j.reference=d.deposit_id),'-'))
 FROM wallet_deposits d WHERE d.transfer_id=$1),CASE WHEN EXISTS (SELECT FROM channel_transfers WHERE transfer_id=$1) THEN 'LISTED' ELSE 'NOTHING' END)
 ||coalesce((SELECT CASE WHEN recorded THEN ' ASKED' ELSE ' ASKED ONCE' END FROM channel_lookups WHERE reference=$1 AND ended_at IS NULL),'')`

func (d *depositDesk) stands(t *testing.T, x ports.Transfer, want string) {
	t.Helper()
	var got string
	requireOK(t, d.b.QueryRow(t.Context(), depositState, x.ID.Key()).Scan(&got))
	if got != want {
		t.Fatalf("%s\n got %s\nwant %s", x.ID.ExternalTxID, got, want)
	}
}

// cases lists what a person has to look at about the transfer.
func (d *depositDesk) cases(t *testing.T, x ports.Transfer, want string) {
	t.Helper()
	var got string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT coalesce(string_agg(kind||'*'||seen,' ' ORDER BY case_id),'') FROM channel_cases WHERE subject LIKE '%:'||$1", x.ID.Key()).Scan(&got))
	if got != want {
		t.Fatalf("%s: cases %q instead of %q", x.ID.ExternalTxID, got, want)
	}
}

// Money that nothing is wrong with is credited once, with what has arrived and in the
// pool of its own network. What comes again changes nothing.
func TestWalletDepositsCredited(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	d.run(t, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('issuer','wallet:vault:ERC20','CUSTODY','pool','hot_vault:ERC20','USDT','WALLET')",
		cryptoAddress+"'w1','SOL','"+solAddress+"','cobo','x9')")
	tron, ether, sol := coin("w1", "TRC20", "aa1", "100.000001"), coin("w1", "ERC20", "AA2", "7"), coin("w1", "SOL", "AbC3", "9")
	sol.Destination = solAddress
	tron.Deducted = depositValue("2")
	// The same address and the same token in another spelling.
	ether.Destination, ether.Contract = ethAddress, "0xDAC17F958D2ee523a2206206994597C13D831ec7"
	bank, firm := wire("w1", "W1", "50.25", " ada   EXAMPLE"), wire("w2", "W2", "3", "Example Trading Ltd")
	d.lists(t, tron, ether, sol, bank, firm)
	// The published minimum is only shown to the customer. Whatever arrives is his.
	small := coin("w1", "TRC20", "aa3", "0.000001")
	d.lists(t, small)
	expect(t, d.b, "(SELECT minimum=1 FROM wallet_deposit_policies WHERE network='TRC20')")
	d.stands(t, small, creditedAs("0.000001"))
	want := map[string]string{
		tron.ID.Key():  "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:100.000001,WALLET_DEPOSIT:C:wallet:w1:100.000001",
		ether.ID.Key(): "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:ERC20:7,WALLET_DEPOSIT:C:wallet:w1:7",
		sol.ID.Key():   "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:SOL:9,WALLET_DEPOSIT:C:wallet:w1:9",
		bank.ID.Key():  "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:50.25,WALLET_DEPOSIT:C:wallet:w1:50.25",
		firm.ID.Key():  "AVAILABLE w2 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:3,WALLET_DEPOSIT:C:wallet:w2:3",
	}
	for _, x := range []ports.Transfer{tron, ether, sol, bank, firm} {
		d.stands(t, x, want[x.ID.Key()])
	}
	// What was withheld on the way is kept as evidence only.
	expect(t, d.b, "(SELECT deducted=2 AND source_channel='STATEMENT' AND source_reference='page-1' FROM channel_transfers WHERE external_tx_id='aa1')")
	before := d.facts(t)
	ether.ID.ExternalTxID = "aa2"
	d.lists(t, tron, ether, sol, bank, firm)
	if d.facts(t) != before {
		t.Fatal("something was written again")
	}
	// Three movements of one transaction are three deposits.
	many := []ports.Transfer{coin("w1", "TRC20", "aa4", "1"), coin("w1", "TRC20", "aa4", "1"), coin("w2", "TRC20", "aa4", "1")}
	many[1].ID.LineIndex, many[2].ID.LineIndex = 1, 2
	d.lists(t, many...)
	expect(t, d.b, "(SELECT count(*)=3 AND count(DISTINCT d.journal_id)=3 AND bool_and(d.status='AVAILABLE') FROM wallet_deposits d JOIN channel_transfers t USING(transfer_id) WHERE t.external_tx_id='aa4')")
	if told := d.news(); told != nil {
		t.Fatal("nothing to tell", told)
	}
	// Nobody reads the payer in the table, and it opens with the keys for payers.
	var sealed []byte
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT counterparty_cipher FROM channel_transfers WHERE external_tx_id='W1'").Scan(&sealed))
	place := ports.Canonical("channel_transfers", "counterparty", "issuer", bank.ID.Key()).Reveal()
	if name, err := labelSeal(t, 1, "octoport-payout-review/v1").Open(nil, sealed[:12], sealed[12:], []byte(place)); err != nil || string(name) != " ada   EXAMPLE" {
		t.Fatal("the payer does not open", err)
	}
}

// Every reason keeps the money from the customer, and all that apply are written down.
func TestWalletDepositsHeld(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	held := func(account, kyt, name, final, reasons, pool, owner, value string) string {
		return "COMPLIANCE_HOLD " + account + " " + kyt + " " + name + " " + final + " {" + reasons + "} OBSERVED>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:" + pool + ":" + value + ",WALLET_DEPOSIT_HOLD:C:wallet:" + owner + ":" + value
	}
	risky, stranger, nobody, foreign := coin("w1", "TRC20", "b1", "5"), coin("w1", "TRC20", "b2", "5"), coin("w1", "TRC20", "b3", "5"), wire("w1", "B4", "5", "Eve Example")
	risky.Risk, stranger.Destination, nobody.Destination, foreign.Risk = ports.RiskHigh, "TNobody99999999999999999999999999", "", ports.RiskHigh
	strangers := wire("w9", "B5", "5", "Ada Example")
	d.lists(t, risky, stranger, nobody, foreign, strangers)
	d.stands(t, risky, held("w1", "HIGH_RISK", "-", "3/3/v1", "HIGH_RISK", "vault", "w1:hold", "5"))
	d.stands(t, stranger, held("-", "PASSED", "-", "3/3/v1", "UNMATCHED", "vault", "nobody", "5"))
	d.stands(t, nobody, held("-", "PASSED", "-", "3/3/v1", "UNMATCHED", "vault", "nobody", "5"))
	d.stands(t, foreign, held("w1", "HIGH_RISK", "MISMATCHED", "0/0/v0", "MISMATCHED,HIGH_RISK", "bank", "w1:hold", "5"))
	d.stands(t, strangers, held("-", "PASSED", "-", "0/0/v0", "UNMATCHED", "bank", "nobody", "5"))
	expect(t, d.b, "(SELECT destination_missing='NOT_REPORTED' FROM channel_transfers WHERE external_tx_id='b3')")

	d.run(t, "UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va2'")
	closed := wire("w2", "B6", "5", "Example Trading Ltd")
	d.run(t, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
	suspended, all := coin("w1", "TRC20", "b7", "5"), wire("w1", "B8", "5", "Eve")
	all.Risk = ports.RiskHigh
	d.lists(t, closed, suspended, all)
	d.stands(t, closed, held("w2", "PASSED", "MATCHED", "0/0/v0", "ACCOUNT_NOT_ACTIVE", "bank", "w2:hold", "5"))
	d.stands(t, suspended, held("w1", "PASSED", "-", "3/3/v1", "ACCOUNT_NOT_ACTIVE", "vault", "w1:hold", "5"))
	d.stands(t, all, held("w1", "HIGH_RISK", "MISMATCHED", "0/0/v0", "ACCOUNT_NOT_ACTIVE,MISMATCHED,HIGH_RISK", "bank", "w1:hold", "5"))
	// Nobody can use any of it.
	expect(t, d.b, "(SELECT bool_and(balance=0) FROM ledger_accounts WHERE account_key IN ('wallet:w1','wallet:w2') AND currency='USD')")
	// The last verified name counts, not the first one and not one that was refused.
	d.run(t, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")
	d.verified(t, "u1", "INDIVIDUAL", "2", "RENEWED", `{"digest":"d1","fields":{"firstName":"Ada","middleName":"M.","lastName":"Lovelace"}}`)
	d.verified(t, "u1", "INDIVIDUAL", "3", "REJECTED_KYC_VENDOR", `{"digest":"d1","fields":{"firstName":"Eve","lastName":"Example"}}`)
	now, then := wire("w1", "B9", "5", "ADA M. LOVELACE"), wire("w1", "B10", "5", "Eve Example")
	d.lists(t, now, then)
	d.stands(t, now, "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5")
	d.stands(t, then, held("w1", "PASSED", "MISMATCHED", "0/0/v0", "MISMATCHED", "bank", "w1:hold", "5"))
}

// What is missing never counts as passed. The money waits, somebody asks for it, and
// whatever comes last decides.
func TestWalletDepositsWaiting(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	const credited = "WALLET_DEPOSIT:D:wallet:vault:5,WALLET_DEPOSIT:C:wallet:w1:5"
	// Neither enough confirmations nor a screening. The count may even fall.
	x := coin("w1", "TRC20", "c1", "5")
	x.Confirmations, x.Risk = 2, ports.Unscreened
	d.lists(t, x)
	d.stands(t, x, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	expect(t, d.b, "(SELECT status='CONFIRMING' FROM wallet_deposits d JOIN channel_transfers t USING(transfer_id) WHERE t.external_tx_id='c1') AND (SELECT due_at>now()+interval '30 seconds' AND triggers=0 AND external_tx_id='c1' FROM channel_lookups)")
	before := d.facts(t)
	x.Confirmations = 1
	d.lists(t, x)
	if d.facts(t) != before {
		t.Fatal("a lower count was written down")
	}
	x.Status, x.Confirmations = ports.Confirming, 9 // The provider does not call it final.
	d.says(t, x)
	d.stands(t, x, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	x.Status, x.Confirmations = ports.Booked, 4
	d.says(t, x)
	d.stands(t, x, "KYT_PENDING w1 - - 4/3/v1 {} OBSERVED>CONFIRMING>KYT_PENDING - ASKED")
	expect(t, d.b, "(SELECT source_reference=(SELECT lookup_id||':2' FROM channel_lookups) FROM wallet_deposit_events WHERE to_status='KYT_PENDING' AND deposit_id<>'d1')")
	x.Risk = ports.RiskClear
	d.says(t, x)
	d.stands(t, x, "AVAILABLE w1 PASSED - 4/3/v1 {} OBSERVED>CONFIRMING>KYT_PENDING>AVAILABLE "+credited)
	expect(t, d.b, "(SELECT result='FINAL' AND attempts=3 FROM channel_lookups)")

	// A wire without a payer, or without a screening. Each of them may come later.
	const wired = "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5"
	w, v := wire("w1", "C2", "5", ""), wire("w1", "C7", "5", "Ada Example")
	v.Risk = ports.Unscreened
	d.lists(t, w, v)
	d.stands(t, w, "KYT_PENDING w1 - - 0/0/v0 {} OBSERVED>KYT_PENDING - ASKED")
	d.stands(t, v, "KYT_PENDING w1 - - 0/0/v0 {} OBSERVED>KYT_PENDING - ASKED")
	w.Counterparty, w.Risk = v.Counterparty, ports.Unscreened
	v.Counterparty, v.Risk = ports.Secret{}, ports.RiskClear
	d.says(t, w)
	d.says(t, v)
	d.stands(t, w, wired)
	d.stands(t, v, wired)

	// On hold it is asked about until it has been screened.
	h := coin("w1", "TRC20", "c3", "5")
	h.Destination, h.Risk = "", ports.Unscreened
	d.lists(t, h)
	hold := "WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:nobody:5"
	d.stands(t, h, "COMPLIANCE_HOLD - - - 3/3/v1 {UNMATCHED} OBSERVED>KYT_PENDING>COMPLIANCE_HOLD "+hold+" ASKED")
	d.says(t, h)
	d.stands(t, h, "COMPLIANCE_HOLD - - - 3/3/v1 {UNMATCHED} OBSERVED>KYT_PENDING>COMPLIANCE_HOLD "+hold+" ASKED")
	h.Risk = ports.RiskHigh
	d.says(t, h)
	d.stands(t, h, "COMPLIANCE_HOLD - HIGH_RISK - 3/3/v1 {UNMATCHED,HIGH_RISK} OBSERVED>KYT_PENDING>COMPLIANCE_HOLD>COMPLIANCE_HOLD>COMPLIANCE_HOLD "+hold)

	// Without a policy, or without a contract, a chain stays shut. Nothing is lost.
	d.news()
	d.past(t, "DELETE FROM wallet_deposit_policies WHERE network='ERC20'")
	p := coin("w1", "ERC20", "c4", "5")
	d.lists(t, p)
	d.stands(t, p, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	if told := d.news(); !slices.Equal(told, []string{"DEPOSIT_POLICY_MISSING ERC20"}) {
		t.Fatal("told", told)
	}
	shut := d.deposits(t, d.keys, map[string]string{"ERC20": usdtContracts["ERC20"]})
	n := coin("w1", "TRC20", "c5", "5")
	requireOK(t, shut.Line(t.Context(), accountOf(n), "page-1", n))
	shut.stands(t, n, "NOTHING ASKED")
	if told := shut.news(); !slices.Equal(told, []string{"TOKEN_CONTRACT_MISSING TRC20"}) {
		t.Fatal("told", told)
	}
	d.says(t, n)
	d.stands(t, n, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE "+credited)

	// A stricter policy counts from now on, and only for what is not final yet.
	d.run(t, strings.NewReplacer("n,1,'PROVIDER_AND_COUNT',3", "n,2,'PROVIDER_AND_COUNT',5", "ARRAY['ERC20','TRC20','SOL']", "ARRAY['TRC20']").Replace(depositPolicies))
	s := coin("w1", "TRC20", "c8", "5")
	d.lists(t, n, s)
	d.stands(t, n, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE "+credited)
	d.stands(t, s, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	s.Confirmations = 5
	d.says(t, s)
	d.stands(t, s, "AVAILABLE w1 PASSED - 5/5/v2 {} OBSERVED>CONFIRMING>KYT_PENDING>AVAILABLE "+credited)

	// The virtual account is opened while the wire is still on its way.
	late := wire("w3", "C6", "5", "Ada Example")
	late.Status = ports.Confirming
	d.lists(t, late)
	d.stands(t, late, "CONFIRMING - - - - {} OBSERVED>CONFIRMING - ASKED")
	d.run(t, "UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va1'", virtualAccount+"'va3','w1','USD','bank','acct-w3',~va3~,1,#va3#,'0003')")
	d.lists(t, late)
	d.stands(t, late, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING>CONFIRMING - ASKED")
	late.Status = ports.Booked
	d.says(t, late)
	d.stands(t, late, "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5")
}

// A contradiction keeps the money from the customer, whichever report came first. The
// first one stays, and one report has one case.
func TestWalletDepositsContradicted(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	held := func(reason string) string {
		return "COMPLIANCE_HOLD w1 - - 3/3/v1 {" + reason + "} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5"
	}
	for i, risks := range [][2]ports.Risk{{ports.RiskClear, ports.RiskHigh}, {ports.RiskHigh, ports.RiskClear}} {
		x := coin("w1", "TRC20", fmt.Sprint("d", i), "5")
		x.Status, x.Risk = ports.Confirming, risks[0]
		d.lists(t, x)
		x.Risk = risks[1]
		d.lists(t, x, x)
		x.Status = ports.Booked
		d.lists(t, x)
		d.cases(t, x, "SCREENING_DIVERGENT*3")
		d.stands(t, x, held("KYT_CONFLICT")+" ASKED")
		d.says(t, x)
		d.stands(t, x, held("KYT_CONFLICT"))
	}
	// Another amount. What it says about the risk is about other money.
	x := coin("w1", "TRC20", "d3", "5")
	x.Status, x.Risk = ports.Confirming, ports.Unscreened
	d.lists(t, x)
	d.news()
	other := x
	other.Amount, other.Risk, other.Status = depositValue("500"), ports.RiskClear, ports.Booked
	d.lists(t, other)
	if told := d.news(); !slices.Equal(told, []string{"CASE_OPENED TRANSFER_DIVERGENT/transfer:cobo:" + x.ID.Key()}) {
		t.Fatal("told", told)
	}
	d.stands(t, x, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	x.Status = ports.Booked
	d.says(t, x)
	d.stands(t, x, held("TRANSFER_CONFLICT")+" ASKED")
	expect(t, d.b, "(SELECT amount=5 FROM channel_transfers WHERE external_tx_id='d3')")
	// The evidence opens with the keys for cases and shows the other amount.
	var sealed []byte
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT evidence_cipher FROM channel_cases WHERE kind='TRANSFER_DIVERGENT'").Scan(&sealed))
	place := ports.Canonical("channel_cases", "evidence", "issuer", "TRANSFER_DIVERGENT", "transfer:cobo:"+x.ID.Key()).Reveal()
	if text, err := labelSeal(t, 1, "octoport-payout-review/v1").Open(nil, sealed[:12], sealed[12:], []byte(place)); err != nil || !strings.Contains(string(text), `"amount":"500"`) {
		t.Fatal("the evidence", err)
	}
	// A contradiction after the credit does not take it back by itself.
	late := coin("w1", "TRC20", "d4", "5")
	d.lists(t, late)
	late.Risk = ports.RiskHigh
	d.lists(t, late)
	d.cases(t, late, "SCREENING_DIVERGENT*1")
	d.stands(t, late, creditedAs("5"))
	// One wire under two networks is one deposit.
	aba, swift := wire("w1", "D5", "5", "Ada Example"), wire("w1", "D5", "5", "Ada Example")
	swift.ID.Network = "USD_SWIFT"
	d.lists(t, aba, swift, swift)
	d.cases(t, swift, "SECOND_SPELLING*2")
	d.stands(t, swift, "NOTHING")
	expect(t, d.b, "(SELECT count(*)=1 FROM channel_transfers WHERE external_tx_id='D5') AND (SELECT transfer_id=$1 FROM channel_cases WHERE kind='SECOND_SPELLING')", aba.ID.Key())
	// An answer about another line is not used, and the question of the deposit goes on.
	q := coin("w1", "TRC20", "d6", "5")
	q.Confirmations = 1
	d.lists(t, q)
	wrong := q
	wrong.ID.LineIndex, wrong.Confirmations = 1, 3
	requireOK(t, d.Answer(t.Context(), d.question(t, q), wrong, nil))
	d.stands(t, q, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	d.stands(t, wrong, "NOTHING")
	d.cases(t, q, "MISMATCHED_ANSWER*1")
	// What was taken back and is booked again does not come back by itself.
	r := coin("w1", "TRC20", "d7", "5")
	r.Confirmations = 1
	d.lists(t, r)
	var id string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT deposit_id FROM wallet_deposits WHERE transfer_id=$1", r.ID.Key()).Scan(&id))
	d.run(t, walletStep("deposit", id, "REVERSED", ""))
	r.Confirmations = 3
	d.lists(t, r)
	d.cases(t, r, "REBOOKED*1")
	d.stands(t, r, "REVERSED w1 - - - {} OBSERVED>CONFIRMING>REVERSED - ASKED")
	d.says(t, r)
	d.cases(t, r, "REBOOKED*2")
	d.stands(t, r, "REVERSED w1 - - - {} OBSERVED>CONFIRMING>REVERSED -")
}

// creditedAs is a coin that the first customer has got at once.
func creditedAs(value string) string {
	return "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:" + value + ",WALLET_DEPOSIT:C:wallet:w1:" + value
}

// Only a line that nobody can read is passed over. Whatever else the books refuse
// comes back to the caller, and nothing of it stays.
func TestWalletDepositsRefused(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	ctx := t.Context()
	bad := coin("w1", "TRC20", "e1", "5")
	bad.Status = "UNHEARD"
	d.lists(t, bad, bad)
	requireOK(t, d.Refuse(ctx, accountOf(bad), "page-2", ports.NewSecret("not a line")))
	expect(t, d.b, "(SELECT string_agg(subject||'*'||seen,' ' ORDER BY case_id)='line:cobo:pool*2 line:cobo:pool*1' AND bool_and(kind='BAD_LINE') FROM channel_cases)")
	if told := d.news(); !slices.Equal(told, []string{"CASE_OPENED BAD_LINE/line:cobo:pool", "CASE_OPENED BAD_LINE/line:cobo:pool"}) {
		t.Fatal("told", told)
	}
	refused := func(x ports.Transfer, want error) {
		t.Helper()
		before := d.facts(t)
		if err := d.Line(ctx, accountOf(x), "page-1", x); !errors.Is(err, want) {
			t.Fatal("refused with", err)
		}
		if d.facts(t) != before {
			t.Fatal("something stayed", x.ID.ExternalTxID)
		}
	}
	// Neither the pool of this network nor the hold of this customer is open.
	refused(coin("w1", "ERC20", "e2", "5"), postgres.ErrNoAccount)
	d.past(t, "DELETE FROM ledger_accounts WHERE account_key='wallet:w1:hold'")
	risky := coin("w1", "TRC20", "e3", "5")
	risky.Risk = ports.RiskHigh
	refused(risky, postgres.ErrNoAccount)
	stranger := coin("w1", "TRC20", "e4", "5")
	stranger.ID.ProviderAccount = "pool-9"
	refused(stranger, deposits.ErrUnregistered)
	// The same line as an answer: the question stays with whoever holds it.
	ether := coin("w1", "ERC20", "e5", "5")
	ether.Confirmations = 1
	d.lists(t, ether)
	q := d.question(t, ether)
	ether.Confirmations = 3
	before := d.facts(t)
	if err := d.Answer(ctx, q, ether, nil); !errors.Is(err, postgres.ErrNoAccount) || d.facts(t) != before {
		t.Fatal("half an answer", err)
	}
	if told := d.news(); told != nil {
		t.Fatal("told", told)
	}
}

// Money at a place of ours, coins of the chains and counterfeit tokens never become
// money of a customer.
func TestWalletDepositsOwn(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	d.run(t, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('issuer','wallet:cold','CUSTODY','pool','cold_vault:TRC20','USDT','WALLET')`,
		hotPlace, ownPlace+"'cold','TRC20','"+coldTron+"','USDT','COLD','wallet:cold')", ownBank+"'main','main-1','USD','BANK','wallet:bank')", ownPlace+"'gas','TRC20','"+hotTron+"','TRX','GAS','wallet:vault')")
	before := d.count(t, "wallet_deposits") + d.count(t, "journals")
	at := func(x ports.Transfer, tx, place string) ports.Transfer {
		x.ID.ExternalTxID, x.Destination = tx, place
		return x
	}
	hot, cold := at(coin("w1", "TRC20", "", "5"), "f1", hotTron), at(coin("w1", "TRC20", "", "5"), "f2", coldTron)
	aba, swift := at(wire("w1", "", "5", "Ada Example"), "F3", "main-1"), at(wire("w1", "", "5", "Ada Example"), "F4", "main-1")
	swift.ID.Network = "USD_SWIFT"
	gas := at(coin("w1", "TRC20", "", "1.000001"), "f5", hotTron)
	gas.ID.Asset, gas.Contract = "TRX", ""
	early := at(coin("w1", "TRC20", "", "5"), "f6", hotTron)
	early.Confirmations = 1
	d.lists(t, hot, cold, aba, swift, gas, early)
	d.stands(t, early, "NOTHING ASKED")
	early.Confirmations = 3
	d.says(t, early)
	for _, x := range []ports.Transfer{hot, cold, aba, swift, gas, early} {
		d.stands(t, x, "LISTED")
	}
	expect(t, d.b, "(SELECT string_agg(external_tx_id||':'||own_receiver_id,' ' ORDER BY external_tx_id COLLATE \"C\")='F3:main F4:main f1:hot f2:cold f5:gas f6:hot' FROM channel_transfers WHERE own_receiver_id IS NOT NULL)")
	if told := d.news(); len(told) != 6 || !strings.HasPrefix(told[0], "PLATFORM_UNCLAIMED ") {
		t.Fatal("told", told)
	}
	// A payment that nobody has ordered, and lines that belong to an order.
	paid, ordered, cost, back := hot, hot, gas, hot
	paid.ID.ExternalTxID, paid.Kind, paid.Destination, paid.Contract = "f7", ports.Payout, "", ""
	ordered.ID.ExternalTxID, ordered.Kind, ordered.PayoutID = "f8", ports.Payout, "P1"
	cost.ID.ExternalTxID, cost.Kind, cost.PayoutID = "f9", ports.ChannelCost, "P1"
	back.ID.ExternalTxID, back.Kind, back.PayoutID, back.Deducted = "fa", ports.PayoutReturn, "P1", depositValue("1")
	d.lists(t, paid, ordered, cost, back)
	for _, x := range []ports.Transfer{paid, ordered, cost, back} {
		d.stands(t, x, "LISTED")
	}
	// A place stays ours after its end, and what has arrived stays on the list.
	d.run(t, endPlace("hot"), endPlace("gas"))
	d.lists(t, at(hot, "fb", hotTron))
	list, err := d.books.Unclaimed(t.Context(), "", 100)
	requireOK(t, err)
	var got []string
	for _, m := range list {
		got = append(got, m.Kind+":"+m.Place+":"+m.Amount.String())
	}
	slices.Sort(got)
	if want := []string{"DEPOSIT:cold:5", "DEPOSIT:gas:1.000001", "DEPOSIT:hot:5", "DEPOSIT:hot:5", "DEPOSIT:hot:5", "DEPOSIT:main:5", "DEPOSIT:main:5", "PAYOUT::5"}; !slices.Equal(got, want) {
		t.Fatal("unclaimed", got)
	}
	// An asset that has no pool there waits for a registration.
	loose := at(gas, "fc", coldTron)
	d.lists(t, loose, loose)
	d.stands(t, loose, "NOTHING")
	d.cases(t, loose, "UNREGISTERED_ASSET*2")
	// Coins at the address of a customer or of nobody are written down with all digits.
	coins, ether := at(gas, "fd", walletReceivers["w1/TRC20"]), coin("w1", "ERC20", "fe", "0.000000000000000001")
	ether.ID.Asset, ether.Contract, ether.Destination = "ETH", "", "0x00000000000000000000000000000000000000cd"
	d.lists(t, coins, coins, ether)
	for _, x := range []ports.Transfer{coins, ether} {
		d.stands(t, x, "LISTED")
		d.cases(t, x, "NATIVE_TO_CUSTOMER*1")
	}
	expect(t, d.b, "(SELECT amount=0.000000000000000001 FROM channel_transfers WHERE external_tx_id='fe')")
	// Neither another contract nor none makes a label true.
	fake, none := coin("w1", "TRC20", "ff1", "5"), coin("w1", "TRC20", "ff2", "5")
	fake.Contract, none.Contract = "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj", ""
	d.lists(t, fake, none, none)
	d.stands(t, fake, "NOTHING")
	d.stands(t, none, "NOTHING")
	d.cases(t, none, "FAKE_TOKEN*2")
	if d.count(t, "wallet_deposits")+d.count(t, "journals") != before {
		t.Fatal("somebody was credited")
	}
	// What arrives at the address of a customer is his, whoever has sent it.
	ours := coin("w1", "TRC20", "ff3", "5")
	ours.Counterparty = ports.NewSecret(hotTron)
	d.lists(t, ours)
	d.stands(t, ours, creditedAs("5"))
	// The list of contracts was wrong. With the right one the same report counts,
	// after somebody has asked for another look.
	wrong := d.deposits(t, d.keys, map[string]string{"TRC20": fake.Contract})
	fixed := coin("w1", "TRC20", "ff4", "5")
	requireOK(t, wrong.Line(t.Context(), accountOf(fixed), "page-1", fixed))
	d.cases(t, fixed, "FAKE_TOKEN*1")
	subject := "transfer:cobo:" + fixed.ID.Key()
	d.run(t, proposeCase(subject, "RECHECK"), approveCase(subject), executeCase(subject, ""))
	requireOK(t, d.inbox.Within(t.Context(), func(ctx context.Context, x inboxTx) error {
		return x.Ask(ctx, inbox.Lookup{Provider: "cobo", Environment: "SIMULATED", Kind: ports.EventTransfer, Reference: fixed.ID.Key(), Transfer: fixed.ID, Recorded: true}, 0)
	}))
	d.says(t, fixed)
	d.stands(t, fixed, creditedAs("5"))
	// A question that has ended asks nothing. What waits again needs another one.
	again := coin("w1", "TRC20", "ff5", "5")
	again.Confirmations = 1
	requireOK(t, d.deposits(t, d.keys, nil).Line(t.Context(), accountOf(again), "page-1", again))
	d.stands(t, again, "NOTHING ASKED")
	requireOK(t, wrong.Answer(t.Context(), d.question(t, again), again, nil))
	d.stands(t, again, "NOTHING")
	d.lists(t, again)
	d.stands(t, again, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	// Once it was dismissed, the same report opens nothing any more.
	subject = "transfer:cobo:" + none.ID.Key()
	d.run(t, proposeCase(subject, "DISMISS"), approveCase(subject), executeCase(subject, ""))
	d.lists(t, none)
	d.cases(t, none, "FAKE_TOKEN*2")
}

// A message moves no money, whatever it says. It leads to a question if it is about
// us, and the answer counts.
func TestWalletDepositsMessages(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	d.run(t, hotPlace)
	ctx := t.Context()
	merger, err := inbox.NewMerger(d.keys.sealer(t, 1), func(context.Context, inboxTx, inbox.Change) (string, error) { return "", nil }, unheard)
	requireOK(t, err)
	rules, err := deposits.Rules[inboxTx](100)
	requireOK(t, err)
	s, err := inbox.New(d.inbox, merger, inbox.Listener[inboxTx]{Environment: "SIMULATED", Rules: rules})
	requireOK(t, err)
	n := 0
	hears := func(x ports.Transfer, screening bool, want inbox.Disposition) {
		t.Helper()
		n++
		raw := fmt.Append(nil, "{", n, "}")
		e := inbox.Event{Key: inbox.Key{Provider: accountOf(x).Provider, EventID: fmt.Sprint("E", n)}, Digest: sha256.Sum256(raw), Raw: raw, Kind: ports.EventTransfer, OccurredAt: x.At, Evidence: inbox.Transfer(accountOf(x).Provider, x)}
		if screening {
			e.Kind, e.Evidence = ports.EventScreening, inbox.Screening(accountOf(x).Provider, x)
		}
		before := d.count(t, "channel_facts") + d.count(t, "channel_transfers") + d.count(t, "wallet_deposits") + d.count(t, "journals")
		r, err := s.Accept(ctx, e)
		if err != nil || r.State != inbox.Processed || r.Result.Disposition != want {
			t.Fatal(x.ID.ExternalTxID, r.State, r.Result, err)
		}
		if d.count(t, "channel_facts")+d.count(t, "channel_transfers")+d.count(t, "wallet_deposits")+d.count(t, "journals") != before {
			t.Fatal("a message was believed", x.ID.ExternalTxID)
		}
	}
	// About a customer: one question for all messages, and one credit.
	x := coin("w1", "TRC20", "g1", "5")
	hears(x, false, inbox.Triggered)
	hears(x, true, inbox.Triggered)
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and(NOT recorded AND triggers=2 AND provider_account='pool' AND asset='USDT' AND network='TRC20' AND external_tx_id='g1' AND line_index=0) FROM channel_lookups)")
	d.says(t, x)
	d.stands(t, x, creditedAs("5"))
	expect(t, d.b, "(SELECT result='FINAL' FROM channel_lookups)")
	// About a place of ours, a stranger, and what we have on record already.
	own, stranger, account := coin("w1", "TRC20", "g2", "5"), coin("w1", "TRC20", "g3", "5"), wire("w1", "G4", "5", "Ada Example")
	own.Destination, stranger.Destination = hotTron, "TNobody99999999999999999999999999"
	hears(own, false, inbox.Triggered)
	hears(stranger, false, inbox.UnknownReference)
	hears(account, false, inbox.Triggered)
	account.Destination = "acct-w9"
	hears(account, true, inbox.UnknownReference) // That a message has asked is no record of ours.
	d.lists(t, stranger)
	hears(stranger, true, inbox.Triggered)
	other := coin("w1", "TRC20", "g5", "5")
	other.ID.ProviderAccount = "pool-9"
	hears(other, false, inbox.UnknownReference)
	expect(t, d.b, "(SELECT count(*)=4 FROM channel_lookups)")
	// A message that lies about the kind of a movement does not get in its way.
	lied := coin("w1", "TRC20", "g6", "5")
	lied.Kind, lied.PayoutID = ports.PayoutReturn, "P1"
	hears(lied, false, inbox.Triggered)
	lied.Kind, lied.PayoutID = ports.Deposit, ""
	d.lists(t, lied)
	d.stands(t, lied, creditedAs("5")+" ASKED ONCE")
}

func (d *depositDesk) count(t *testing.T, table string) (n int) {
	t.Helper()
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

// after stops a process behind one of its statements, or cuts its connection there.
type after struct {
	name string // Empty for any statement.
	nth  int
	do   func(*pgx.Conn)
}

func (a *after) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, a, a.do != nil && strings.HasPrefix(q.SQL, "-- name: "+a.name))
}

func (a *after) TraceQueryEnd(ctx context.Context, c *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(a) != true {
		return
	}
	if a.nth--; a.nth == 0 {
		a.do(c)
	}
}

func (d *depositDesk) traced(t *testing.T, a *after) *depositDesk {
	t.Helper()
	cfg := inboxPool(t, d.cfg.RuntimeParams["search_path"]).Config()
	cfg.ConnConfig.Tracer = a
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	requireOK(t, err)
	t.Cleanup(pool.Close)
	return d.on(t, pool, usdtContracts)
}

// blocked waits until so many sessions wait for a lock.
func (d *depositDesk) blocked(t *testing.T, sessions int) {
	t.Helper()
	for until, n := time.Now().Add(5*time.Second), 0; n < sessions; time.Sleep(5 * time.Millisecond) {
		if requireOK(t, d.b.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND datname=current_database()").Scan(&n)); time.Now().After(until) {
			t.Error("nobody waits")
			return
		}
	}
}

// Whatever happens to the owner of a place in the middle of a transaction, the money
// gets one owner, and the state of the account at that moment counts.
func TestWalletDepositsMeanwhile(t *testing.T) {
	desk := openDecisions(t)
	d, ctx := desk.depositDesk, t.Context()
	// The place becomes one of a customer, or one of ours, just before we look.
	for _, k := range []struct{ sql, tx, place, want string }{
		{"UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va1';" + virtualAccount + "'va8','w1','USD','bank','acct-w8',~va8~,1,#va8#,'0008')", "H1", "acct-w8", "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5"},
		{ownBank + "'main','main-1','USD','BANK','wallet:bank')", "H2", "main-1", "LISTED"},
	} {
		x := wire("w1", k.tx, "5", "Ada Example")
		x.Destination = k.place
		p := d.traced(t, &after{name: "MovementListing ", nth: 1, do: func(*pgx.Conn) { d.run(t, k.sql) }})
		p.lists(t, x)
		d.stands(t, x, k.want)
	}
	// Whoever registers it after we have looked waits, and then finds the money.
	admitted := make(chan error, 1)
	hidden := coin("w1", "TRC20", "h0", "5")
	hidden.Destination = hotTron
	_, err := desk.ProposeReceiver(ctx, "hot", "ops-1", deposits.Receiver{Account: accountOf(hidden), Network: "TRC20", Location: hotTron, Asset: "USDT", Vault: "HOT", Pool: "wallet:vault", Reference: "letter-1"})
	requireOK(t, err)
	d.traced(t, &after{name: "MovementPlace ", nth: 1, do: func(*pgx.Conn) {
		go func() {
			_, err := desk.Admit(ctx, "hot", "a1", "ops-2")
			admitted <- err
		}()
		d.blocked(t, 1)
	}}).lists(t, hidden)
	requireOK(t, <-admitted)
	d.cases(t, hidden, "OWN_PLACE_UNMATCHED*1")
	// Whoever suspends the account waits until the money is booked, and the other way round.
	x, done := coin("w1", "TRC20", "h3", "5"), make(chan error, 1)
	p := d.traced(t, &after{name: "WalletDepositAccounts ", nth: 1, do: func(*pgx.Conn) {
		go func() {
			_, err := d.a.Exec(ctx, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
			done <- err
		}()
		d.blocked(t, 1)
	}})
	p.lists(t, x)
	requireOK(t, <-done)
	d.stands(t, x, creditedAs("5"))
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	_, err = tx.Exec(ctx, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")
	requireOK(t, err)
	y := coin("w1", "TRC20", "h4", "5")
	go func() { done <- d.Line(ctx, accountOf(y), "page-1", y) }()
	d.blocked(t, 1)
	requireOK(t, tx.Commit(ctx))
	requireOK(t, <-done)
	d.stands(t, y, creditedAs("5"))
}

// Statements, answers and messages about the same movements at the same time: each is
// credited once, nobody runs into a deadlock, and nothing is left waiting.
func TestWalletDepositsTogether(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	other := d.deposits(t, d.keys, usdtContracts)
	ctx := t.Context()
	rules, err := deposits.Rules[inboxTx](100)
	requireOK(t, err)
	for i := range 12 {
		x := coin("w1", "TRC20", fmt.Sprint("i", i), "5")
		x.Confirmations, x.Risk = 1, ports.Unscreened
		d.lists(t, x)
		q := d.question(t, x)
		arrived, screened, whole := x, x, x
		arrived.Confirmations, whole.Confirmations = 3, 3
		screened.Risk, whole.Risk = ports.RiskClear, ports.RiskClear
		aba, swift := wire("w1", fmt.Sprint("I", i), "5", "Ada Example"), wire("w1", fmt.Sprint("I", i), "5", "Ada Example")
		swift.ID.Network = "USD_SWIFT"
		var all sync.WaitGroup
		errs := make([]error, 6)
		for n, do := range []func() error{
			func() error { return d.Line(ctx, accountOf(x), "page-2", arrived) },
			func() error { return other.Line(ctx, accountOf(x), "page-3", screened) },
			func() error { return other.Answer(ctx, q, []ports.Transfer{arrived, screened, whole}[i%3], nil) },
			func() error { return d.Line(ctx, accountOf(aba), "page-2", aba) },
			func() error { return other.Line(ctx, accountOf(aba), "page-3", swift) },
			func() error {
				return d.inbox.Within(ctx, func(ctx context.Context, tx inboxTx) error {
					if err := tx.Guard(ctx, rules[ports.EventTransfer].Lock(inbox.Event{Key: inbox.Key{Provider: "cobo"}, Evidence: inbox.Transfer("cobo", x)})); err != nil {
						return err
					}
					_, err := tx.Trigger(ctx, inbox.Lookup{Provider: "cobo", Environment: "SIMULATED", Kind: ports.EventTransfer, Reference: x.ID.Key(), Transfer: x.ID}, 100)
					return err
				})
			},
		} {
			all.Go(func() { errs[n] = do() })
		}
		all.Wait()
		requireOK(t, errors.Join(errs...))
		// Whoever came last may have left the question open. The next answer ends it.
		var open bool
		if requireOK(t, d.b.QueryRow(ctx, "SELECT EXISTS (SELECT FROM channel_lookups WHERE reference=$1 AND ended_at IS NULL)", x.ID.Key()).Scan(&open)); open {
			d.says(t, whole)
		}
		d.stands(t, x, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:5,WALLET_DEPOSIT:C:wallet:w1:5")
		expect(t, d.b, "(SELECT count(*)=1 FROM channel_transfers WHERE external_tx_id=$1) AND (SELECT count(*)=$2 FROM channel_cases WHERE kind='SECOND_SPELLING')", aba.ID.ExternalTxID, i+1)
	}
	expect(t, d.b, "(SELECT count(*)=12 AND bool_and(d.status='AVAILABLE' AND j.event_kind='WALLET_DEPOSIT') FROM wallet_deposits d JOIN channel_transfers t USING(transfer_id) JOIN journals j ON j.id=d.journal_id WHERE external_tx_id LIKE 'I%')")
}

// The connection dies behind every statement in turn. Either nothing stays, or the
// whole answer does, and the question comes back.
func TestWalletDepositsInterrupted(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	ctx := t.Context()
	for _, risk := range []ports.Risk{ports.RiskClear, ports.RiskHigh} {
		x := coin("w1", "TRC20", "k"+strings.ToLower(string(risk)), "5")
		x.Confirmations, x.Risk = 1, ports.Unscreened
		d.lists(t, x)
		q := d.question(t, x)
		x.Confirmations, x.Risk = 3, risk
		before, n := d.facts(t), 1
		for ; ; n++ {
			cut := false
			p := d.traced(t, &after{nth: n, do: func(c *pgx.Conn) { cut = true; _ = c.PgConn().Conn().Close() }})
			err := p.Answer(ctx, q, x, nil)
			if !cut {
				requireOK(t, err)
				break
			}
			if err == nil || d.facts(t) != before || p.news() != nil {
				t.Fatal("something stayed behind statement", n, err)
			}
		}
		if n < 20 {
			t.Fatal("only", n, "statements")
		}
	}
	expect(t, d.b, "(SELECT string_agg(external_tx_id||':'||status,' ' ORDER BY 1)='kclear:AVAILABLE khigh:COMPLIANCE_HOLD' FROM wallet_deposits d JOIN channel_transfers t USING(transfer_id) JOIN journals j ON j.id=d.journal_id WHERE external_tx_id LIKE 'k%') AND (SELECT bool_and(result='FINAL') FROM channel_lookups)")
}

// Nobody can tell whether a commit arrived. A line is simply taken again. An answer is
// not, since its question may be settled: that comes back after the lease.
func TestWalletDepositsLostCommit(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	ctx := t.Context()
	deposited, booked := d.count(t, "wallet_deposits"), d.count(t, "journals")
	lost := errors.New("the answer to the commit is lost")
	pool := &committing{Pool: inboxPool(t, d.cfg.RuntimeParams["search_path"])}
	p := d.on(t, pool, usdtContracts)
	for i, stored := range []bool{true, false} {
		commits, broken := 0, true
		pool.commit = func(store func() error) error {
			if commits++; !broken {
				return store()
			}
			broken = false
			if stored {
				requireOK(t, store())
			}
			return lost
		}
		x := coin("w1", "TRC20", fmt.Sprint("l", i), "5")
		requireOK(t, p.Line(ctx, accountOf(x), "page-1", x))
		if commits != 2 {
			t.Fatal("a line was committed", commits, "times")
		}
		d.stands(t, x, creditedAs("5"))
		y := coin("w1", "TRC20", fmt.Sprint("m", i), "5")
		y.Confirmations = 1
		d.lists(t, y)
		q := d.question(t, y)
		y.Confirmations, commits, broken = 3, 0, true
		if err := p.Answer(ctx, q, y, nil); !errors.Is(err, postgres.ErrCommitUnknown) || commits != 1 {
			t.Fatal("an answer was tried again", commits, err)
		}
		if !stored {
			d.stands(t, y, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
			d.says(t, y)
		}
		d.stands(t, y, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:5,WALLET_DEPOSIT:C:wallet:w1:5")
	}
	if d.count(t, "wallet_deposits") != deposited+4 || d.count(t, "journals") != booked+4 {
		t.Fatal("not once each")
	}
}
