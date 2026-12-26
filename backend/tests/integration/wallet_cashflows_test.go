//go:build integration

package integration

import (
	"fmt"
	"strings"
	"testing"
)

// Statements that post a journal. A line is "side account amount", with another
// asset at the end when it differs.
func postWallet(kind, ref, purpose, asset string, lines ...string) string {
	rows := make([]string, len(lines))
	for i, line := range lines {
		f := append(strings.Fields(line), asset)
		rows[i] = fmt.Sprintf("(%d,'%s','%s',%s,'%s')", i+1, f[0], f[1], f[2], f[3])
	}
	return fmt.Sprintf(`WITH j AS (INSERT INTO journals(entity_id,event_kind,reference,purpose,content_hash,line_count)
  VALUES('issuer','%s','%s','%s',#%s-%s#,%d) RETURNING id),
 a AS (INSERT INTO audit_events(entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM j)
 INSERT INTO entries(entity_id,journal_id,line_count,line_no,side,account_key,amount,currency)
 SELECT 'issuer',j.id,%[6]d,v.* FROM j,(VALUES %[7]s) AS v(n,side,account,amount,currency);`, kind, ref, purpose, ref, purpose, len(lines), strings.Join(rows, ","))
}

func journalOf(kind, ref, purpose string) string {
	return "(SELECT id FROM journals WHERE event_kind='" + kind + "' AND reference='" + ref + "' AND purpose='" + purpose + "')"
}

// Append the event and move the order. set changes the order, more fills the event.
func walletStep(order, id, to, set string, more ...string) string {
	columns, values := "", ""
	for _, m := range more {
		column, value, _ := strings.Cut(m, "=")
		columns, values = columns+","+column, values+","+value
	}
	if set != "" {
		set = "," + set
	}
	return "INSERT INTO wallet_" + order + "_events(entity_id," + order + "_id,revision,from_status,to_status,actor" + columns + ") SELECT entity_id," + order + "_id,revision+1,status,'" + to +
		"','worker'" + values + " FROM wallet_" + order + "s WHERE " + order + "_id='" + id + "';UPDATE wallet_" + order + "s SET status='" + to + "',revision=revision+1" + set + " WHERE " + order + "_id='" + id + "'"
}

// Where each customer receives money. Nobody has an address on SOL here.
var walletReceivers = map[string]string{"w1/TRC20": tronAddress, "w1/ERC20": strings.ToLower(ethAddress), "w1/USD_ABA": "acct-w1", "w2/TRC20": "TZyx987654321ABCDEFGHJKLMNPQRSTUVW"}

// Listed on a statement. A deposit arrives for the first customer.
func walletTransfer(id, asset, network, tx, amount, kind string) string {
	return walletArrival("w1", id, asset, network, tx, amount, kind)
}

func walletArrival(account, id, asset, network, tx, amount, kind string) string {
	provider, at, column, receiver := "cobo", "pool", "destination", walletReceivers[account+"/"+network]
	if asset == "USD" {
		provider, at = "bank", "bank-1"
	}
	if receiver == "" {
		column, receiver = "destination_missing", "NOT_REPORTED"
	}
	if kind != "DEPOSIT" {
		receiver = ""
	}
	return "INSERT INTO channel_transfers(entity_id,transfer_id,environment,provider_account,asset,network,external_tx_id,line_index,kind,amount,provider,occurred_at,source_channel,source_reference," + column + ") VALUES('issuer','" + id +
		"','SIMULATED','" + at + "','" + asset + "','" + network + "','" + tx + "',0,'" + kind + "'," + amount + ",'" + provider + "',now(),'STATEMENT','page-" + id + "',nullif('" + receiver + "',''));"
}

func walletDeposit(id, transfer, account, asset, network, amount string) string {
	return "INSERT INTO wallet_deposits(entity_id,deposit_id,transfer_id,wallet_account_id,currency,network,amount) VALUES('issuer','" + id + "','" + transfer + "'," + account + ",'" + asset + "','" + network + "'," + amount +
		");INSERT INTO wallet_deposit_events(entity_id,deposit_id,revision,to_status,actor) VALUES('issuer','" + id + "',1,'OBSERVED','worker');"
}

// The money is final: by the policy of its chain, or booked by the bank.
func walletFinal(asset string) string {
	if asset == "USD" {
		return "confirmations=0,required_confirmations=0"
	}
	return "confirmations=3,required_confirmations=3,policy_version=1"
}

const (
	// What two people have registered, by one statement each: their names, and the row.
	twoPeople = `CREATE FUNCTION test_registered(first text,second text,kind text,number text,content jsonb) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO channel_registrations(entity_id,request,kind,content,requested_by) VALUES('issuer',number,kind,jsonb_strip_nulls(content),first);
 UPDATE channel_registrations SET status='APPROVED',decided_by=second,decided_at=now(),decision_request=number||'-ok' WHERE request=number;
 EXECUTE format('INSERT INTO %1$I SELECT (jsonb_populate_record(NULL::%1$I,$1)).*',kind) USING content||jsonb_build_object('entity_id','issuer','registration',number,'requested_by',first,'approved_by',second,'created_at',now());
END$$;
CREATE FUNCTION test_account(provider text,environment text,account text) RETURNS void LANGUAGE sql AS $$
 SELECT test_registered('admin','lead','channel_accounts','account-'||provider||'-'||environment||'-'||account,jsonb_build_object('provider',provider,'environment',environment,'provider_account',account,'reference','case-1'))$$;
CREATE FUNCTION test_place(first text,second text,provider text,account text,id text,network text,location text,asset text,vault text,pool text,ends text DEFAULT NULL) RETURNS void LANGUAGE sql AS $$
 SELECT test_registered(first,second,'channel_own_receivers','place-'||id,jsonb_build_object('receiver_id',id,'provider',provider,'environment','SIMULATED','provider_account',account,'network',network,
  'location',location,'asset',asset,'vault',vault,'pool_key',pool,'ended_receiver_id',ends,'reference','case-1'))$$;
CREATE FUNCTION test_bank(first text,second text,provider text,account text,id text,location text,asset text,vault text,pool text) RETURNS void LANGUAGE sql AS $$
 SELECT test_place(first,second,provider,account,id,NULL,location,asset,vault,pool)$$;
CREATE FUNCTION test_policy(first text,second text,network text,version bigint,finality text,confirmations integer,minimum numeric,hours integer) RETURNS void LANGUAGE sql AS $$
 SELECT test_registered(first,second,'wallet_deposit_policies','policy-'||network||'-'||version,jsonb_build_object('network',network,'version',version,'finality',finality,'confirmations',confirmations,'minimum',minimum,'recheck_hours',hours))$$;`
	channelAccounts = twoPeople + "SELECT test_account('cobo','SIMULATED','pool'),test_account('cobo','SIMULATED','pool-2'),test_account('bank','SIMULATED','bank-1'),test_account('bank-2','SIMULATED','bank-2')"
	depositPolicies = "SELECT test_policy('admin','lead',n,1,'PROVIDER_AND_COUNT',3,1,24) FROM unnest(ARRAY['ERC20','TRC20','SOL']) n"
)

// Whoever goes on to post for a customer has the lock for it from the start. Two that
// shared the account first would each wait for the other to give it back.
func TestWalletAccountLock(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	d.run(t, walletRequest("W-x1", "client-x1")+walletAuto("W-x1"), walletPayout("p-x1", "W-x1"), walletStep("withdrawal", "W-x1", "DISPATCHING", ""))
	for name, act := range map[string]string{"request": walletRequest("W-x2", "client-x2"), "payment": walletSend("p-x1")} {
		tx, err := d.a.Begin(t.Context())
		requireOK(t, err)
		_, err = tx.Exec(t.Context(), walletSQL(act))
		requireOK(t, err)
		_, err = d.b.Exec(t.Context(), "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR SHARE NOWAIT")
		if !refusedBy(err, "55P03 ") {
			t.Errorf("%s shares the account: %v", name, err)
		}
		// Rows that only refer to the account do not wait.
		_, err = d.b.Exec(t.Context(), "SELECT FROM wallet_accounts WHERE wallet_account_id='w1' FOR KEY SHARE NOWAIT")
		requireOK(t, err)
		requireOK(t, tx.Rollback(t.Context()))
	}
}

// The limits are locked before the account, as the program does it.
const quotaLock = "SELECT wallet_policy_lock('WITHDRAW_LIMITS','issuer','USDT',true);"

// A request over 1000 USDT with a fee of 2, frozen. The same transaction has to judge it.
// Its number is W- and what the payment and the customer's own number end with.
func walletRequest(id, client string) string {
	return quotaLock + postWallet("WALLET_WITHDRAW_FREEZE", id, "freeze", "USDT", "D wallet:w1 1000", "C wallet:w1:frozen 1000") +
		"INSERT INTO wallet_withdrawals(entity_id,withdrawal_id,wallet_account_id,client_withdrawal_id,intent_hmac_key_version,intent_hmac,request_cipher,request_key_version,contact_email_masked,beneficiary_id,rail,currency,fee_revision,requested,fee,remaining_frozen,freeze_journal_id) VALUES('issuer','" + id +
		"','w1','" + client + "',1,#" + id + "#,~" + id + "~,1,'x***@mail.test','b1','TRC20','USDT',1,1000,2,1000," + journalOf("WALLET_WITHDRAW_FREEZE", id, "freeze") + ");INSERT INTO wallet_withdrawal_events(entity_id,withdrawal_id,revision,to_status,actor) VALUES('issuer','" + id + "',1,'FROZEN_EVALUATING','customer');"
}

// The first payment of a withdrawal, W-x1 by p-x1.
func paymentOf(id string) string { return "p-" + strings.TrimPrefix(id, "W-") }

const walletQuota = "INSERT INTO withdraw_quota_reservations(entity_id,withdrawal_id,wallet_account_id,currency,amount,policy_version) VALUES('issuer',"

// It goes out by itself, or a person has to look.
func walletAuto(id string) string {
	return walletQuota + "'" + id + "','w1','USDT',1000,1);" + walletStep("withdrawal", id, "PENDING_PAYOUT", "", "policy_version=1")
}

func walletManual(id string) string {
	return walletStep("withdrawal", id, "PENDING_REVIEW", "", "policy_version=1", "reasons='{TARGET_UNVERIFIED}'")
}

// walletShare gives the share of the limits back, if the withdrawal has one.
func walletShare(id string) string {
	return ";UPDATE withdraw_quota_reservations SET released_at=now() WHERE released_at IS NULL AND withdrawal_id='" + id + "'"
}

func walletPayout(id, withdrawal string) string {
	return "INSERT INTO wallet_payouts(entity_id,payout_id,source,withdrawal_id,currency,rail,provider_account,amount) VALUES('issuer','" + id + "','WITHDRAWAL','" + withdrawal + "','USDT','TRC20','pool',998)"
}

func walletSend(id string) string {
	return "UPDATE wallet_payouts SET status='DISPATCHED',dispatched_at='2001-01-01',dispatched_by='worker' WHERE payout_id='" + id + "'"
}

func walletFact(id, n, requested, outcome, settled, failed string) string {
	return "INSERT INTO wallet_payout_facts(entity_id,payout_id,fact_no,currency,requested,outcome,settled,failed,channel,source_reference,observed_at) VALUES('issuer','" + id + "'," + n + ",(SELECT currency FROM wallet_payouts WHERE payout_id='" + id + "')," + requested + ",'" + outcome + "'," + settled + "," + failed + ",'QUERY','q" + n + "',now())"
}

func walletAction(id, deposit, asset, kind, amount string) string {
	return "INSERT INTO wallet_hold_actions(entity_id,action_id,deposit_id,currency,kind,amount,requested_by,approved_by,evidence_reference) VALUES('issuer','" + id + "','" + deposit + "','" + asset + "','" + kind + "'," + amount + ",'compliance','lead','case-" + id + "');"
}

// Of what was sent, got came back and lost was withheld on the way.
func walletBounce(id, payout, owner, hold, got, lost, owed string) string {
	lines := []string{"D wallet:vault " + got, "C " + hold + " " + owed}
	if owed != got {
		lines = append(lines, "D wallet:cost "+owed+"-"+got)
	}
	return strings.NewReplacer("amount,provider,", "amount,deducted,payout_reference,provider,", ",'cobo'", ","+lost+",'"+payout+"','cobo'").Replace(walletTransfer("t-"+id, "USDT", "TRC20", "tx-"+id, got, "PAYOUT_RETURN")) +
		postWallet("WALLET_PAYOUT_BOUNCE", id, "bounce", "USDT", lines...) +
		"INSERT INTO wallet_payout_bounces(entity_id,bounce_id,payout_id,transfer_id,wallet_account_id,currency,amount,remaining,journal_id) VALUES('issuer','" + id + "','" + payout + "','t-" + id + "'," + owner + ",'USDT'," + owed + "," + owed + "," + journalOf("WALLET_PAYOUT_BOUNCE", id, "bounce") + ");"
}

func walletSettle(id, purpose, kind, paid, fee, total string) (string, string) {
	lines := []string{"D wallet:w1:frozen " + total}
	if paid != "0" {
		lines = append(lines, "C wallet:vault "+paid)
	}
	if fee != "0" {
		lines = append(lines, "C wallet:fee "+fee)
	}
	return postWallet(kind, id, purpose, "USDT", lines...), journalOf(kind, id, purpose)
}

// Accounts, customers, targets and an open payment switch. Somebody has verified b1 long ago.
func (d *walletTables) cashflows(t *testing.T) {
	t.Helper()
	d.users(t)
	d.run(t, channelAccounts, depositPolicies, walletAccountRows, virtualAccount+"'va1','w1','USD','bank','acct-w1',~va1~,1,#va1#,'6789')", virtualAccount+"'va2','w2','USD','bank','acct-w2',~va2~,1,#va2#,'0002')",
		cryptoAddress+"'w1','TRC20','"+walletReceivers["w1/TRC20"]+"','cobo','x1'),('issuer','w1','ERC20','"+ethAddress+"','cobo','x2'),('issuer','w2','TRC20','"+walletReceivers["w2/TRC20"]+"','cobo','x3')",
		beneficiary+"'b1','w1','c1',#i1#,'USDT','TRC20',~t1~,1,#t1#,'"+tronAddress+"')", beneficiary+"'b2','w2','c1',#i2#,'USDT','TRC20',~t2~,1,#t2#,'"+tronAddress+"')",
		beneficiary+"'b3','w1','c3',#i3#,'USDT','TRC20',~t3~,1,#t3#,'"+tronAddress+"')", "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='b3'",
		beneficiary+"'b4','w1','c4',#i4#,'USD','USD_SWIFT',~t4~,1,#t4#,'****1234')",
		`INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',v.key,v.category,v.owner,v.sub,c,'WALLET' FROM (VALUES ('wallet:vault','CUSTODY','pool','hot_vault:TRC20'),('wallet:vault:SOL','CUSTODY','pool','hot_vault:SOL'),('wallet:vault:2','CUSTODY','pool-2','hot_vault:TRC20'),('wallet:bank','BANK','bank-1','va_pool'),
  ('wallet:fee','FEE','issuer','withdraw_fee_revenue'),('wallet:cost','FEE','issuer','channel_cost_gas'),('wallet:wire','FEE','issuer','channel_cost_wire'),('wallet:recovery','FEE','issuer','return_fee_recovery'),
  ('wallet:w1','CLIENT','w1','wallet_available'),('wallet:w1:frozen','CLIENT','w1','wallet_withdraw_frozen'),('wallet:w1:hold','CLIENT','w1','wallet_compliance_hold'),
  ('wallet:w2','CLIENT','w2','wallet_available'),('wallet:w2:frozen','CLIENT','w2','wallet_withdraw_frozen'),('wallet:w2:hold','CLIENT','w2','wallet_compliance_hold'),
  ('wallet:nobody','CLIENT','unmatched','wallet_compliance_hold')) AS v(key,category,owner,sub) CROSS JOIN unnest(ARRAY['USD','USDT','TRX']) c WHERE c<>'TRX' OR v.category IN ('CUSTODY','FEE')`,
		policyPeople, switched("payouts-1", "PAYOUT", "true"), switched("payouts-2", "PAYOUT", "false"), switched("requests-1", "WITHDRAWAL", "false"),
		"SELECT test_publish('limits-1','WITHDRAW_LIMITS','USDT',"+policyLimits("1000", "20000", "20000", "50000", "24", "NULL")+")",
		"UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE beneficiary_id='b1'",
		"SELECT test_publish('fees-1','WITHDRAW_FEES','TRC20',"+policyFees("1", "0.001", "10", "50000")+"),test_publish('fees-2','WITHDRAW_FEES','USD_SWIFT/SHA',"+policyFees("25", "0", "100", "50000")+")",
		// 10000 USDT for w1, screened and credited.
		walletTransfer("t1", "USDT", "TRC20", "tx1", "10000", "DEPOSIT")+walletDeposit("d1", "t1", "'w1'", "USDT", "TRC20", "10000"),
		walletStep("deposit", "d1", "CONFIRMING", ""), walletStep("deposit", "d1", "KYT_PENDING", walletFinal("USDT")),
		postWallet("WALLET_DEPOSIT", "d1", "credit", "USDT", "D wallet:vault 10000", "C wallet:w1 10000")+walletStep("deposit", "d1", "AVAILABLE", "kyt_result='PASSED',journal_id="+journalOf("WALLET_DEPOSIT", "d1", "credit")),
	)
	d.past(t, "UPDATE wallet_beneficiaries SET verified_at=now()-interval '25 hours' WHERE beneficiary_id='b1'")
}

// Take a new deposit straight to the compliance hold.
func (d *walletTables) hold(t *testing.T, id, account, asset, network, amount string) {
	t.Helper()
	owner, pool, client, reasons := "'"+account+"'", "wallet:vault", "wallet:"+account+":hold", "HIGH_RISK,MISMATCHED"
	if account == "" {
		owner, client, reasons = "NULL", "wallet:nobody", "UNMATCHED"
	}
	if asset == "USD" {
		pool = "wallet:bank"
	}
	if network == "SOL" {
		pool = "wallet:vault:SOL"
	}
	d.run(t, walletArrival(account, "t-"+id, asset, network, "tx-"+id, amount, "DEPOSIT")+walletDeposit(id, "t-"+id, owner, asset, network, amount),
		walletStep("deposit", id, "KYT_PENDING", walletFinal(asset)),
		postWallet("WALLET_DEPOSIT_HOLD", id, "hold", asset, "D "+pool+" "+amount, "C "+client+" "+amount)+
			walletStep("deposit", id, "COMPLIANCE_HOLD", "kyt_result='HIGH_RISK',name_result='MISMATCHED',hold_reasons='{"+reasons+"}',held=amount,remaining=amount,journal_id="+journalOf("WALLET_DEPOSIT_HOLD", id, "hold")))
}

func (d *walletTables) sent(t *testing.T, id string) {
	t.Helper()
	d.run(t, walletRequest(id, "client-"+strings.TrimPrefix(id, "W-"))+walletAuto(id), walletPayout(paymentOf(id), id), walletStep("withdrawal", id, "DISPATCHING", "")+";"+walletSend(paymentOf(id)))
}

func TestWalletCashflowTables(t *testing.T) {
	d := openTables(t, "00040_wallet_channels")
	d.reversible(t, "00041_wallet_cashflows")
	tables := []string{"channel_transfers", "wallet_deposit_policies", "wallet_deposits", "wallet_deposit_events", "wallet_hold_actions", "withdraw_auto_policies", "wallet_withdrawals", "wallet_withdrawal_events",
		"withdraw_fee_policies", "withdraw_quota_reservations", "wallet_payouts", "wallet_payout_facts", "wallet_payout_bounces", "wallet_controls", "wallet_control_events", "wallet_policy_proposals"}
	d.names = append(d.names, tables...)
	d.cashflows(t)
	d.hold(t, "d2", "w1", "USD", "USD_ABA", "100")
	d.hold(t, "d3", "", "USDT", "SOL", "50")
	d.hold(t, "d4", "w2", "USDT", "TRC20", "100")
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")

	// d2: 40 go back to the bank, 60 are released afterwards.
	giveBack := "INSERT INTO wallet_payouts(entity_id,payout_id,source,hold_action_id,currency,rail,provider_account,amount,target_cipher,target_key_version) VALUES('issuer',"
	d.run(t, walletAction("a1", "d2", "USD", "RETURN", "40")+walletStep("deposit", "d2", "RETURNING", ""),
		giveBack+"'r1','HOLD_RETURN','a1','USD','USD_ABA','bank-1',40,~origin~,1)", walletSend("r1"), walletFact("r1", "1", "40", "SUCCEEDED", "40", "0"), "UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='r1'",
		postWallet("WALLET_HOLD_RETURN", "a1", "return", "USD", "D wallet:w1:hold 40", "C wallet:bank 40")+"UPDATE wallet_hold_actions SET status='COMPLETED',settled=40,journal_id="+journalOf("WALLET_HOLD_RETURN", "a1", "return")+" WHERE action_id='a1';"+
			walletStep("deposit", "d2", "COMPLIANCE_HOLD", "returned=40,remaining=60"),
		walletAction("a2", "d2", "USD", "RELEASE", "60")+postWallet("WALLET_HOLD_RELEASE", "a2", "release", "USD", "D wallet:w1:hold 60", "C wallet:w1 60")+
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=60,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a2", "release")+" WHERE action_id='a2';"+walletStep("deposit", "d2", "AVAILABLE", "released=60,remaining=0"),
		// d4 is on its way back, with the payment not sent.
		walletAction("a4", "d4", "USDT", "RETURN", "100")+walletStep("deposit", "d4", "RETURNING", ""), giveBack+"'r4','HOLD_RETURN','a4','USDT','TRC20','pool',100,~origin~,1)",
	)
	walletBalance(t, d.database, "wallet:w1:hold", "USD", "0")
	walletBalance(t, d.database, "wallet:w1", "USD", "-60")

	// x1 is paid in full and half of it comes back. x2 is paid in part. x3 is
	// refused. x8 waits with its share of the limits. x5 may be sent. x6 was sent and
	// nobody knows. x7 failed.
	d.sent(t, "W-x1")
	d.sent(t, "W-x2")
	d.sent(t, "W-x6")
	d.sent(t, "W-x7")
	d.run(t, walletRequest("W-x3", "client-x3")+walletManual("W-x3"), walletRequest("W-x8", "client-x8")+walletAuto("W-x8"),
		walletRequest("W-x5", "client-x5")+walletAuto("W-x5"), walletPayout("p-x5", "W-x5"), walletStep("withdrawal", "W-x5", "DISPATCHING", ""))
	full, fullID := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	d.run(t, walletFact("p-x1", "1", "998", "SUCCEEDED", "998", "0")+";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p-x1'",
		full+walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at='2001-01-01'", "settled=998", "charged_fee=2", "journal_id="+fullID),
		walletBounce("u1", "p-x1", "'w1'", "wallet:w1:hold", "480", "20", "500")+
			walletStep("withdrawal", "W-x1", "COMPLETED", "returned=500,failure_reason='RETURNED_TO_SENDER'", "returned=500", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")))
	part, partID := walletSettle("W-x2", "part", "WALLET_WITHDRAW_PARTIAL", "600", "1", "601")
	rest := func(id, amount string) (string, string) {
		return postWallet("WALLET_WITHDRAW_RELEASE", id, "release", "USDT", "D wallet:w1:frozen "+amount, "C wallet:w1 "+amount), journalOf("WALLET_WITHDRAW_RELEASE", id, "release")
	}
	back2, back2ID := rest("W-x2", "399")
	back3, back3ID := rest("W-x3", "1000")
	back7, back7ID := rest("W-x7", "1000")
	d.run(t, walletStep("withdrawal", "W-x2", "SENT_PROCESSING", ""), strings.Replace(walletFact("p-x2", "1", "998", "PARTIAL", "600", "0"), "'q1'", "NULL", 1),
		part+walletStep("withdrawal", "W-x2", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "settled=600", "charged_fee=1", "journal_id="+partID),
		walletFact("p-x2", "2", "998", "PARTIAL", "600", "398")+";UPDATE wallet_payouts SET status='PARTIAL_PAID' WHERE payout_id='p-x2'",
		back2+walletStep("withdrawal", "W-x2", "PARTIAL_REFUNDED", "released=399,remaining_frozen=0,failure_reason='NETWORK_REJECTED',completed_at=now()", "released=399", "journal_id="+back2ID),
		back3+walletStep("withdrawal", "W-x3", "REJECTED_REFUNDED", "released=1000,remaining_frozen=0,failure_reason='REVIEW_REJECTED',completed_at=now()", "released=1000", "journal_id="+back3ID),
		walletStep("withdrawal", "W-x6", "UNKNOWN_RECONCILING", ""), walletStep("withdrawal", "W-x7", "SENT_PROCESSING", ""),
		walletFact("p-x7", "1", "998", "FAILED_UNPAID", "0", "998")+";UPDATE wallet_payouts SET status='FAILED_UNPAID' WHERE payout_id='p-x7'",
		back7+walletStep("withdrawal", "W-x7", "FAILED_REFUNDED", "released=1000,remaining_frozen=0,failure_reason='NETWORK_REJECTED',completed_at=now()", "released=1000", "journal_id="+back7ID)+
			";UPDATE withdraw_quota_reservations SET released_at='2001-01-01' WHERE withdrawal_id='W-x7'")
	// 10000 less 998+2, 600+1 and three open requests of 1000.
	walletBalance(t, d.database, "wallet:w1", "USDT", "-5399")
	walletBalance(t, d.database, "wallet:w1:frozen", "USDT", "-3000")
	expect(t, d.b, "(SELECT bool_and(dispatched_at>=created_at) FROM wallet_payouts WHERE dispatched_at IS NOT NULL) AND (SELECT bool_and(completed_at>=created_at) FROM wallet_withdrawals WHERE completed_at IS NOT NULL)")
	expect(t, d.b, "(SELECT released_at>=reserved_at FROM withdraw_quota_reservations WHERE withdrawal_id='W-x7') AND (SELECT array_agg(halted ORDER BY version)=ARRAY[true,false] FROM wallet_control_events WHERE control='PAYOUT')")
	expect(t, d.b, "(SELECT bool_and(status_at>created_at) FROM wallet_hold_actions WHERE status='COMPLETED') AND (SELECT status_at>created_at FROM wallet_deposits WHERE deposit_id='d1')")
	// Every function of the wallet names its own schema first and pg_temp last.
	expect(t, d.b, "(SELECT count(*)>20 AND bool_and(proconfig=ARRAY[format('search_path=pg_catalog, %I, pg_temp',current_schema())] AND (prorettype<>'trigger'::regtype OR NOT has_function_privilege('public',oid,'EXECUTE'))) FROM pg_proc WHERE pronamespace=current_schema()::regnamespace AND proname ~ '^(wallet|kyc|channel|withdraw)_')")
	// The triggers look up every row of one source, whatever its state. An index
	// over open rows alone does not serve them.
	d.indexed(t, "wallet_payouts withdrawal_id", "wallet_payouts hold_action_id", "wallet_hold_actions deposit_id", "wallet_hold_actions bounce_id",
		"wallet_hold_actions late_payout_id", "wallet_email_changes uid", "wallet_recoveries attachment_id")
	// The form of a hash is that of a real chain in a real environment only.
	d.run(t, "SET LOCAL session_replication_role=replica;INSERT INTO channel_accounts(entity_id,provider,environment,provider_account,registration,requested_by,approved_by,reference) VALUES('issuer','cobo','PRODUCTION','pool','none','admin','lead','case-1')")
	d.refuse(t, slicesOf(depositRefusals(giveBack), withdrawalRefusals(), ruleRefusals()))
	// Letter case matters on SOL. Claimed money reaches its customer from the hold.
	d.run(t, strings.Replace(walletTransfer("t8", "USDT", "SOL", strings.Repeat("aB3", 29), "1", "DEPOSIT"), "'SIMULATED'", "'PRODUCTION'", 1),
		walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()"),
		walletAction("a3", "d3", "USDT", "RELEASE", "50")+postWallet("WALLET_HOLD_RELEASE", "a3", "release", "USDT", "D wallet:nobody 50", "C wallet:w2 50")+
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=50,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a3", "release")+" WHERE action_id='a3';"+walletStep("deposit", "d3", "AVAILABLE", "released=50,remaining=0"))
	d.rekey(t, "wallet_withdrawals")
	t.Run("malformed", func(t *testing.T) {
		d.malformed(t, "from_status to_status channel_transfers.asset channel_transfers.network wallet_control_events.reason cost_asset wallet_payouts.currency wallet_payout_bounces.currency withdraw_auto_policies.currency wallet_deposits.network wallet_deposits.amount wallet_controls.version wallet_control_events.version wallet_deposit_events.revision wallet_withdrawal_events.revision fact_no", tables...)
	})
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, "00041_wallet_cashflows", tables...) })
}

// Each entry is a table and the column that follows entity_id.
func (d *walletTables) indexed(t *testing.T, lookups ...string) {
	t.Helper()
	for _, lookup := range lookups {
		table, column, _ := strings.Cut(lookup, " ")
		var found bool
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_index i JOIN pg_attribute e ON e.attrelid=i.indrelid AND e.attnum=i.indkey[0]
 JOIN pg_attribute c ON c.attrelid=i.indrelid AND c.attnum=i.indkey[1] WHERE i.indrelid=$1::text::regclass AND i.indisvalid AND e.attname='entity_id' AND c.attname=$2
 AND (i.indpred IS NULL OR pg_get_expr(i.indpred,i.indrelid)=format('(%I IS NOT NULL)',$2::text)))`, table, column).Scan(&found))
		if !found {
			t.Error("no index over all rows for", lookup)
		}
	}
}

func slicesOf(lists ...[]refusal) (all []refusal) {
	for _, list := range lists {
		all = append(all, list...)
	}
	return all
}

// Every part of a rule over several columns, with the triggers off so that
// nothing else can refuse the row first.
func ruleRefusals() []refusal {
	alone := func(name, rule, table, id, set string) refusal {
		return refusal{name, "23514 " + rule, "SET LOCAL session_replication_role=replica;UPDATE wallet_" + table + "s SET " + set + " WHERE " + strings.TrimPrefix(table, "hold_") + "_id='" + id + "'"}
	}
	replica := "SET LOCAL session_replication_role=replica;"
	judged := func(name, rule, n, set string) refusal {
		return refusal{name, "23514 " + rule, replica + "UPDATE wallet_withdrawal_events SET " + set + " WHERE withdrawal_id='W-x" + n + "' AND revision=2"}
	}
	stage, hold, result := "wallet_withdrawal_stage", "wallet_deposit_hold", "wallet_hold_result"
	policy := "SET LOCAL session_replication_role=replica;INSERT INTO withdraw_auto_policies(entity_id,currency,version,target_cooldown_hours,proposal_id,requested_by,approved_by,single_limit,client_day_limit,global_hour_limit,global_day_limit) VALUES('issuer','USDT',2,24,'limits-1','admin','lead',"
	return []refusal{
		alone("returned beside a release", hold, "deposit", "d2", "status='RETURNED'"),
		alone("available with money on hold", hold, "deposit", "d2", "released=50,remaining=10"),
		alone("available after a full return", hold, "deposit", "d2", "returned=100,released=0"),
		alone("completed action that settled nothing", result, "hold_action", "a1", "settled=0"),
		alone("completed action beyond its amount", result, "hold_action", "a1", "charged_fee=1"),
		alone("completed release of a part", result, "hold_action", "a2", "settled=59"),
		alone("open action with an amount", result, "hold_action", "a4", "settled=1"),
		alone("open action with a fee", result, "hold_action", "a4", "charged_fee=1"),
		alone("open action with a journal", result, "hold_action", "a4", "journal_id=(SELECT min(id) FROM journals)"),
		alone("late payment with a fee", "wallet_hold_late", "hold_action", "a1", "late_payout_id='r1',amount=41,charged_fee=1"),
		alone("request number with a slash", "wallet_withdrawals_client_withdrawal_id_check", "withdrawal", "W-x6", "client_withdrawal_id='c/1'"),
		alone("withdrawal number without its letter", "wallet_withdrawals_withdrawal_id_check", "withdrawal", "W-x6", "withdrawal_id='x6'"),
		alone("withdrawal number with a slash", "wallet_withdrawals_withdrawal_id_check", "withdrawal", "W-x6", "withdrawal_id='W-x/6'"),
		alone("withdrawal number too long", "wallet_withdrawals_withdrawal_id_check", "withdrawal", "W-x6", "withdrawal_id='W-'||repeat('x',63)"),
		alone("request that shows the address", "wallet_withdrawals_contact_email_masked_check", "withdrawal", "W-x6", "contact_email_masked='xy@mail.test'"),
		alone("request without its fee bearer", "wallet_withdrawal_bearer", "withdrawal", "W-x6", "charge_bearer='SHA'"),
		alone("request with a fee above it", "wallet_withdrawal_net", "withdrawal", "W-x6", "fee=1000"),
		alone("request too precise", "_amount", "withdrawal", "W-x6", "requested=1000.0000001,remaining_frozen=1000.0000001"),
		alone("unknown with a refund", stage, "withdrawal", "W-x6", "released=1,remaining_frozen=999"),
		alone("unknown with nothing left", stage, "withdrawal", "W-x6", "settled=998,charged_fee=2,remaining_frozen=0"),
		alone("unknown with only a fee", stage, "withdrawal", "W-x6", "charged_fee=1,remaining_frozen=999"),
		alone("partly paid with a refund", stage, "withdrawal", "W-x6", "status='PARTIAL_SETTLED',settled=600,released=1,remaining_frozen=399"),
		alone("partly paid with nothing left", stage, "withdrawal", "W-x6", "status='PARTIAL_SETTLED',settled=998,charged_fee=2,remaining_frozen=0"),
		alone("partly paid with nothing paid", stage, "withdrawal", "W-x6", "status='PARTIAL_SETTLED'"),
		alone("completed with a lower fee", stage, "withdrawal", "W-x1", "charged_fee=1,remaining_frozen=1"),
		alone("returned that gave nothing back", hold, "deposit", "d1", "status='RETURNED'"),
		alone("partly refunded in full", stage, "withdrawal", "W-x2", "settled=0,charged_fee=0,released=1000"),
		alone("partly refunded with no refund", stage, "withdrawal", "W-x2", "settled=998,charged_fee=2,released=0"),
		alone("partly refunded with money left", stage, "withdrawal", "W-x2", "released=398,remaining_frozen=1"),
		alone("money back before the order ended", "wallet_withdrawal_returned", "withdrawal", "W-x6", "settled=600,remaining_frozen=400,returned=100"),
		alone("payment from two sources", "wallet_payout_source", "payout", "r1", "withdrawal_id='W-x1',source='WITHDRAWAL'"),
		judged("reason that nobody knows", "wallet_withdrawal_events_reasons_check", "3", "reasons='{TARGET_UNVERIFIED,OTHER}'"),
		judged("reason without a word", "wallet_withdrawal_events_reasons_check", "3", "reasons='{TARGET_UNVERIFIED,NULL}'"),
		judged("person asked for no reason", "wallet_withdrawal_event_judged", "3", "reasons='{}'"),
		judged("person asked under limits that are not there", "wallet_withdrawal_event_judged", "3", "reasons='{NO_LIMITS,GLOBAL_NOT_ASSESSED}'"),
		judged("no limits and nothing said of the others", "wallet_withdrawal_event_judged", "3", "policy_version=NULL,reasons='{NO_LIMITS}'"),
		judged("limits left out", "wallet_withdrawal_event_judged", "3", "policy_version=NULL"),
		judged("paid by itself with a reason", "wallet_withdrawal_event_judged", "5", "reasons='{SINGLE_LIMIT}'"),
		judged("paid by itself under no limits", "wallet_withdrawal_event_judged", "5", "policy_version=NULL"),
		{"later step with a reason", "23514 wallet_withdrawal_event_judged", replica + "UPDATE wallet_withdrawal_events SET reasons='{SINGLE_LIMIT}' WHERE withdrawal_id='W-x5' AND revision=3"},
		{"later step with limits", "23514 wallet_withdrawal_event_judged", replica + "UPDATE wallet_withdrawal_events SET policy_version=1 WHERE withdrawal_id='W-x5' AND revision=1"},
		{"return of nothing", "23514 wallet_payout_bounce_split", "SET LOCAL session_replication_role=replica;UPDATE wallet_payout_bounces SET amount=0,remaining=0"},
		{"policy with a client above everybody", "23514 withdraw_policy_order", policy + "1,5,3,4)"},
		{"policy with an hour above the day", "23514 withdraw_policy_order", policy + "3,3,5,4)"},
		{"policy with one payment above the hour", "23514 withdraw_policy_order", policy + "3,3,2,4)"},
		{"report of a part that is everything", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "PARTIAL", "998", "0")},
		{"report of a part that is nothing", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "PARTIAL", "0", "0")},
		{"report accepted with a failure", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "ACCEPTED", "0", "1")},
		{"report accepted with an amount", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "ACCEPTED", "1", "0")},
	}
}

func depositRefusals(giveBack string) []refusal {
	arrive := func(asset, amount string) string {
		network := map[string]string{"USD": "USD_ABA", "USDT": "TRC20"}[asset]
		return walletTransfer("t9", asset, network, "tx9", amount, "DEPOSIT") + walletDeposit("d9", "t9", "'w1'", asset, network, amount)
	}
	real := func(network, hash string) string {
		return strings.Replace(walletTransfer("t9", "USDT", network, hash, "1", "DEPOSIT"), "'SIMULATED'", "'PRODUCTION'", 1)
	}
	ready := func(asset string) string {
		return arrive(asset, "5") + walletStep("deposit", "d9", "KYT_PENDING", walletFinal(asset)) + ";"
	}
	credit := func(kind, ref, asset, amount, to string) string {
		pool := map[string]string{"USD": "wallet:bank", "USDT": "wallet:vault"}[asset]
		return postWallet(kind, ref, "credit", asset, "D "+pool+" "+amount, "C "+to+" "+amount)
	}
	open := func(set string) string {
		return walletStep("deposit", "d9", "AVAILABLE", set+",journal_id="+journalOf("WALLET_DEPOSIT", "d9", "credit"))
	}
	done := func(ref, kind, amount string) string {
		return "UPDATE wallet_hold_actions SET status='COMPLETED',settled=" + amount + ",journal_id=" + journalOf("WALLET_HOLD_"+kind, ref, strings.ToLower(kind)) + " WHERE action_id='" + ref + "';"
	}
	release := func(ref, amount, from, to string) string {
		return postWallet("WALLET_HOLD_RELEASE", ref, "release", "USDT", "D "+from+" "+amount, "C "+to+" "+amount) + done(ref, "RELEASE", amount)
	}
	return []refusal{
		{"transfer reported again", "23505 channel_transfer_once", walletTransfer("t9", "USDT", "TRC20", "tx1", "10000", "DEPOSIT")},
		{"transfer rewritten", "LP003", "UPDATE channel_transfers SET line_index=1 WHERE transfer_id='t1'"},
		{"transfer erased", "LP003", "DELETE FROM channel_transfers"},
		{"transfer too precise", "23514 channel_transfers_amount_amount", walletTransfer("t9", "USDT", "TRC20", "tx9", "1.0000001", "DEPOSIT")},
		{"transfer deduction too precise", "23514 channel_transfers_deducted_amount", strings.NewReplacer("amount,provider", "amount,deducted,provider", ",'bank'", ",0.001,'bank'").Replace(walletTransfer("t9", "USD", "USD_ABA", "tx9", "1", "DEPOSIT"))},
		{"transfer of nothing", "23514 channel_transfer_moves", walletTransfer("t9", "USDT", "TRC20", "tx9", "0", "DEPOSIT")},
		{"transfer line negative", "23514 channel_transfers_line_index_check", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"), "'tx9',0", "'tx9',-1", 1)},
		{"transfer on a wrong network", "23514 channel_transfer_network", walletTransfer("t9", "USDT", "USD_ABA", "tx9", "1", "DEPOSIT")},
		{"transfer at an account that nobody registered", "23503 channel_transfer_account", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"), "'pool'", "'pool-9'", 1)},
		{"transfer at the account of another provider", "23503 channel_transfer_account", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"), "'cobo'", "'bank'", 1)},
		{"transfer name without a key", "23514 channel_transfer_counterparty", strings.NewReplacer("provider,occurred_at", "provider,counterparty_cipher,occurred_at", "'cobo'", "'cobo',~n~").Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"))},
		{"transfer hash in capitals", "23514 channel_transfer_hash", walletTransfer("t9", "USDT", "TRC20", "TX9", "1", "DEPOSIT")},
		{"transfer hash of a real chain in capitals", "23514 channel_transfer_hash", real("ERC20", "0x"+strings.Repeat("Ab", 32))},
		{"transfer hash without its prefix", "23514 channel_transfer_hash", real("ERC20", strings.Repeat("ab", 32))},
		{"transfer hash with another prefix", "23514 channel_transfer_hash", real("TRC20", "0x"+strings.Repeat("ab", 32))},
		{"transfer hash too short", "23514 channel_transfer_hash", real("TRC20", strings.Repeat("ab", 31))},
		{"transfer hash repeated in capitals", "23514 channel_transfer_hash", real("TRC20", strings.Repeat("ab", 32)) + strings.Replace(real("TRC20", strings.Repeat("AB", 32)), "'t9'", "'t8'", 1)},
		{"transfer without a receiver", "23514 channel_transfer_receiver", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"), tronAddress, "", 1)},
		{"transfer with a receiver and none", "23514 channel_transfer_receiver", strings.NewReplacer("provider,occurred_at", "provider,destination_missing,occurred_at", "'cobo'", "'cobo','NOT_REPORTED'").Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"))},
		{"payout with a receiver", "23514 channel_transfer_receiver", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "PAYOUT"), "nullif('','')", "'"+tronAddress+"'", 1)},
		{"transfer seen in a message", "23514 channel_transfers_source_channel_check", strings.Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"), "'STATEMENT'", "'WEBHOOK'", 1)},
		{"deposit for another customer", "LP014 somebody else", walletArrival("w2", "t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "'w1'", "USDT", "TRC20", "1")},
		{"deposit for the owner of another account", "LP014 somebody else", strings.Replace(walletTransfer("t9", "USD", "USD_ABA", "tx9", "1", "DEPOSIT"), "acct-w1", "acct-w2", 1) + walletDeposit("d9", "t9", "'w1'", "USD", "USD_ABA", "1")},
		{"deposit of unidentified money", "LP014 somebody else", walletArrival("w2", "t9", "USDT", "SOL", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "'w2'", "USDT", "SOL", "1")},
		{"deposit to the same address on another network", "LP014 somebody else", strings.NewReplacer("source_reference,destination_missing", "source_reference,destination", "NOT_REPORTED", tronAddress).Replace(walletTransfer("t9", "USDT", "SOL", "tx9", "1", "DEPOSIT")) + walletDeposit("d9", "t9", "'w1'", "USDT", "SOL", "1")},
		{"deposit through another bank", "LP014 somebody else", strings.NewReplacer("'bank'", "'bank-2'", "'bank-1'", "'bank-2'").Replace(walletTransfer("t9", "USD", "USD_ABA", "tx9", "1", "DEPOSIT")) + walletDeposit("d9", "t9", "'w1'", "USD", "USD_ABA", "1")},
		{"deposit of another asset to a bank account", "LP014 somebody else", strings.NewReplacer("'cobo'", "'bank'", "'pool'", "'bank-1'", "source_reference,destination_missing", "source_reference,destination", "NOT_REPORTED", "acct-w1").Replace(walletTransfer("t9", "USDT", "SOL", "tx9", "1", "DEPOSIT")) + walletDeposit("d9", "t9", "'w1'", "USDT", "SOL", "1")},
		{"release taken back", "LP013 cannot be taken back", walletStep("deposit", "d2", "AVAILABLE", "returned=50,released=50")},
		{"return taken back", "LP013 cannot be taken back", walletStep("deposit", "d2", "AVAILABLE", "returned=30,released=70")},
		{"deposit hides its receiver", "LP014 somebody else", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "NULL", "USDT", "TRC20", "1")},
		{"claim of a known receiver's money", "LP014 somebody else", walletArrival("", "t9", "USDT", "ERC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "NULL", "USDT", "ERC20", "1") +
			"UPDATE channel_transfers SET destination='" + strings.ToLower(ethAddress) + "',destination_missing=NULL WHERE transfer_id='t9';" + walletStep("deposit", "d9", "CONFIRMING", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()")},
		{"claimed money credited at once", "23514 wallet_deposit_owner", walletArrival("", "t9", "USDT", "SOL", "tx9", "5", "DEPOSIT") + walletDeposit("d9", "t9", "NULL", "USDT", "SOL", "5") + walletStep("deposit", "d9", "KYT_PENDING", walletFinal("USDT")+",wallet_account_id='w1',claimed_by='lead',claim_reference='case',claimed_at=now()") + ";" +
			strings.Replace(credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w1"), "wallet:vault", "wallet:vault:SOL", 1) + open("kyt_result='PASSED'")},
		{"second deposit for one transfer", "23505 wallet_deposit_transfer", walletDeposit("d9", "t1", "'w1'", "USDT", "TRC20", "10000")},
		{"deposit larger than its transfer", "23503 wallet_deposit_source", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "'w1'", "USDT", "TRC20", "2")},
		{"deposit from a payout", "23503 wallet_deposit_source", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "PAYOUT") + walletDeposit("d9", "t9", "NULL", "USDT", "TRC20", "1")},
		{"deposit called a payout", "23514 wallet_deposits_transfer_kind_check", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "PAYOUT") + strings.NewReplacer("transfer_id,", "transfer_id,transfer_kind,", "'t9',", "'t9','PAYOUT',").Replace(walletDeposit("d9", "t9", "NULL", "USDT", "TRC20", "1"))},
		{"deposit of gas", "23514 wallet_deposits_currency_check", walletTransfer("t9", "TRX", "TRC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "'w1'", "TRX", "TRC20", "1")},
		{"deposit for nobody known", "LP014 somebody else", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT") + walletDeposit("d9", "t9", "'w9'", "USDT", "TRC20", "1")},
		{"deposit starts available", "LP013 cannot start", walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT") + strings.NewReplacer("network,amount)", "network,amount,status,confirmations,required_confirmations,policy_version)", "'TRC20',1)", "'TRC20',1,'KYT_PENDING',0,0,1)", "'OBSERVED'", "'KYT_PENDING'").Replace(walletDeposit("d9", "t9", "'w1'", "USDT", "TRC20", "1"))},
		{"deposit without an event", "LP016 needs its event", arrive("USDT", "5") + "UPDATE wallet_deposits SET status='CONFIRMING',revision=2 WHERE deposit_id='d9'"},
		{"deposit event names another state", "LP016 needs its event", arrive("USDT", "5") + strings.Replace(walletStep("deposit", "d9", "CONFIRMING", ""), "'CONFIRMING','worker'", "'KYT_PENDING','worker'", 1)},
		{"deposit event without a change", "LP016 needs its change", "INSERT INTO wallet_deposit_events(entity_id,deposit_id,revision,from_status,to_status,actor) VALUES('issuer','d3',4,'COMPLIANCE_HOLD','RETURNING','worker')"},
		{"deposit event out of order", "LP013 does not continue", "INSERT INTO wallet_deposit_events(entity_id,deposit_id,revision,from_status,to_status,actor) VALUES('issuer','d3',4,'OBSERVED','RETURNING','worker')"},
		{"deposit event skips a revision", "LP013 must continue", "INSERT INTO wallet_deposit_events(entity_id,deposit_id,revision,from_status,to_status,actor) VALUES('issuer','d3',9,NULL,'RETURNING','worker')"},
		{"deposit event rewritten", "LP003", "UPDATE wallet_deposit_events SET actor='other'"},
		{"deposit saved over a newer one", "LP013 changed by someone else", "UPDATE wallet_deposits SET status='RETURNING',revision=3 WHERE deposit_id='d3'"},
		{"deposit amount changed", "LP013 cannot be taken back", "UPDATE wallet_deposits SET amount=9 WHERE deposit_id='d3'"},
		{"credited deposit credited again", "LP013 was already decided", "UPDATE wallet_deposits SET revision=5,journal_id=journal_id WHERE deposit_id='d1'"},
		{"credited deposit goes back", "LP013 cannot move", strings.Replace(walletStep("deposit", "d1", "KYT_PENDING", "journal_id=NULL"), ",journal_id=NULL", "", 1)},
		{"screening result replaced", "LP013 was already decided", walletStep("deposit", "d1", "AVAILABLE", "kyt_result='HIGH_RISK'")},
		{"name check replaced", "LP013 was already decided", walletStep("deposit", "d2", "AVAILABLE", "name_result='MATCHED'")},
		{"deposit moved to another customer", "LP014 somebody else", walletStep("deposit", "d1", "AVAILABLE", "wallet_account_id='w2'")},
		{"claimed deposit moved to another customer", "LP013 was already decided", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()") + ";" + walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w1'")},
		{"confirmations counted again", "LP013 was already decided", walletStep("deposit", "d1", "AVAILABLE", "confirmations=4")},
		{"reason of a hold forgotten", "LP013 cannot be taken back", walletStep("deposit", "d5", "COMPLIANCE_HOLD", "hold_reasons='{HIGH_RISK}'")},
		{"hold for no reason", "23514 wallet_deposit_reasons", ready("USDT") + postWallet("WALLET_DEPOSIT_HOLD", "d9", "hold", "USDT", "D wallet:vault 5", "C wallet:w1:hold 5") + walletStep("deposit", "d9", "COMPLIANCE_HOLD", "held=5,remaining=5,journal_id="+journalOf("WALLET_DEPOSIT_HOLD", "d9", "hold"))},
		{"hold for an unknown reason", "23514 wallet_deposits_hold_reasons_check", walletStep("deposit", "d5", "COMPLIANCE_HOLD", "hold_reasons=hold_reasons||'{OTHER}'")},
		{"wire credited without a screening", "23514 wallet_deposit_cleared", ready("USD") + credit("WALLET_DEPOSIT", "d9", "USD", "5", "wallet:w1") + open("name_result='MATCHED'")},
		{"wire credited without its sender", "23514 wallet_deposit_cleared", ready("USD") + credit("WALLET_DEPOSIT", "d9", "USD", "5", "wallet:w1") + open("kyt_result='PASSED'")},
		{"policy of one person", "23514 channel_registration_two_people", strings.NewReplacer("n,1,", "n,2,", "'lead'", "'admin'").Replace(depositPolicies)},
		{"policy that counts to nothing", "23514 wallet_deposit_policy_count", strings.NewReplacer("n,1,", "n,2,", ",3,1,", ",0,1,").Replace(depositPolicies)},
		{"policy with a number that nobody counts to", "23514 wallet_deposit_policy_count", strings.NewReplacer("n,1,", "n,2,", "PROVIDER_AND_COUNT", "PROVIDER").Replace(depositPolicies)},
		{"deposit policy version skipped", "LP013 must continue", strings.Replace(depositPolicies, "n,1,", "n,3,", 1)},
		{"credit that no deposit names", "LP014 no deposit names", credit("WALLET_DEPOSIT", "d99", "USD", "5", "wallet:w1")},
		{"deposit policy that nobody has approved", "LP013 nobody has approved", "INSERT INTO wallet_deposit_policies(entity_id,network,version,finality,confirmations,minimum,recheck_hours,registration,requested_by,approved_by) VALUES('issuer','TRC20',2,'PROVIDER_AND_COUNT',1,1,24,'policy-TRC20-1','admin','lead')"},
		{"deposit policy rewritten", "LP003", "UPDATE wallet_deposit_policies SET minimum=2"},
		{"final money without a count", "23514 wallet_deposit_confirmed", arrive("USDT", "5") + walletStep("deposit", "d9", "KYT_PENDING", "")},
		{"final money without its policy", "23514 wallet_deposit_final", arrive("USDT", "5") + walletStep("deposit", "d9", "KYT_PENDING", "confirmations=3,required_confirmations=3")},
		{"final money without what was required", "23514 wallet_deposit_final", arrive("USD", "5") + walletStep("deposit", "d9", "KYT_PENDING", "confirmations=3")},
		{"final money under a policy that nobody approved", "23503 wallet_deposits_entity_id_network_policy_version_fkey", arrive("USDT", "5") + walletStep("deposit", "d9", "KYT_PENDING", "confirmations=3,required_confirmations=3,policy_version=2")},
		{"hold size changed", "LP013 cannot be taken back", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "held=0,remaining=0")},
		{"credit before confirmation", "23514 wallet_deposit_confirmed", arrive("USDT", "5") + walletStep("deposit", "d9", "KYT_PENDING", "confirmations=2,required_confirmations=3,policy_version=1")},
		{"credit without screening", "23514 wallet_deposit_cleared", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w1") + open("held=0")},
		{"credit of a risky deposit", "23514 wallet_deposit_cleared", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w1") + open("kyt_result='HIGH_RISK'")},
		{"credit of another name", "23514 wallet_deposit_cleared", ready("USD") + credit("WALLET_DEPOSIT", "d9", "USD", "5", "wallet:w1") + open("kyt_result='PASSED',name_result='MISMATCHED'")},
		{"credit without a journal", "23514 wallet_deposit_posted", ready("USDT") + walletStep("deposit", "d9", "AVAILABLE", "kyt_result='PASSED'")},
		{"credit to nobody", "23514 wallet_deposit_owner", walletAction("a9", "d3", "USDT", "RETURN", "50") + walletStep("deposit", "d3", "AVAILABLE", "released=50,remaining=0")},
		{"credit of another amount", "LP014 journal moved another amount", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "6", "wallet:w1") + open("kyt_result='PASSED'")},
		{"credit to another customer", "LP014 another customer", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w2") + open("kyt_result='PASSED'")},
		{"credit into the hold", "LP014 another customer", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w1:hold") + open("kyt_result='PASSED'")},
		{"credit in another currency", "LP014 another customer", ready("USDT") + strings.Replace(credit("WALLET_DEPOSIT", "d9", "USD", "5", "wallet:w1"), "wallet:bank", "wallet:vault", 1) + open("kyt_result='PASSED'")},
		{"credit with another deposit's journal beside its own", "LP014 another event", ready("USDT") + credit("WALLET_DEPOSIT", "d9", "USDT", "5", "wallet:w1") + credit("WALLET_DEPOSIT", "d8", "USDT", "5", "wallet:w1") + strings.Replace(open("kyt_result='PASSED'"), "reference='d9'", "reference='d8'", 1)},
		{"credit paid by the customer", "LP014 journal moved another amount", ready("USDT") + postWallet("WALLET_DEPOSIT", "d9", "credit", "USDT", "D wallet:w1 1", "D wallet:vault 5", "C wallet:w1 5", "C wallet:bank 1") + open("kyt_result='PASSED'")},
		{"credit with a cost", "LP014 nobody reported", ready("USDT") + postWallet("WALLET_DEPOSIT", "d9", "credit", "USDT", "D wallet:vault 4", "D wallet:cost 1", "C wallet:w1 5") + open("kyt_result='PASSED'")},
		{"credit with another currency beside it", "LP014 journal moved another amount", ready("USDT") + postWallet("WALLET_DEPOSIT", "d9", "credit", "USDT", "D wallet:vault 5", "C wallet:w1 5", "D wallet:bank 1 USD", "C wallet:vault 1 USD") + open("kyt_result='PASSED'")},
		{"credit by another event", "LP014 another event", ready("USDT") + credit("WALLET_CONVERT", "d9", "USDT", "5", "wallet:w1") + strings.Replace(open("kyt_result='PASSED'"), "event_kind='WALLET_DEPOSIT'", "event_kind='WALLET_CONVERT'", 1)},
		{"credit with another deposit's journal", "LP014 another event", ready("USDT") + credit("WALLET_DEPOSIT", "d8", "USDT", "5", "wallet:w1") + strings.Replace(open("kyt_result='PASSED'"), "reference='d9'", "reference='d8'", 1)},
		{"second credit under one deposit number", "23505 journals_one_wallet_deposit", postWallet("WALLET_DEPOSIT_HOLD", "d1", "again", "USDT", "D wallet:vault 1", "C wallet:w1:hold 1")},
		{"hold split does not add up", "23514 wallet_deposit_split", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "remaining=49")},
		{"hold of a part", "23514 wallet_deposit_split", ready("USDT") + postWallet("WALLET_DEPOSIT_HOLD", "d9", "hold", "USDT", "D wallet:vault 5", "C wallet:w1:hold 5") + walletStep("deposit", "d9", "COMPLIANCE_HOLD", "hold_reasons='{HIGH_RISK}',held=4,remaining=4,journal_id="+journalOf("WALLET_DEPOSIT_HOLD", "d9", "hold"))},
		{"returned with money left", "23514 wallet_deposit_hold", walletStep("deposit", "d4", "RETURNED", "returned=40,remaining=60")},
		{"claim without approval", "LP013 approved claim", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w2'")},
		{"claim without evidence", "23514 wallet_deposit_claim", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w2',claimed_by='lead'")},
		{"claim replaced", "LP013 was already decided", walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()") + ";" + walletStep("deposit", "d3", "COMPLIANCE_HOLD", "claimed_by='other'")},
		{"return and release together", "23505 wallet_hold_one_action", walletAction("a8", "d5", "USDT", "RETURN", "70") + walletAction("a9", "d5", "USDT", "RELEASE", "70")},
		{"release of money on its way back", "LP013 cannot be used", walletAction("a9", "d4", "USDT", "RELEASE", "100")},
		{"release of a part", "LP013 cannot be used", walletAction("a9", "d5", "USDT", "RELEASE", "60")},
		{"release to nobody", "LP013 cannot be used", walletAction("a9", "d3", "USDT", "RELEASE", "50")},
		{"return of too much", "LP013 cannot be used", walletAction("a9", "d5", "USDT", "RETURN", "71")},
		{"return of nothing", "23514 wallet_hold_moves", walletAction("a9", "d5", "USDT", "RETURN", "0")},
		{"action in another currency", "23503 wallet_hold_actions_entity_id_deposit_id_currency_fkey", walletAction("a9", "d5", "USD", "RETURN", "70")},
		{"action by one person", "23514 wallet_hold_two_people", strings.Replace(walletAction("a9", "d5", "USDT", "RETURN", "70"), "'lead'", "'compliance'", 1)},
		{"action starts completed", "LP013 cannot start", strings.NewReplacer("evidence_reference)", "evidence_reference,status)", "'case-a9')", "'case-a9','CANCELLED')").Replace(walletAction("a9", "d5", "USDT", "RETURN", "70"))},
		{"action rewritten", "LP003", "UPDATE wallet_hold_actions SET approved_by='other' WHERE action_id='a4'"},
		{"completed action reopened", "LP013 cannot move", "UPDATE wallet_hold_actions SET status='PENDING',settled=0,journal_id=NULL WHERE action_id='a2'"},
		{"released without a journal", "23514 wallet_hold_result", walletAction("a9", "d5", "USDT", "RELEASE", "70") + "UPDATE wallet_hold_actions SET status='COMPLETED',settled=70 WHERE action_id='a9'"},
		{"released to another customer", "LP014 another customer", walletAction("a9", "d5", "USDT", "RELEASE", "70") + release("a9", "70", "wallet:w2:hold", "wallet:w1")},
		{"released from the common hold", "LP014 another customer", walletAction("a9", "d5", "USDT", "RELEASE", "70") + release("a9", "70", "wallet:nobody", "wallet:w2")},
		{"released one of seventy", "LP014 journal moved another amount", walletAction("a9", "d5", "USDT", "RELEASE", "70") + postWallet("WALLET_HOLD_RELEASE", "a9", "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 1", "C wallet:vault 69") + done("a9", "RELEASE", "70")},
		{"released with a payment beside it", "LP014 journal moved another amount", walletAction("a9", "d5", "USDT", "RELEASE", "70") + postWallet("WALLET_HOLD_RELEASE", "a9", "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70", "D wallet:vault 5", "C wallet:bank 5") + done("a9", "RELEASE", "70")},
		{"released backwards", "LP014 journal moved another amount", walletAction("a9", "d5", "USDT", "RELEASE", "70") + postWallet("WALLET_HOLD_RELEASE", "a9", "release", "USDT", "D wallet:w2 70", "C wallet:w2:hold 70") + done("a9", "RELEASE", "70")},
		{"released in another currency", "LP014 journal moved another amount", walletAction("a9", "d5", "USDT", "RELEASE", "70") + postWallet("WALLET_HOLD_RELEASE", "a9", "release", "USD", "D wallet:w2:hold 70", "C wallet:w2 70") + done("a9", "RELEASE", "70")},
		{"released but still on hold", "LP016 its actions disagree", walletAction("a9", "d5", "USDT", "RELEASE", "70") + release("a9", "70", "wallet:w2:hold", "wallet:w2")},
		{"available without a release", "LP016 its actions disagree", walletStep("deposit", "d5", "AVAILABLE", "released=70,remaining=0")},
		{"returning without a payment order", "LP016 its actions disagree", walletStep("deposit", "d5", "RETURNING", "")},
		{"return ends before its payment", "LP013 has not ended", postWallet("WALLET_HOLD_RETURN", "a4", "return", "USDT", "D wallet:w2:hold 100", "C wallet:vault 100") + "UPDATE wallet_hold_actions SET status='COMPLETED',settled=100,journal_id=" + journalOf("WALLET_HOLD_RETURN", "a4", "return") + " WHERE action_id='a4'"},
		{"return cancelled before its payment", "LP013 has not ended", "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a4'"},
		{"return without any payment", "LP013 has not ended", walletAction("a9", "d5", "USDT", "RETURN", "70") + postWallet("WALLET_HOLD_RETURN", "a9", "return", "USDT", "D wallet:w2:hold 70", "C wallet:vault 70") + "UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id=" + journalOf("WALLET_HOLD_RETURN", "a9", "return") + " WHERE action_id='a9'"},
		{"second payment for one return", "23505 wallet_payout_return", giveBack + "'r9','HOLD_RETURN','a4','USDT','TRC20','pool',100,~origin~,1)"},
		{"return payment too large", "LP014 does not permit", walletAction("a9", "d5", "USDT", "RETURN", "70") + giveBack + "'r9','HOLD_RETURN','a9','USDT','TRC20','pool',71,~origin~,1)"},
		{"return payment in another currency", "LP014 does not permit", walletAction("a9", "d5", "USDT", "RETURN", "70") + giveBack + "'r9','HOLD_RETURN','a9','USD','USD_ABA','pool',70,~origin~,1)"},
		{"payment of nothing", "23514 wallet_payout_moves", walletAction("a9", "d5", "USDT", "RETURN", "70") + giveBack + "'r9','HOLD_RETURN','a9','USDT','TRC20','pool',0,~origin~,1)"},
		{"payment for a release", "LP014 does not permit", walletAction("a9", "d5", "USDT", "RELEASE", "70") + giveBack + "'r9','HOLD_RETURN','a9','USDT','TRC20','pool',70,~origin~,1)"},
		{"return without a target", "23514 wallet_payout_target", walletAction("a9", "d5", "USDT", "RETURN", "70") + giveBack + "'r9','HOLD_RETURN','a9','USDT','TRC20','pool',70,NULL,NULL)"},
	}
}

func withdrawalRefusals() []refusal {
	refund := func(id, to, reason string, amount string) string {
		return postWallet("WALLET_WITHDRAW_RELEASE", id, "release", "USDT", "D wallet:w1:frozen "+amount, "C wallet:w1 "+amount) +
			walletStep("withdrawal", id, to, "released=released+"+amount+",remaining_frozen=remaining_frozen-"+amount+",failure_reason='"+reason+"',completed_at=now()", "released="+amount, "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", id, "release"))
	}
	pay := func(kind, id, to, set, settled, fee string) string {
		entry, posted := walletSettle(id, "more", kind, settled, fee, "("+settled+"+"+fee+")")
		return entry + walletStep("withdrawal", id, to, set, "settled="+settled, "charged_fee="+fee, "journal_id="+posted)
	}
	// The same journal of two lines with others in their place.
	recount := func(sql, lines, old, next string) string {
		return strings.NewReplacer(old, next, "#,2)", "#,"+lines+")", "j.id,2,", "j.id,"+lines+",").Replace(sql)
	}
	// What the provider reported about the payment of x6.
	paid := func(amount string) string { return walletFact("p-x6", "1", "998", "PARTIAL", amount, "0") + ";" }
	partial := "WALLET_WITHDRAW_PARTIAL"
	request, x9 := walletRequest("W-x9", "client-x9"), "INSERT INTO wallet_withdrawal_events"
	x4 := walletRequest("W-x4", "client-x4") // Every case takes it anew, and may judge it.
	fact := walletFact("p-x6", "1", "998", "SUCCEEDED", "998", "0")
	limits := func(single string) string {
		return "SELECT test_publish('limits-2','WITHDRAW_LIMITS','USDT'," + policyLimits(single, "20000", "20000", "50000", "24", "NULL") + ");"
	}
	fees := func(rail, fixed string) string {
		return "SELECT test_publish('fees-3','WITHDRAW_FEES','" + rail + "'," + policyFees(fixed, "0.001", "10", "50000") + ");"
	}
	policy := "INSERT INTO withdraw_auto_policies(entity_id,currency,version,single_limit,client_day_limit,global_hour_limit,global_day_limit,target_cooldown_hours,requested_by,approved_by,proposal_id) VALUES('issuer','USDT',"
	return []refusal{
		{"request number with other content", "23505 wallet_withdrawal_request", walletRequest("W-x9", "client-x1")},
		{"request changed", "LP003", "UPDATE wallet_withdrawals SET requested=1 WHERE withdrawal_id='W-x8'"},
		{"request sent elsewhere", "LP003", "UPDATE wallet_withdrawals SET beneficiary_id='b3' WHERE withdrawal_id='W-x8'"},
		{"request to a deleted target", "LP013 not open", strings.Replace(request, "'b1'", "'b3'", 1)},
		{"request to another customer's target", "LP013 not open", strings.Replace(request, "'b1'", "'b2'", 1)},
		{"request on another rail", "23503 wallet_withdrawal_target", fees("ERC20", "1") + strings.NewReplacer("'TRC20'", "'ERC20'", "'USDT',1,1000", "'USDT',3,1000").Replace(request)},
		{"request on a rail without a fee", "LP013 not the fee of now", strings.Replace(request, "'TRC20'", "'ERC20'", 1)},
		{"request under an earlier fee", "LP013 not the fee of now", fees("TRC20", "1") + request},
		{"request under the fee of another bearer", "LP013 not the fee of now", strings.NewReplacer("rail,currency", "rail,charge_bearer,currency", "'b1','TRC20','USDT',1,1000,2", "'b4','USD_SWIFT','OUR','USD',2,1000,25", "1000,'USDT'", "1000,'USD'").Replace(request)},
		{"request below the least amount", "LP013 does not take", strings.NewReplacer("1000,2,1000", "9.999999,1.01,9.999999", "1000,'USDT'", "9.999999,'USDT'").Replace(request)},
		{"request above the largest amount", "LP013 does not take", strings.NewReplacer("1000,2,1000", "50000.000001,51.000001,50000.000001", "1000,'USDT'", "50000.000001,'USDT'").Replace(request)},
		{"request with a lower fee", "LP014 published fee", strings.Replace(request, "1000,2,1000", "1000,1.999999,1000", 1)},
		{"request with a higher fee", "LP014 published fee", strings.Replace(request, "1000,2,1000", "1000,2.000001,1000", 1)},
		{"request from a suspended account", "LP013 not open", "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1';" + request},
		{"request freezes another amount", "LP014 journal moved another amount", strings.Replace(request, "1000,2,1000", "999,1.999,999", 1)},
		{"request freezes another customer", "LP014 another customer", strings.NewReplacer("wallet:w1:frozen", "wallet:w2:frozen", "wallet:w1'", "wallet:w2'").Replace(request)},
		{"request thaws instead", "LP014 another customer", strings.NewReplacer("'D'", "'C'", "'C'", "'D'").Replace(request)},
		{"request freezes one of a thousand", "LP014 journal moved another amount", recount(request, "3", "(2,'C','wallet:w1:frozen',1000,'USDT')", "(2,'C','wallet:w1:frozen',1,'USDT'),(3,'C','wallet:vault',999,'USDT')")},
		{"request frozen in another currency", "LP014 journal moved another amount", strings.NewReplacer("'wallet:w1',1000,'USDT'", "'wallet:w1',1000,'USD'", "'wallet:w1:frozen',1000,'USDT'", "'wallet:w1:frozen',1000,'USD'").Replace(request)},
		{"request starts approved", "LP013 cannot start", strings.NewReplacer("freeze_journal_id)", "freeze_journal_id,status)", "purpose='freeze'))", "purpose='freeze'),'PENDING_PAYOUT')").Replace(request)},
		{"request without an event", "LP016 needs its event", request[:strings.Index(request, x9)]},
		{"withdrawal event names another state", "LP016 needs its event", x4 + walletQuota + "'W-x4','w1','USDT',1000,1);" + strings.Replace(walletStep("withdrawal", "W-x4", "PENDING_PAYOUT", "", "policy_version=1", "reasons='{SINGLE_LIMIT}'"), "'PENDING_PAYOUT','worker'", "'PENDING_REVIEW','worker'", 1)},
		{"withdrawal event without a change", "LP016 needs its change", x4 + x9 + "(entity_id,withdrawal_id,revision,from_status,to_status,actor,policy_version) VALUES('issuer','W-x4',2,'FROZEN_EVALUATING','PENDING_PAYOUT','worker',1)"},
		{"withdrawal event out of order", "LP013 does not continue", x4 + x9 + "(entity_id,withdrawal_id,revision,from_status,to_status,actor) VALUES('issuer','W-x4',2,'PENDING_REVIEW','PENDING_PAYOUT','worker')"},
		{"withdrawal event skips a revision", "LP013 must continue", x4 + x9 + "(entity_id,withdrawal_id,revision,from_status,to_status,actor) VALUES('issuer','W-x4',3,NULL,'PENDING_PAYOUT','worker')"},
		{"withdrawal event rewritten", "LP003", "UPDATE wallet_withdrawal_events SET settled=1"},
		{"withdrawal saved over a newer one", "LP013 changed by someone else", x4 + "UPDATE wallet_withdrawals SET status='PENDING_REVIEW',revision=1 WHERE withdrawal_id='W-x4'"},
		{"withdrawal split does not add up", "23514 wallet_withdrawal_split", paid("600") + pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600", "600", "0")},
		{"settled includes the fee", "23514 wallet_withdrawal_net", "SET LOCAL session_replication_role=replica;UPDATE wallet_withdrawals SET status='PARTIAL_SETTLED',settled=999,remaining_frozen=1 WHERE withdrawal_id='W-x6'"},
		{"fee above the quote", "23514 wallet_withdrawal_net", paid("600") + pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,charged_fee=3,remaining_frozen=397", "600", "3")},
		{"completed in part", "23514 wallet_withdrawal_stage", walletFact("p-x6", "1", "998", "PARTIAL", "600", "398") + ";UPDATE wallet_payouts SET status='PARTIAL_PAID' WHERE payout_id='p-x6';" + pay("WALLET_WITHDRAW_SETTLE", "W-x6", "COMPLETED", "settled=600,charged_fee=2,remaining_frozen=398,completed_at=now()", "600", "2")},
		{"fee without a payment", "23514 wallet_withdrawal_stage", pay(partial, "W-x6", "UNKNOWN_RECONCILING", "charged_fee=1,remaining_frozen=999", "0", "1")},
		{"settled before it was sent", "LP014 report another amount", pay(partial, "W-x5", "SENT_PROCESSING", "settled=600,remaining_frozen=400", "600", "0")},
		{"refund while the payment is unknown", "LP013 may still use", refund("W-x6", "FAILED_REFUNDED", "NETWORK_REJECTED", "1000")},
		{"refund while the payment is ready", "LP013 may still use", walletStep("withdrawal", "W-x5", "UNKNOWN_RECONCILING", "") + ";" + refund("W-x5", "FAILED_REFUNDED", "NETWORK_REJECTED", "1000")},
		{"refund after the payment succeeded", "LP013 may still use", fact + ";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p-x6';" + refund("W-x6", "FAILED_REFUNDED", "NETWORK_REJECTED", "1000")},
		{"partial payment above its report", "LP014 report another amount", paid("600") + pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=601,remaining_frozen=399", "601", "0")},
		{"payment taken back", "LP013 cannot be taken back", walletStep("withdrawal", "W-x2", "PARTIAL_REFUNDED", "settled=500,released=499")},
		{"fee taken back", "LP013 cannot be taken back", walletStep("withdrawal", "W-x2", "PARTIAL_REFUNDED", "charged_fee=0,settled=601")},
		{"refund taken back", "LP013 cannot be taken back", walletStep("withdrawal", "W-x3", "REJECTED_REFUNDED", "released=999,remaining_frozen=1")},
		{"bank return taken back", "LP013 cannot be taken back", walletStep("withdrawal", "W-x1", "COMPLETED", "returned=0")},
		{"completed becomes failed", "LP013 cannot move from COMPLETED", walletStep("withdrawal", "W-x1", "FAILED_REFUNDED", "")},
		{"completed becomes unknown", "LP013 cannot move from COMPLETED", walletStep("withdrawal", "W-x1", "UNKNOWN_RECONCILING", "")},
		{"refused is approved", "LP013 cannot move from REJECTED_REFUNDED", walletStep("withdrawal", "W-x3", "PENDING_PAYOUT", "")},
		{"failed is sent again", "LP013 cannot move from FAILED_REFUNDED", walletStep("withdrawal", "W-x7", "DISPATCHING", "")},
		{"partly refunded completes", "LP013 cannot move from PARTIAL_REFUNDED", walletStep("withdrawal", "W-x2", "COMPLETED", "")},
		{"approval is skipped", "LP013 cannot move from FROZEN_EVALUATING", x4 + walletStep("withdrawal", "W-x4", "DISPATCHING", "", "policy_version=1", "reasons='{SINGLE_LIMIT}'")},
		{"end time rewritten", "LP013 was already decided", walletStep("withdrawal", "W-x1", "COMPLETED", "completed_at=now()")},
		{"end without a time", "23514 wallet_withdrawal_ended", x4 + walletManual("W-x4") + ";" + strings.Replace(refund("W-x4", "REJECTED_REFUNDED", "REVIEW_REJECTED", "1000"), ",completed_at=now()", "", 1)},
		{"refund without a reason", "23514 wallet_withdrawal_reason", x4 + walletManual("W-x4") + ";" + strings.Replace(refund("W-x4", "REJECTED_REFUNDED", "REVIEW_REJECTED", "1000"), "'REVIEW_REJECTED'", "NULL", 1)},
		{"reason on an open request", "23514 wallet_withdrawal_reason", walletStep("withdrawal", "W-x6", "UNKNOWN_RECONCILING", "failure_reason='BANK_REJECTED'")},
		{"bank returns more than was paid", "23514 wallet_withdrawal_returned", walletStep("withdrawal", "W-x1", "COMPLETED", "returned=999")},
		{"bank returns an open payment", "23514 wallet_withdrawal_returned", walletStep("withdrawal", "W-x6", "UNKNOWN_RECONCILING", "returned=0.5,settled=0,failure_reason='RETURNED_TO_SENDER'")},
		{"step without its journal", "23514 wallet_withdrawal_event_step", walletStep("withdrawal", "W-x6", "PARTIAL_SETTLED", "settled=600,remaining_frozen=400", "settled=600")},
		{"step with two journals in one", "LP014 journal moved another amount", postWallet("WALLET_WITHDRAW_RELEASE", "W-x6", "both", "USDT", "D wallet:w1:frozen 1000", "C wallet:vault 600", "C wallet:w1 400") + walletStep("withdrawal", "W-x6", "PARTIAL_REFUNDED", "settled=600,released=400,remaining_frozen=0", "settled=600", "released=400", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", "W-x6", "both"))},
		{"step that pays and refunds", "23514 wallet_withdrawal_event_step", postWallet("WALLET_WITHDRAW_RELEASE", "W-x6", "both", "USDT", "D wallet:w1:frozen 400", "C wallet:w1 400") + walletStep("withdrawal", "W-x6", "PARTIAL_REFUNDED", "settled=600,released=400,remaining_frozen=0", "settled=600", "released=400", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", "W-x6", "both"))},
		{"step of another amount", "LP014 journal moved another amount", strings.Replace(pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,remaining_frozen=400", "600", "0"), "'worker',600", "'worker',599", 1)},
		{"refund of one of a thousand", "LP014 journal moved another amount", x4 + walletManual("W-x4") + ";" + recount(refund("W-x4", "REJECTED_REFUNDED", "REVIEW_REJECTED", "1000"), "3", "(2,'C','wallet:w1',1000,'USDT')", "(2,'C','wallet:w1',1,'USDT'),(3,'C','wallet:vault',999,'USDT')")},
		{"refund backwards", "LP014 journal moved another amount", x4 + walletManual("W-x4") + ";" + strings.NewReplacer("'D','wallet:w1:frozen'", "'C','wallet:w1:frozen'", "'C','wallet:w1'", "'D','wallet:w1'").Replace(refund("W-x4", "REJECTED_REFUNDED", "REVIEW_REJECTED", "1000"))},
		{"refund with a cost beside it", "LP014 journal moved another amount", x4 + walletManual("W-x4") + ";" + recount(refund("W-x4", "REJECTED_REFUNDED", "REVIEW_REJECTED", "1000"), "4", "(2,'C','wallet:w1',1000,'USDT')", "(2,'C','wallet:w1',1000,'USDT'),(3,'D','wallet:cost',1,'USDT'),(4,'C','wallet:vault',1,'USDT')")},
		{"fee booked as paid", "LP014 journal moved another amount", paid("600") + strings.Replace(pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "600", "1"), "'wallet:fee'", "'wallet:vault'", 1)},
		{"payment booked as a fee", "LP014 journal moved another amount", paid("600") + strings.NewReplacer("'wallet:vault',600", "'wallet:vault',500", "'wallet:fee',1", "'wallet:fee',101").Replace(pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "600", "1"))},
		{"fee booked as another income", "LP014 journal moved another amount", paid("600") + strings.Replace(pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "600", "1"), "'wallet:fee'", "'wallet:recovery'", 1)},
		{"fee booked as a refund of costs", "LP014 journal moved another amount", paid("600") + strings.Replace(pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "600", "1"), "'wallet:fee'", "'wallet:cost'", 1)},
		{"step by another event", "LP014 another event", pay("WALLET_WITHDRAW_SETTLE", "W-x6", "PARTIAL_SETTLED", "settled=600,remaining_frozen=400", "600", "0")},
		{"step differs from the withdrawal", "LP016 its events disagree", paid("601") + pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=601,remaining_frozen=399", "600", "0")},
		{"one journal for two steps", "23505 wallet_withdrawal_event_journal", paid("300") + pay(partial, "W-x6", "PARTIAL_SETTLED", "settled=300,remaining_frozen=700", "300", "0") + ";" + walletFact("p-x6", "2", "998", "PARTIAL", "600", "0") + ";" +
			walletStep("withdrawal", "W-x6", "PARTIAL_SETTLED", "settled=600,remaining_frozen=400", "settled=300", "journal_id="+journalOf(partial, "W-x6", "more"))},
		{"quota released while in use", "LP013 still in use", "UPDATE withdraw_quota_reservations SET released_at=now() WHERE withdrawal_id='W-x8'"},
		{"quota released again", "LP013 was already decided", "UPDATE withdraw_quota_reservations SET released_at=now() WHERE withdrawal_id='W-x7'"},
		{"quota taken again", "LP013 was already decided", "UPDATE withdraw_quota_reservations SET released_at=NULL WHERE withdrawal_id='W-x7'"},
		{"quota reserved as released", "LP013 still in use", x4 + strings.Replace(walletQuota, "policy_version)", "policy_version,released_at)", 1) + "'W-x4','w1','USDT',1000,1,now())"},
		{"quota of another amount", "23503 withdraw_quota_source", x4 + walletQuota + "'W-x4','w1','USDT',999,1)"},
		{"quota without a policy", "LP013 limits of now", x4 + walletQuota + "'W-x4','w1','USDT',1000,2)"},
		{"quota above one payment", "LP013 limits of now", limits("999") + x4 + walletQuota + "'W-x4','w1','USDT',1000,2)"},
		{"quota by earlier limits", "LP013 limits of now", limits("1000") + x4 + walletQuota + "'W-x4','w1','USDT',1000,1)"},
		{"quota after a stop", "LP013 limits of now", "SELECT test_stop('limits-0','WITHDRAW_LIMITS','USDT'," + policyLimits("0", "0", "0", "0", "24", "NULL") + ");" + x4 + walletQuota + "'W-x4','w1','USDT',1000,2)"},
		{"quota for what a person decides", "LP013 not being judged", x4 + walletManual("W-x4") + ";" + walletQuota + "'W-x4','w1','USDT',1000,1)"},
		{"paid by itself without a quota", "LP013 belongs to what goes out", x4 + walletStep("withdrawal", "W-x4", "PENDING_PAYOUT", "", "policy_version=1")},
		{"decided by a person with a quota", "LP013 belongs to what goes out", x4 + walletQuota + "'W-x4','w1','USDT',1000,1);" + walletManual("W-x4")},
		{"judged by earlier limits", "LP013 not the limits of now", limits("1000") + x4 + walletManual("W-x4")},
		{"judged as if there were no limits", "LP013 not the limits of now", x4 + strings.NewReplacer("'{TARGET_UNVERIFIED}'", "'{NO_LIMITS,GLOBAL_NOT_ASSESSED}'", ",'worker',1,", ",'worker',NULL,").Replace(walletManual("W-x4"))},
		{"quota reduced", "LP003", "UPDATE withdraw_quota_reservations SET amount=1"},
		{"policy rewritten", "LP003", "UPDATE withdraw_auto_policies SET single_limit=9"},
		{"policy version repeated", "LP013 must continue", policy + "1,1,1,1,1,24,'admin','lead','limits-1')"},
		{"policy version skipped", "LP013 must continue", policy + "3,1,1,1,1,24,'admin','lead','limits-1')"},
		{"policy by one person", "23514 withdraw_policy_two_people", policy + "2,1,1,1,1,24,'admin','admin','limits-1')"},
		{"policy limits crossed", "23514 withdraw_policy_order", policy + "2,2,1,3,3,24,'admin','lead','limits-1')"},
		{"policy for gas", "23514 withdraw_auto_policies_currency_check", strings.Replace(policy, "'USDT'", "'TRX'", 1) + "1,1,1,1,1,24,'admin','lead','limits-1')"},
		{"policy too precise", "23514 withdraw_auto_policies_client_day_limit_amount", policy + "2,1,1.0000001,2,3,24,'admin','lead','limits-1')"},
		{"switch version repeated", "LP013 changed by someone else", "UPDATE wallet_controls SET halted=true WHERE control='PAYOUT'"},
		{"switch version goes back", "LP013 changed by someone else", "UPDATE wallet_controls SET halted=true,version=1 WHERE control='PAYOUT'"},
		{"switch changed for no reason", "23514 wallet_controls_reason_check", "SET LOCAL session_replication_role=replica;UPDATE wallet_controls SET version=version+1,reason=' ' WHERE control='PAYOUT'"},
		{"change of a deposit without its event", "LP016 needs its event", "UPDATE wallet_deposits SET revision=revision+1 WHERE deposit_id='d3'"},
		{"change of a withdrawal without its event", "LP016 needs its event", "UPDATE wallet_withdrawals SET revision=revision+1 WHERE withdrawal_id='W-x8'"},
		{"switch removed", "LP003", "DELETE FROM wallet_controls"},
		{"switch starts late", "LP013 was already decided", "INSERT INTO wallet_controls(entity_id,control,version,halted,proposal_id,requested_by,reason) VALUES('other','WITHDRAWAL',2,false,'requests-1','admin','start')"},
		{"request while stopped", "LP013 withdrawals are stopped", halted("stop-1", "WITHDRAWAL") + ";" + walletRequest("W-x9", "client-x9")},
		{"request allowed by a temporary table", "LP013 withdrawals are stopped", halted("stop-1", "WITHDRAWAL") + ";CREATE TEMP TABLE wallet_controls ON COMMIT DROP AS SELECT 'issuer'::text AS entity_id,'WITHDRAWAL'::text AS control,false AS halted;" + walletRequest("W-x9", "client-x9")},
		{"request to a revoked target", "LP013 not open for withdrawals", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='compliance',revoke_reference='case-1' WHERE beneficiary_id='b1';" + walletRequest("W-x9", "client-x9")},
		{"request without a switch", "LP013 withdrawals are stopped", "SET LOCAL session_replication_role=replica;DELETE FROM wallet_controls WHERE control='WITHDRAWAL';SET LOCAL session_replication_role=origin;" + walletRequest("W-x9", "client-x9")},
		{"switch history invented", "LP003 write its history", "INSERT INTO wallet_control_events(entity_id,control,version,halted,proposal_id,requested_by,reason,changed_at) VALUES('issuer','PAYOUT',3,true,'payouts-1','other','fake',now())"},
		{"switch history rewritten", "LP003", "UPDATE wallet_control_events SET halted=false"},
		{"second payment", "23505 wallet_payout_withdrawal", walletPayout("p-9", "W-x5")},
		{"second payment after success", "LP014 does not permit", walletPayout("p-9", "W-x1")},
		{"payment before approval", "LP014 does not permit", x4 + walletManual("W-x4") + ";" + walletPayout("p-9", "W-x4")},
		{"payment of the fee as well", "LP014 does not permit", x4 + walletAuto("W-x4") + ";" + strings.Replace(walletPayout("p-9", "W-x4"), "998", "1000", 1)},
		{"payment of a withdrawal called a return", "23514 wallet_payout_source", strings.Replace(walletPayout("p-9", "W-x5"), "'WITHDRAWAL'", "'HOLD_RETURN'", 1)},
		{"payment of nothing known", "23503 wallet_payouts_entity_id_withdrawal_id_fkey", walletPayout("p-9", "x99")},
		{"payment enlarged", "LP003", "UPDATE wallet_payouts SET amount=2000 WHERE payout_id='p-x5'"},
		{"payment starts as sent", "LP013 cannot start", x4 + walletAuto("W-x4") + ";" + strings.NewReplacer("amount)", "amount,status,dispatched_at,dispatched_by)", "998)", "998,'DISPATCHED',now(),'worker')").Replace(walletPayout("p-9", "W-x4"))},
		{"sent before its withdrawal", "LP014 does not permit", x4 + walletAuto("W-x4") + ";" + walletPayout("p-9", "W-x4") + ";" + walletSend("p-9")},
		{"sent twice", "LP013 was already decided", walletSend("p-x6")},
		{"sending right given back", "LP013 was already decided", "UPDATE wallet_payouts SET dispatched_at=NULL WHERE payout_id='p-x6'"},
		{"sending right taken over", "LP013 was already decided", "UPDATE wallet_payouts SET dispatched_by='other' WHERE payout_id='p-x6'"},
		{"sent by nobody", "23514 wallet_payout_sent", "UPDATE wallet_payouts SET status='DISPATCHED',dispatched_at=now() WHERE payout_id='p-x5'"},
		{"sent while stopped", "LP013 payments are stopped", halted("stop-1", "PAYOUT") + ";" + walletSend("p-x5")},
		{"sent payment cancelled", "LP013 cannot move", "UPDATE wallet_payouts SET status='CANCELLED' WHERE payout_id='p-x6'"},
		{"failed payment succeeds", "LP013 decision of its own", walletFact("p-x7", "2", "998", "SUCCEEDED", "998", "0") + ";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p-x7'"},
		{"payment ends without a report", "LP013 no final report", "UPDATE wallet_payouts SET status='FAILED_UNPAID' WHERE payout_id='p-x6'"},
		{"payment ends with an open rest", "LP013 no final report", walletFact("p-x6", "1", "998", "PARTIAL", "600", "0") + ";UPDATE wallet_payouts SET status='PARTIAL_PAID' WHERE payout_id='p-x6'"},
		{"payment ends against its report", "LP013 no final report", fact + ";UPDATE wallet_payouts SET status='FAILED_UNPAID' WHERE payout_id='p-x6'"},
		{"report on an unsent payment", "LP014 never sent", walletFact("p-x5", "1", "998", "ACCEPTED", "0", "0")},
		{"report repeated", "23505 wallet_payout_fact_once", strings.Replace(walletFact("p-x7", "2", "998", "ACCEPTED", "0", "0"), "'q2'", "'q1'", 1)},
		{"report number skipped", "LP013 must continue", walletFact("p-x7", "3", "998", "ACCEPTED", "0", "0")},
		{"report on another amount", "23503 wallet_payout_fact_amount", walletFact("p-x6", "1", "999", "ACCEPTED", "0", "0")},
		{"report does not add up", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "SUCCEEDED", "600", "0")},
		{"report exceeds the payment", "23514 wallet_payout_fact_split", walletFact("p-x6", "1", "998", "PARTIAL", "600", "399")},
		{"report by a message", "23514 wallet_payout_facts_channel_check", strings.Replace(walletFact("p-x6", "1", "998", "ACCEPTED", "0", "0"), "'QUERY'", "'WEBHOOK'", 1)},
		{"report of an unknown kind", "23514 wallet_payout_facts_outcome_check", walletFact("p-x6", "1", "998", "LOST", "0", "0")},
		{"report cost without an asset", "23514 wallet_payout_fact_cost", strings.NewReplacer("observed_at)", "observed_at,cost_amount)", "now())", "now(),1)").Replace(fact)},
		{"report cost too precise", "23514 wallet_payout_facts_cost_amount_amount", strings.NewReplacer("observed_at)", "observed_at,cost_asset,cost_amount)", "now())", "now(),'TRX',1.0000001)").Replace(fact)},
		{"report rewritten", "LP003", "UPDATE wallet_payout_facts SET settled=0"},
	}
}

// Every pair below is two real sessions. The second one waits for the first to
// commit and must then lose without leaving anything.
func TestWalletCashflowRaces(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	// One external detail, reported by the webhook and by the statement at once.
	report := func(deposit, transfer string) string {
		return walletTransfer(transfer, "USDT", "TRC20", "tx-same", "100", "DEPOSIT") + strings.TrimSuffix(walletDeposit(deposit, transfer, "'w1'", "USDT", "TRC20", "100"), ";")
	}
	d.onlyOne(t, report("d8", "t8"), report("d9", "t9"), "23505 channel_transfer_once")
	d.run(t, walletStep("deposit", "d8", "KYT_PENDING", walletFinal("USDT")))
	// Two workers credit the one deposit.
	credit := func(purpose string) string {
		return "UPDATE wallet_deposits SET status='AVAILABLE',kyt_result='PASSED',revision=3,journal_id=" + journalOf("WALLET_DEPOSIT", "d8", purpose) + " WHERE deposit_id='d8'"
	}
	entry := func(purpose string) string {
		return postWallet("WALLET_DEPOSIT", "d8", purpose, "USDT", "D wallet:vault 100", "C wallet:w1 100") +
			"INSERT INTO wallet_deposit_events(entity_id,deposit_id,revision,from_status,to_status,actor) VALUES('issuer','d8',3,'KYT_PENDING','AVAILABLE','worker');" + credit(purpose)
	}
	d.onlyOne(t, entry("webhook"), entry("statement"), "23505 journals_one_wallet_deposit")
	walletBalance(t, d.database, "wallet:w1", "USDT", "-10100")

	// Return against release, each asked for by its own operator.
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")
	d.hold(t, "d6", "w2", "USDT", "TRC20", "70")
	giveBack := func(action, deposit string) string {
		return walletAction(action, deposit, "USDT", "RETURN", "70") + walletStep("deposit", deposit, "RETURNING", "")
	}
	release := func(action, deposit string) string {
		return walletAction(action, deposit, "USDT", "RELEASE", "70") + postWallet("WALLET_HOLD_RELEASE", action, "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70") +
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id=" + journalOf("WALLET_HOLD_RELEASE", action, "release") + " WHERE action_id='" + action + "';" + walletStep("deposit", deposit, "AVAILABLE", "released=70,remaining=0")
	}
	d.onlyOne(t, giveBack("a1", "d5"), release("a2", "d5"), "LP013 cannot be used")
	d.onlyOne(t, release("a3", "d6"), giveBack("a4", "d6"), "LP013 cannot be used")
	walletBalance(t, d.database, "wallet:w2:hold", "USDT", "-70")
	walletBalance(t, d.database, "wallet:w2", "USDT", "-70")

	// A double click, then the same number with other content.
	d.onlyOne(t, walletRequest("W-x1", "click")+walletAuto("W-x1"), walletRequest("W-x2", "click")+walletAuto("W-x2"), "23505 wallet_withdrawal_request")
	walletBalance(t, d.database, "wallet:w1:frozen", "USDT", "-1000")

	// A request meets the removal of its target and the suspension of its account.
	next := strings.TrimSuffix(walletRequest("W-x2", "next"), ";")
	d.run(t, beneficiary+"'b5','w1','c5',#i5#,'USDT','TRC20',~t5~,1,#t5#,'"+tronAddress+"')")
	d.onlyOne(t, "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='b5'", strings.Replace(next, "'b1'", "'b5'", 1), "LP013 not open for withdrawals")
	d.onlyOne(t, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'", next, "LP013 not open for withdrawals")
	d.run(t, "UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w1'")

	// A refusal meets the payment that is being prepared.
	d.run(t, strings.ReplaceAll(next, "'next'", "'refused'")+";"+walletAuto("W-x2"))
	refused := postWallet("WALLET_WITHDRAW_RELEASE", "W-x2", "release", "USDT", "D wallet:w1:frozen 1000", "C wallet:w1 1000") + walletStep("withdrawal", "W-x2", "REJECTED_REFUNDED",
		"released=1000,remaining_frozen=0,failure_reason='COMPLIANCE_REJECTED',completed_at=now()", "released=1000", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", "W-x2", "release")) + walletShare("W-x2")
	d.onlyOne(t, refused, walletPayout("p9", "W-x2"), "LP014 does not permit")
	d.hold(t, "d7", "w2", "USDT", "TRC20", "70")
	d.run(t, walletAction("a7", "d7", "USDT", "RETURN", "70")+walletStep("deposit", "d7", "RETURNING", ""))
	d.onlyOne(t, "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a7';"+walletStep("deposit", "d7", "COMPLIANCE_HOLD", ""),
		"INSERT INTO wallet_payouts(entity_id,payout_id,source,hold_action_id,currency,rail,provider_account,amount,target_cipher,target_key_version) VALUES('issuer','r7','HOLD_RETURN','a7','USDT','TRC20','pool',70,~origin~,1)", "LP014 does not permit")

	// Two workers take the only right to send. Then one looks for work.
	d.onlyOne(t, walletPayout("p1", "W-x1"), walletPayout("p2", "W-x1"), "23505 wallet_payout_withdrawal")
	d.run(t, walletStep("withdrawal", "W-x1", "DISPATCHING", ""))
	d.onlyOne(t, walletSend("p1"), strings.Replace(walletSend("p1"), "'worker'", "'other'", 1), "LP013 was already decided")
	d.sent(t, "W-x3")
	d.run(t, walletRequest("W-x4", "W-x4")+walletAuto("W-x4"), walletPayout("p4", "W-x4"), walletStep("withdrawal", "W-x4", "DISPATCHING", ""))
	claim := walletSend("p4") + " AND dispatched_at IS NULL"
	d.onlyOne(t, claim, claim, "")
	expect(t, d.b, "(SELECT dispatched_by='worker' FROM wallet_payouts WHERE payout_id='p1')")

	// Stop against send. Once the stop is committed nothing else leaves.
	d.run(t, walletRequest("W-x5", "W-x5")+walletAuto("W-x5"), walletPayout("p5", "W-x5"), walletStep("withdrawal", "W-x5", "DISPATCHING", ""))
	d.onlyOne(t, halted("stop-1", "PAYOUT"), walletSend("p5"), "LP013 payments are stopped")

	// A debt that is being recorded stops the request that comes with it.
	d.onlyOne(t, walletStep("deposit", "d1", "AVAILABLE", "recovery_due=10000,recovery_reference='case-1',recovery_at=now()"), strings.TrimSuffix(walletRequest("W-x9", "W-x9"), ";"), "LP013 recovered first")
	d.onlyOne(t, halted("stop-2", "WITHDRAWAL"), strings.TrimSuffix(walletRequest("W-x9", "W-x9"), ";"), "LP013 withdrawals are stopped")

	// Success and failure of one payment arrive together.
	d.run(t, walletFact("p1", "1", "998", "SUCCEEDED", "998", "0"))
	end := "UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p1'"
	d.onlyOne(t, end, strings.Replace(end, "SUCCEEDED", "FAILED_UNPAID", 1), "LP013 no final report")
	paid, paidID := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	settled := paid + walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+paidID)
	d.onlyOne(t, settled, strings.ReplaceAll(settled, "settle'", "settle-again'"), "23505 wallet_withdrawal_events_pkey")
	// The refused worker left no journal, and the frozen money left once.
	expect(t, d.b, "(SELECT count(*)=1 FROM journals WHERE event_kind='WALLET_WITHDRAW_SETTLE') AND (SELECT count(*)=1 FROM wallet_deposits WHERE deposit_id IN ('d8','d9'))")
	walletBalance(t, d.database, "wallet:w1:frozen", "USDT", "-3000")
	walletBalance(t, d.database, "wallet:w1", "USDT", "-6100")
}

// The reports decide. Every wrong end below was accepted by an earlier version.
func TestWalletPaymentReports(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	end := func(payout, status string) string {
		return "UPDATE wallet_payouts SET status='" + status + "' WHERE payout_id='" + payout + "'"
	}
	refund := func(id, to, amount string) string {
		back := postWallet("WALLET_WITHDRAW_RELEASE", id, "release", "USDT", "D wallet:w1:frozen "+amount, "C wallet:w1 "+amount) + walletStep("withdrawal", id, to,
			"released="+amount+",remaining_frozen=0,failure_reason='NETWORK_REJECTED',completed_at=now()", "released="+amount, "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", id, "release"))
		if to == "PARTIAL_REFUNDED" {
			return back
		}
		return back + walletShare(id)
	}
	complete := func(id string) string {
		entry, posted := walletSettle(id, "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
		return entry + walletStep("withdrawal", id, "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted)
	}
	paid, unpaid := func(id, n string) string { return walletFact(paymentOf(id), n, "998", "SUCCEEDED", "998", "0") }, func(id, n string) string {
		return walletFact(paymentOf(id), n, "998", "FAILED_UNPAID", "0", "998")
	}
	status := func(payout, want string) {
		t.Helper()
		expect(t, d.b, "(SELECT status='"+want+"' FROM wallet_payouts WHERE payout_id='"+payout+"')")
	}
	for _, id := range []string{"W-x1", "W-x2", "W-x3", "W-x4"} {
		d.sent(t, id)
	}
	d.run(t, walletRequest("W-x5", "client-x5")+walletAuto("W-x5"), walletPayout("p-x5", "W-x5"),
		// x1 was paid in part, x2 was not paid and x3 was reported both ways.
		walletFact("p-x1", "1", "998", "PARTIAL", "600", "398")+";"+end("p-x1", "PARTIAL_PAID"), unpaid("W-x2", "1")+";"+end("p-x2", "FAILED_UNPAID"), paid("W-x3", "1"), unpaid("W-x3", "2"))
	status("p-x3", "MANUAL_REVIEW")
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")
	giveBack := func(payout, action, amount string) string {
		return "INSERT INTO wallet_payouts(entity_id,payout_id,source,hold_action_id,currency,rail,provider_account,amount,target_cipher,target_key_version) VALUES('issuer','" + payout + "','HOLD_RETURN','" + action + "','USDT','TRC20','pool'," + amount + ",~origin~,1);"
	}
	returned := func(action, settled, fee, total string) string {
		lines := []string{"D wallet:w2:hold " + total, "C wallet:vault " + settled}
		if fee != "0" {
			lines = append(lines, "C wallet:recovery "+fee)
		}
		return postWallet("WALLET_HOLD_RETURN", action, "return", "USDT", lines...) + "UPDATE wallet_hold_actions SET status='COMPLETED',settled=" + settled + ",charged_fee=" + fee +
			",journal_id=" + journalOf("WALLET_HOLD_RETURN", action, "return") + " WHERE action_id='" + action + "';"
	}
	d.run(t, walletAction("a5", "d5", "USDT", "RETURN", "70")+walletStep("deposit", "d5", "RETURNING", ""), giveBack("r5", "a5", "68")+walletSend("r5"))
	back := func(outcome, settled, failed string) string {
		return walletFact("r5", "1", "68", outcome, settled, failed) + ";"
	}
	d.refuse(t, []refusal{
		{"refund in full after 600 were paid", "LP013 has used it", refund("W-x1", "FAILED_REFUNDED", "1000")},
		{"completed after a part", "LP014 report another amount", complete("W-x1")},
		{"completed while only sent", "LP013 may still use", complete("W-x4")},
		{"completed before the payment ends", "LP013 may still use", paid("W-x4", "1") + ";" + complete("W-x4")},
		{"completed after a failure", "LP014 report another amount", complete("W-x2")},
		{"refund of a payment reported both ways", "LP013 may still use", refund("W-x3", "FAILED_REFUNDED", "1000")},
		{"completed while reported both ways", "LP013 may still use", complete("W-x3")},
		{"failure after a success", "LP013 no final report", "UPDATE wallet_payouts SET status='FAILED_UNPAID',resolved_by='lead',resolution_reference='case-1' WHERE payout_id='p-x3'"},
		{"dispute settled by nobody", "LP013 decision of its own", end("p-x3", "SUCCEEDED")},
		{"dispute settled without a case", "23514 wallet_payout_resolution", "UPDATE wallet_payouts SET status='SUCCEEDED',resolved_by='lead' WHERE payout_id='p-x3'"},
		{"proof named without a dispute", "LP013 names its proof", unpaid("W-x4", "1") + ";UPDATE wallet_payouts SET status='FAILED_UNPAID',unpaid_fact_no=1 WHERE payout_id='p-x4'"},
		{"decision without a dispute", "LP013 decision of its own", "UPDATE wallet_payouts SET resolved_by='lead',resolution_reference='case-1' WHERE payout_id='p-x4'"},
		{"new payment beside a dispute", "LP013 under review", walletPayout("p-9", "W-x3")},
		{"rejected after it was sent", "LP013 cannot be rejected", refund("W-x2", "REJECTED_REFUNDED", "1000")},
		{"rejected while its payment waits", "LP013 may still use", refund("W-x5", "REJECTED_REFUNDED", "1000")},
		{"failed before it was sent", "LP013 cannot move", walletRequest("W-x6", "client-x6") + strings.NewReplacer("to_status,actor", "to_status,actor,policy_version,reasons", "'FAILED_REFUNDED','worker'", "'FAILED_REFUNDED','worker',1,'{SINGLE_LIMIT}'").Replace(refund("W-x6", "FAILED_REFUNDED", "1000"))},
		{"return ends while only sent", "LP013 has not ended", returned("a5", "68", "0", "68")},
		{"return ends after a failure", "LP013 has not ended", back("FAILED_UNPAID", "0", "68") + end("r5", "FAILED_UNPAID") + ";" + returned("a5", "68", "0", "68")},
		{"return of more than was paid", "LP013 has not ended", back("PARTIAL", "50", "18") + end("r5", "PARTIAL_PAID") + ";" + returned("a5", "68", "0", "68")},
		{"return cancelled after a payment", "LP013 has not ended", back("SUCCEEDED", "68", "0") + end("r5", "SUCCEEDED") + ";UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a5'"},
		{"return reported both ways", "LP013 has not ended", back("SUCCEEDED", "68", "0") + walletFact("r5", "2", "68", "FAILED_UNPAID", "0", "68") + ";" + returned("a5", "68", "0", "68")},
		{"return with a larger fee", "LP014 cannot be raised", back("PARTIAL", "50", "18") + end("r5", "PARTIAL_PAID") + ";" + returned("a5", "50", "3", "53")},
		{"return with its fee as paid", "LP014 journal moved another amount", back("SUCCEEDED", "68", "0") + end("r5", "SUCCEEDED") + ";" + strings.NewReplacer("'wallet:vault',68", "'wallet:vault',69", "'wallet:recovery',2", "'wallet:recovery',1").Replace(returned("a5", "68", "2", "70"))},
		{"return fee left on hold", "LP016 its actions disagree", back("SUCCEEDED", "68", "0") + end("r5", "SUCCEEDED") + ";" + returned("a5", "68", "2", "70") + walletStep("deposit", "d5", "COMPLIANCE_HOLD", "returned=68,remaining=2")},
	})

	// Each permitted end, straight from the state in which the money left.
	d.run(t, back("SUCCEEDED", "68", "0")+end("r5", "SUCCEEDED")+";"+returned("a5", "68", "2", "70")+walletStep("deposit", "d5", "RETURNED", "returned=70,remaining=0"),
		refund("W-x2", "FAILED_REFUNDED", "1000"), end("p-x5", "CANCELLED")+";"+refund("W-x5", "REJECTED_REFUNDED", "1000"), walletRequest("W-x6", "client-x6")+walletAuto("W-x6")+";"+refund("W-x6", "REJECTED_REFUNDED", "1000"))
	part, partID := walletSettle("W-x1", "part", "WALLET_WITHDRAW_PARTIAL", "600", "1", "601")
	d.run(t, part+walletStep("withdrawal", "W-x1", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "settled=600", "charged_fee=1", "journal_id="+partID), refund("W-x1", "PARTIAL_REFUNDED", "399"),
		// A person decides about x3, and the same report once more changes nothing.
		"UPDATE wallet_payouts SET status='SUCCEEDED',resolved_by='lead',resolution_reference='case-1' WHERE payout_id='p-x3'", complete("W-x3"), paid("W-x3", "3"))
	status("p-x3", "SUCCEEDED")
	walletBalance(t, d.database, "wallet:w2:hold", "USDT", "0")
	walletBalance(t, d.database, "wallet:w1:frozen", "USDT", "-1000")
	walletBalance(t, d.database, "wallet:w1", "USDT", "-7399")

	// Late reports are kept, whatever the payment had come to.
	d.run(t, paid("W-x2", "2"), unpaid("W-x3", "4"), walletFact("p-x1", "2", "998", "PARTIAL", "700", "0"), walletFact("p-x4", "1", "998", "PARTIAL", "600", "0"))
	status("p-x2", "MANUAL_REVIEW")
	status("p-x3", "MANUAL_REVIEW")
	status("p-x1", "MANUAL_REVIEW")
	status("p-x4", "DISPATCHED")
	expect(t, d.b, "(SELECT count(*)=10 FROM wallet_payout_facts) AND (SELECT array_agg(status ORDER BY withdrawal_id)=ARRAY['PARTIAL_REFUNDED','FAILED_REFUNDED','COMPLETED'] FROM wallet_withdrawals WHERE withdrawal_id<'W-x4')")
	// What left beyond the orders is owed. It came back in two transfers.
	owed := func(want string) {
		t.Helper()
		expect(t, d.b, "(SELECT array_agg(payout_id||kind||amount ORDER BY payout_id,overpayment_id)=ARRAY["+want+"] FROM wallet_overpayments WHERE wallet_account_id='w1')")
	}
	owed("'p-x1OWED100','p-x2OWED998'")
	// Nothing covers a debt that is still under review.
	decide := func(payout, status string) string {
		return "UPDATE wallet_payouts SET status='" + status + "',resolved_by='lead',resolution_reference='case-" + payout + "' WHERE payout_id='" + payout + "'"
	}
	d.refuse(t, []refusal{
		{"part of a disputed payment came back", "LP013 money is under review", walletRepaid("k1", "p-x1", "100", "100")},
		{"disputed payment came back in full", "LP013 money is under review", walletRepaid("k2", "p-x2", "998", "998")},
		{"part decided before its last report", "LP013 no final report", decide("p-x1", "PARTIAL_PAID")},
	})
	// The last report on x1 says that 700 left and no more will. A person decides
	// about both, which changes neither the debts nor the orders.
	d.run(t, walletFact("p-x1", "3", "998", "PARTIAL", "700", "298"), decide("p-x1", "PARTIAL_PAID"), decide("p-x2", "SUCCEEDED"))
	status("p-x1", "PARTIAL_PAID")
	status("p-x2", "SUCCEEDED")
	status("p-x3", "MANUAL_REVIEW")
	owed("'p-x1OWED100','p-x2OWED998'")
	expect(t, d.b, "(SELECT array_agg(status||settled||returned ORDER BY withdrawal_id)=ARRAY['PARTIAL_REFUNDED6000','FAILED_REFUNDED00','COMPLETED9980'] FROM wallet_withdrawals WHERE withdrawal_id<'W-x4')")
	d.run(t, walletRepaid("k1", "p-x1", "100", "100"), walletRepaid("k2", "p-x2", "998", "998"))
	owed("'p-x1OWED100','p-x1RETURNED100','p-x2OWED998','p-x2RETURNED998'")

	// A report and an end meet. Whichever comes first, the report is kept and
	// the money of a payment that may have been paid is not refunded.
	d.sent(t, "W-x7")
	d.sent(t, "W-x8")
	d.run(t, unpaid("W-x7", "1"), unpaid("W-x8", "1")+";"+end("p-x8", "FAILED_UNPAID"))
	if _, err := d.queue(t, end("p-x7", "FAILED_UNPAID"), paid("W-x7", "2")); err != nil {
		t.Fatal("the late report was lost", err)
	}
	status("p-x7", "MANUAL_REVIEW")
	d.onlyOne(t, paid("W-x8", "2"), refund("W-x8", "FAILED_REFUNDED", "1000"), "LP013 may still use")
	// A step that settles 600 waits for the report that says 700.
	d.sent(t, "W-x10")
	d.run(t, walletFact("p-x10", "1", "998", "PARTIAL", "600", "0"))
	part, partID = walletSettle("W-x10", "part", "WALLET_WITHDRAW_PARTIAL", "600", "1", "601")
	d.onlyOne(t, walletFact("p-x10", "2", "998", "PARTIAL", "700", "0"), part+walletStep("withdrawal", "W-x10", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "settled=600", "charged_fee=1", "journal_id="+partID), "LP014 report another amount")
	// More was reported before the rest became unknown. The order cannot go on with 600.
	d.sent(t, "W-x11")
	part, partID = walletSettle("W-x11", "part", "WALLET_WITHDRAW_PARTIAL", "600", "1", "601")
	d.run(t, walletFact("p-x11", "1", "998", "PARTIAL", "600", "0"), part+walletStep("withdrawal", "W-x11", "PARTIAL_SETTLED", "settled=600,charged_fee=1,remaining_frozen=399", "settled=600", "charged_fee=1", "journal_id="+partID),
		walletFact("p-x11", "2", "998", "PARTIAL", "700", "0"), walletStep("withdrawal", "W-x11", "UNKNOWN_RECONCILING", ""))
	d.refuse(t, []refusal{{"partly paid by an older report", "LP014 report another amount", walletStep("withdrawal", "W-x11", "PARTIAL_SETTLED", "")}})
	d.sent(t, "W-x9")
	d.run(t, unpaid("W-x9", "1")+";"+end("p-x9", "FAILED_UNPAID"), walletPayout("p-9", "W-x9"))
	d.onlyOne(t, paid("W-x9", "2"), walletSend("p-9"), "LP013 under review")
	status("p-x9", "MANUAL_REVIEW")
}

// Money that the bank or the chain takes back, from every state it can be in.
func TestWalletReversals(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	arrive := func(id string, steps ...string) {
		t.Helper()
		d.run(t, walletTransfer("t-"+id, "USDT", "TRC20", "tx-"+id, "100", "DEPOSIT")+walletDeposit(id, "t-"+id, "'w1'", "USDT", "TRC20", "100"))
		for _, step := range steps {
			d.run(t, walletStep("deposit", id, step, map[string]string{"KYT_PENDING": walletFinal("USDT")}[step]))
		}
	}
	gone := func(id string) string { return walletStep("deposit", id, "REVERSED", "") }
	reverse := func(id, kind, amount string, lines ...string) string {
		return postWallet(kind, id, "reversal", "USDT", lines...) + walletStep("deposit", id, "REVERSED", "remaining=0,reversed="+amount+",reversal_journal_id="+journalOf(kind, id, "reversal"))
	}
	available, held := "WALLET_DEPOSIT_REVERSAL", "WALLET_HOLD_REVERSAL"
	take := func(id, account, amount string) string {
		return reverse(id, available, amount, "D "+account+" "+amount, "C wallet:vault "+amount)
	}
	empty := func(id, account, amount string) string {
		pool := map[string]string{"d5": "wallet:vault", "d6": "wallet:vault:SOL"}[id]
		return reverse(id, held, amount, "D "+account+" "+amount, "C "+pool+" "+amount)
	}
	owe := func(id, amount string) string {
		return walletStep("deposit", id, "AVAILABLE", "recovery_due="+amount+",recovery_reference='case-"+id+"',recovery_at='2001-01-01'")
	}
	arrive("d2")
	arrive("d3", "CONFIRMING")
	arrive("d4", "KYT_PENDING")
	d.hold(t, "d5", "w1", "USDT", "TRC20", "100")
	d.hold(t, "d6", "", "USDT", "SOL", "50")
	d.hold(t, "d7", "w2", "USDT", "TRC20", "70")
	d.run(t, walletAction("a7", "d7", "USDT", "RELEASE", "70")+postWallet("WALLET_HOLD_RELEASE", "a7", "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70")+
		"UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a7", "release")+" WHERE action_id='a7';"+walletStep("deposit", "d7", "AVAILABLE", "released=70,remaining=0"),
		// The debt of another customer stops nobody else.
		owe("d7", "70"),
		walletRequest("W-x1", "client-x1")+walletManual("W-x1"), walletRequest("W-x2", "client-x2")+walletAuto("W-x2"), walletPayout("p-x2", "W-x2"), walletStep("withdrawal", "W-x2", "DISPATCHING", ""))

	d.refuse(t, []refusal{
		{"reversal without a journal", "23514 wallet_deposit_reversal", gone("d1")},
		{"reversal of a hold without a journal", "23514 wallet_deposit_reversal", walletStep("deposit", "d5", "REVERSED", "remaining=0")},
		{"reversal of a hold as if nothing was held", "23514 wallet_deposit", gone("d5")},
		{"journal for money that was never booked", "23514 wallet_deposit_reversal", take("d2", "wallet:w1", "100")},
		{"reversal of another amount", "LP014 journal moved another amount", strings.Replace(take("d1", "wallet:w1", "99"), "reversed=99", "reversed=10000", 1)},
		{"reversal of a part", "23514 wallet_deposit_reversal", take("d1", "wallet:w1", "99")},
		{"reversal by another customer", "LP014 another customer", strings.ReplaceAll(take("d7", "wallet:w1", "70"), "'d1'", "'d7'")},
		{"reversal from the wrong side of the account", "LP014 another customer", empty("d5", "wallet:w1", "100")},
		{"reversal of a hold as a credit", "LP014 another event", take("d5", "wallet:w1:hold", "100")},
		{"reversal beyond the balance", "LP011", take("d1", "wallet:w1", "10000")},
		{"reversal with the original journal", "LP014 another event", walletStep("deposit", "d1", "REVERSED", "reversed=10000,reversal_journal_id=journal_id")},
		{"reversal under an open action", "LP016 its actions disagree", walletAction("a5", "d5", "USDT", "RELEASE", "100") + empty("d5", "wallet:w1:hold", "100")},
		{"reversed twice", "LP013 cannot move", gone("d2") + ";" + strings.Replace(gone("d2"), "'REVERSED'", "'CONFIRMING'", 2)},
		{"debt of a part", "23514 wallet_deposit_recovery", owe("d1", "99")},
		{"debt without its case", "23514 wallet_deposit_recovery", walletStep("deposit", "d1", "AVAILABLE", "recovery_due=10000")},
		{"debt for money on hold", "23514 wallet_deposit_recovery", strings.ReplaceAll(owe("d5", "100"), "'AVAILABLE'", "'COMPLIANCE_HOLD'")},
		{"debt forgiven", "LP013 was already decided", owe("d1", "10000") + ";" + walletStep("deposit", "d1", "AVAILABLE", "recovery_due=0,recovery_reference=NULL,recovery_at=NULL")},
		{"new request with an open debt", "LP013 recovered first", owe("d1", "10000") + ";" + walletRequest("W-x9", "client-x9")},
		{"payment with an open debt", "LP013 recovered first", owe("d1", "10000") + ";" + walletSend("p-x2")},
	})
	d.run(t, gone("d2"), gone("d3"), gone("d4"), empty("d5", "wallet:w1:hold", "100"), empty("d6", "wallet:nobody", "50"), take("d7", "wallet:w2", "70"))
	expect(t, d.b, "(SELECT array_agg(reversed ORDER BY deposit_id)=ARRAY[0,0,0,100,50,70]::numeric[] AND bool_and(remaining=0) FROM wallet_deposits WHERE status='REVERSED')")
	for account, want := range map[string]string{"wallet:w1": "-8000", "wallet:w2": "0", "wallet:w1:hold": "0", "wallet:nobody": "0", "wallet:vault": "10000"} {
		walletBalance(t, d.database, account, "USDT", want)
	}

	// The customer has spent part of d1. A payment that is about to leave and a
	// debt that is being recorded meet on the account.
	d.onlyOne(t, owe("d1", "10000"), walletSend("p-x2"), "LP013 recovered first")
	back := func(id string) string {
		return postWallet("WALLET_WITHDRAW_RELEASE", id, "release", "USDT", "D wallet:w1:frozen 1000", "C wallet:w1 1000") +
			walletStep("withdrawal", id, "REJECTED_REFUNDED", "released=1000,remaining_frozen=0,failure_reason='COMPLIANCE_REJECTED',completed_at=now()", "released=1000", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", id, "release")) + walletShare(id)
	}
	// Refunds stay possible. With the whole amount back, the debt is settled.
	d.run(t, back("W-x1"), "UPDATE wallet_payouts SET status='CANCELLED' WHERE payout_id='p-x2'",
		strings.Replace(back("W-x2"), "REJECTED_REFUNDED", "FAILED_REFUNDED", 2), take("d1", "wallet:w1", "10000"))
	d.refuse(t, []refusal{{"request after the debt was settled", "LP011", walletRequest("W-x9", "client-x9")}})
	expect(t, d.b, "(SELECT status='REVERSED' AND recovery_due=10000 AND recovery_at>=created_at FROM wallet_deposits WHERE deposit_id='d1')")
	walletBalance(t, d.database, "wallet:w1", "USDT", "0")
	walletBalance(t, d.database, "wallet:vault", "USDT", "0")
}

// Money that comes back after it was paid is a hold of its own. It can be
// released to its customer or sent on, and never both.
func TestWalletPayoutBounces(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	for _, id := range []string{"W-x1", "W-x2", "W-x3"} {
		d.sent(t, id)
	}
	paid := func(payout, amount string) string {
		return walletFact(payout, "1", amount, "SUCCEEDED", amount, "0") + ";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='" + payout + "';"
	}
	settled := func(id string) string {
		entry, posted := walletSettle(id, "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
		return paid(paymentOf(id), "998") + entry + walletStep("withdrawal", id, "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted)
	}
	came := func(bounce, id, total, amount string) string {
		return walletStep("withdrawal", id, "COMPLETED", "returned="+total+",failure_reason='RETURNED_TO_SENDER'", "returned="+amount, "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", bounce, "bounce")) + ";"
	}
	back := func(id, got, lost, owed string) string {
		return walletBounce(id, "p-x1", "'w1'", "wallet:w1:hold", got, lost, owed)
	}
	act := func(id, bounce, kind, amount string) string {
		return strings.Replace(walletAction(id, bounce, "USDT", kind, amount), "deposit_id", "bounce_id", 1)
	}
	moved := func(bounce, set string) string {
		return "UPDATE wallet_payout_bounces SET " + set + " WHERE bounce_id='" + bounce + "';"
	}
	done := func(id, kind, amount string) string {
		return "UPDATE wallet_hold_actions SET status='COMPLETED',settled=" + amount + ",journal_id=" + journalOf("WALLET_HOLD_"+kind, id, "done") + " WHERE action_id='" + id + "';"
	}
	send := func(payout, action, amount string) string {
		return "INSERT INTO wallet_payouts(entity_id,payout_id,source,hold_action_id,currency,rail,provider_account,amount,target_cipher,target_key_version) VALUES('issuer','" + payout + "','HOLD_RETURN','" + action + "','USDT','TRC20','pool'," + amount + ",~origin~,1);" + walletSend(payout) + ";" + paid(payout, amount)
	}
	d.run(t, settled("W-x1"), settled("W-x2"))

	// The three ways to be paid by mistake: no order, no money, no customer.
	d.refuse(t, []refusal{
		{"return without its withdrawal", "LP016 that came back disagree", back("u1", "480", "20", "500")},
		{"withdrawal without its return", "LP014 another event", walletStep("withdrawal", "W-x1", "COMPLETED", "returned=1,failure_reason='RETURNED_TO_SENDER'", "returned=1", "journal_id="+journalOf("WALLET_DEPOSIT", "d1", "credit"))},
		{"return of another withdrawal", "LP014 another event", back("u1", "480", "20", "500") + came("u1", "W-x2", "500", "500")},
		{"return recorded in part", "LP014 journal moved another amount", back("u1", "480", "20", "500") + came("u1", "W-x1", "480", "480")},
		{"return of more than was paid", "LP014 not from this payment", back("u1", "999", "0", "999")},
		{"return for another customer", "LP014 not from this payment", walletBounce("u1", "p-x1", "'w2'", "wallet:w2:hold", "480", "0", "480")},
		{"return for nobody", "LP014 not from this payment", walletBounce("u1", "p-x1", "NULL", "wallet:nobody", "480", "0", "480")},
		{"return into another hold", "LP014 another customer", walletBounce("u1", "p-x1", "'w1'", "wallet:w2:hold", "480", "0", "480")},
		{"return to the available balance", "LP014 another customer", walletBounce("u1", "p-x1", "'w1'", "wallet:w1", "480", "0", "480")},
		{"return above what was withheld", "LP014 not from this payment", back("u1", "480", "19", "500")},
		{"return below what arrived", "LP014 not from this payment", strings.Replace(back("u1", "480", "0", "480"), "'USDT','TRC20','tx-u1',0,'PAYOUT_RETURN',480", "'USDT','TRC20','tx-u1',0,'PAYOUT_RETURN',481", 1)},
		{"return booked larger than it arrived", "LP014 not from this payment", strings.Replace(back("u1", "480", "20", "500"), "'PAYOUT_RETURN',480", "'PAYOUT_RETURN',490", 1)},
		{"return named after another payment", "LP014 not from this payment", strings.Replace(back("u1", "480", "0", "480"), "0,'p-x1','cobo'", "0,'p-x2','cobo'", 1)},
		{"return from a deposit", "LP014 not from this payment", strings.Replace(back("u1", "480", "0", "480"), "'t-u1','w1'", "'t1','w1'", 1)},
		{"return booked in another currency", "LP014 not from this payment", strings.NewReplacer("480,'USDT'", "480,'USD'", "'w1','USDT',480", "'w1','USD',480").Replace(back("u1", "480", "0", "480"))},
		{"return that was a deposit", "LP014 not from this payment", strings.NewReplacer("'PAYOUT_RETURN'", "'DEPOSIT'", "nullif('','')", "'nobody'").Replace(back("u1", "480", "0", "480"))},
		{"return in another currency", "LP014 not from this payment", strings.Replace(back("u1", "480", "0", "480"), "'w1','USDT',480", "'w1','USD',480", 1)},
		{"return of an open payment", "LP013 has not ended", walletBounce("u1", "p-x3", "'w1'", "wallet:w1:hold", "480", "0", "480")},
		{"return of a failed payment", "LP013 has not ended", walletFact("p-x3", "1", "998", "FAILED_UNPAID", "0", "998") + ";UPDATE wallet_payouts SET status='FAILED_UNPAID' WHERE payout_id='p-x3';" + walletBounce("u1", "p-x3", "'w1'", "wallet:w1:hold", "480", "0", "480")},
		{"return before its withdrawal ends", "23514 wallet_withdrawal_returned", paid("p-x3", "998") + walletBounce("u1", "p-x3", "'w1'", "wallet:w1:hold", "480", "0", "480") +
			walletStep("withdrawal", "W-x3", "DISPATCHING", "returned=480,failure_reason='RETURNED_TO_SENDER'", "returned=480", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce"))},
		{"return already used at the start", "23514 wallet_payout_bounce_split", strings.Replace(back("u1", "480", "0", "480"), "480,480,", "480,400,", 1)},
	})
	d.run(t, back("u1", "480", "20", "500")+came("u1", "W-x1", "500", "500"))
	d.refuse(t, []refusal{{"transfer returned twice", "23505 wallet_payout_bounce_transfer", strings.Replace(back("u3", "480", "0", "480"), "'t-u3','w1'", "'t-u1','w1'", 1)}})
	d.run(t, back("u2", "400", "0", "400")+came("u2", "W-x1", "900", "400"))
	walletBalance(t, d.database, "wallet:w1:hold", "USDT", "-900")
	d.refuse(t, []refusal{
		{"returns above the payment", "LP014 not from this payment", back("u3", "99", "0", "99")},
		{"return rewritten", "LP003", moved("u1", "amount=1")},
		{"return removed", "LP003", "DELETE FROM wallet_payout_bounces"},
		{"return emptied without an action", "LP016 its actions disagree", moved("u1", "released=500,remaining=0")},
		{"action from two sources", "23514 wallet_hold_source", strings.Replace(strings.Replace(act("a1", "u1", "RETURN", "1"), "bounce_id,", "bounce_id,deposit_id,", 1), "'u1',", "'u1','d1',", 1)},
		{"action from no source", "23514 wallet_hold_source", strings.Replace(act("a1", "u1", "RETURN", "1"), "'u1'", "NULL", 1)},
		{"action on an unknown return", "23503 wallet_hold_bounce", act("a1", "u9", "RETURN", "1")},
		{"action in another currency", "23503 wallet_hold_bounce", strings.Replace(act("a1", "u1", "RETURN", "1"), "'USDT'", "'USD'", 1)},
		{"action above the return", "LP013 cannot be used", act("a1", "u1", "RETURN", "501")},
		{"release of a part", "LP013 cannot be used", act("a1", "u1", "RELEASE", "499")},
		{"return and release together", "23505 wallet_hold_one_bounce_action", act("a1", "u1", "RETURN", "500") + act("a2", "u1", "RELEASE", "500")},
		{"released to another customer", "LP014 another customer", act("a1", "u1", "RELEASE", "500") + postWallet("WALLET_HOLD_RELEASE", "a1", "done", "USDT", "D wallet:w1:hold 500", "C wallet:w2 500") + done("a1", "RELEASE", "500")},
		{"released but still held", "LP016 its actions disagree", act("a1", "u1", "RELEASE", "500") + postWallet("WALLET_HOLD_RELEASE", "a1", "done", "USDT", "D wallet:w1:hold 500", "C wallet:w1 500") + done("a1", "RELEASE", "500")},
	})
	race := strings.TrimSuffix(act("a1", "u1", "RELEASE", "500"), ";")
	d.onlyOne(t, race, strings.NewReplacer("'a1'", "'a2'", "RELEASE", "RETURN").Replace(race), "23505 wallet_hold_one_bounce_action")
	third := func(id string) string { return back(id, "98", "0", "98") + came(id, "W-x1", "998", "98") }
	d.onlyOne(t, third("u3"), third("u4"), "LP014 not from this payment")

	// u1 goes back to the balance. u2 is sent on in two parts, and the first
	// part comes back as well.
	d.run(t, postWallet("WALLET_HOLD_RELEASE", "a1", "done", "USDT", "D wallet:w1:hold 500", "C wallet:w1 500")+done("a1", "RELEASE", "500")+moved("u1", "released=500,remaining=0"),
		act("a3", "u2", "RETURN", "300"), send("r3", "a3", "300"), postWallet("WALLET_HOLD_RETURN", "a3", "done", "USDT", "D wallet:w1:hold 300", "C wallet:vault 300")+done("a3", "RETURN", "300")+moved("u2", "returned=300,remaining=100"),
		walletBounce("u5", "r3", "'w1'", "wallet:w1:hold", "300", "0", "300"),
		act("a4", "u5", "RELEASE", "300")+postWallet("WALLET_HOLD_RELEASE", "a4", "done", "USDT", "D wallet:w1:hold 300", "C wallet:w1 300")+done("a4", "RELEASE", "300")+moved("u5", "released=300,remaining=0"))
	d.refuse(t, []refusal{
		{"empty return used again", "LP013 cannot be used", act("a9", "u1", "RETURN", "1")},
		{"release taken back", "LP013 cannot be taken back", moved("u1", "released=0,remaining=500")},
		{"return taken back", "LP013 cannot be taken back", moved("u2", "returned=0,remaining=400")},
	})

	// Money that nobody claimed was returned and comes back again.
	d.hold(t, "d6", "", "USDT", "SOL", "50")
	d.run(t, walletAction("a6", "d6", "USDT", "RETURN", "50")+walletStep("deposit", "d6", "RETURNING", ""), send("r6", "a6", "50"))
	again := walletBounce("u6", "r6", "NULL", "wallet:nobody", "50", "0", "50")
	d.refuse(t, []refusal{{"return before its action ends", "LP013 has not ended", again}})
	d.run(t, postWallet("WALLET_HOLD_RETURN", "a6", "done", "USDT", "D wallet:nobody 50", "C wallet:vault 50")+done("a6", "RETURN", "50")+walletStep("deposit", "d6", "RETURNED", "returned=50,remaining=0"), again)
	d.refuse(t, []refusal{{"release to nobody", "LP013 cannot be used", act("a7", "u6", "RELEASE", "50")}})
	// It goes back once more, and another withdrawal has a return of its own.
	d.run(t, act("a7", "u6", "RETURN", "20"), send("r7", "a7", "20"), postWallet("WALLET_HOLD_RETURN", "a7", "done", "USDT", "D wallet:nobody 20", "C wallet:vault 20")+done("a7", "RETURN", "20")+moved("u6", "returned=20,remaining=30"),
		walletBounce("u7", "p-x2", "'w1'", "wallet:w1:hold", "10", "0", "10")+came("u7", "W-x2", "10", "10"))
	expect(t, d.b, "(SELECT status='RETURNED' FROM wallet_deposits WHERE deposit_id='d6') AND (SELECT bool_and(created_at>='2002-01-01' AND changed_at>=created_at) FROM wallet_payout_bounces)")
	walletBalance(t, d.database, "wallet:nobody", "USDT", "-30")
	walletBalance(t, d.database, "wallet:w1:hold", "USDT", "-208")
}
