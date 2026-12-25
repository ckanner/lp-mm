//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	hotTron  = "TKqvPQrZeZhJHhzLvBnXyWmTcD1f2G3H45"
	coldTron = "TKqvPQrZeZhJHhzLvBnXyWmTcD1f2G3H46"
	hotEther = "0x00000000000000000000000000000000000000Ab"
	ownPlace = "SELECT test_place('admin','lead','cobo','pool',"
	ownBank  = "SELECT test_bank('admin','lead','bank','bank-1',"
	hotPlace = ownPlace + "'hot','TRC20','" + hotTron + "','USDT','HOT','wallet:vault')"
	caseRow  = "INSERT INTO channel_cases(entity_id,provider,environment,provider_account,source_channel,source_reference,content_hmac_key_version,evidence_cipher,evidence_key_version,kind,transfer_id,subject,content_hmac) VALUES('issuer','cobo','SIMULATED','pool','QUERY','7.1',1,~report~,1,"
)

// endPlace is the second row, with everything as in the first.
func endPlace(id string) string {
	return "SELECT test_place('admin','lead',provider,provider_account,receiver_id||'-end',network,location,asset,vault,pool_key,receiver_id) FROM channel_own_receivers WHERE receiver_id='" + id + "'"
}

// payCase starts with a proposal, since a person raises it.
func payCase(kind, subject, decision, transfer string) string {
	return strings.Replace(caseRow, "transfer_id,", "status,decision,grounds,decided_digest,proposed_by,propose_request,proposed_at,letter_number,declaration,transfer_id,", 1) +
		"'" + kind + "','PROPOSED','" + decision + "','their letter',#facts#,'ops-1','p-" + subject + "',now(),'L-1','not paid out'," + transfer + ",'" + subject + "',#x#)"
}

func proposeCase(subject, decision string) string {
	return "UPDATE channel_cases SET status='PROPOSED',decision='" + decision + "',grounds='as agreed',decided_digest=#facts#,proposed_by='ops-1',propose_request='p-'||case_id||'-'||jsonb_array_length(rounds)," +
		"proposed_at='2001-01-01',returned_by=NULL,return_reason=NULL WHERE subject='" + subject + "'"
}

func approveCase(subject string) string {
	return "UPDATE channel_cases SET status='APPROVED',approved_by='ops-2',approve_request='a-'||case_id||'-'||jsonb_array_length(rounds),approved_at='2001-01-01',due_at=now(),execute_by=now()+interval '1 day' WHERE subject='" + subject + "'"
}

func returnCase(subject string) string {
	return "UPDATE channel_cases SET status='OPEN',decision=NULL,grounds=NULL,decided_digest=NULL,proposed_by=NULL,propose_request=NULL,proposed_at=NULL,approved_by=NULL,approve_request=NULL,approved_at=NULL," +
		"due_at=NULL,execute_by=NULL,attempts=0,recall_by=NULL,recall_request=NULL,recall_reason=NULL,recalled_at=NULL,returned_by='wallet-funds',return_reason='another report came in' WHERE subject='" + subject + "'"
}

func executeCase(subject, more string) string {
	return "UPDATE channel_cases SET status='CLOSED',attempts=attempts+1,executed_at='2001-01-01',closed_at='2001-01-01'" + more + " WHERE subject='" + subject + "'"
}

// placed names the place of ours in a transfer.
func placed(transfer, place, id, was, at string) string {
	return strings.NewReplacer("source_channel,", place+",source_channel,", "'STATEMENT',", "'"+id+"','STATEMENT',", was, at).Replace(transfer)
}

// Money at a place of ours is on record and never becomes a customer's deposit.
func TestWalletOwnPlaces(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	cold := "'cold','TRC20','" + coldTron + "','USDT','COLD','wallet:cold')"
	d.run(t, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES
 ('issuer','wallet:cold','CUSTODY','pool','cold_vault:TRC20','USDT','WALLET'),('issuer','wallet:ether','CUSTODY','pool','hot_vault:ERC20','USDT','WALLET')`,
		hotPlace, ownPlace+"'gas','TRC20','"+hotTron+"','TRX','GAS','wallet:vault')", ownPlace+cold, ownPlace+"'ether','ERC20','"+hotEther+"','USDT','HOT','wallet:ether')",
		ownBank+"'main','main-1','USD','BANK','wallet:bank')",
		// The same number at another bank is another place.
		"UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va2'", virtualAccount+"'va7','w2','USD','bank-2','main-1',~va7~,1,#va7#,'0007')",
		endPlace("cold"), strings.Replace(ownPlace+cold, "'cold','TRC20'", "'cold-2','TRC20'", 1))
	arrive := func(id, asset, network, place, at string) string {
		sql := walletTransfer(id, asset, network, "tx-"+id, "5", "DEPOSIT")
		if place != "" {
			sql = placed(sql, "own_receiver_id", place, "", "")
		}
		return strings.NewReplacer(tronAddress, at, "'"+walletReceivers["w1/ERC20"]+"'", "'"+at+"'", "'acct-w1'", "'"+at+"'").Replace(sql)
	}
	leave := func(id, place string) string {
		return placed(walletTransfer(id, "USDT", "TRC20", "tx-"+id, "5", "PAYOUT"), "own_source_id", place, "", "")
	}
	other, ours, twice := "LP014 at another place", "LP014 place of ours", "LP013 registered already"
	unfit := "LP014 do not fit together"
	const asked = `INSERT INTO channel_registrations(entity_id,request,kind,content,requested_by) VALUES('issuer','n1','channel_accounts','{"provider":"cobo","environment":"SIMULATED","provider_account":"pool-8","reference":"case-1"}','admin');`
	const account = "INSERT INTO channel_accounts(entity_id,provider,environment,provider_account,registration,requested_by,approved_by,reference) VALUES('issuer','cobo','SIMULATED','pool-8','n1','admin','lead','case-1')"
	d.refuse(t, []refusal{
		{"place of a customer", "LP014 customer receives", ownPlace + "'x','TRC20','" + tronAddress + "','USDT','HOT','wallet:vault')"},
		{"place of a customer in another case", "LP014 customer receives", ownPlace + "'x','ERC20','" + strings.ToLower(ethAddress) + "','USDT','HOT','wallet:ether')"},
		{"bank account of a customer", "LP014 customer receives", ownBank + "'x','acct-w1','USD','BANK','wallet:bank')"},
		{"customer at our place in another case", "LP014 one of ours", cryptoAddress + "'w2','ERC20','" + strings.ToLower(hotEther) + "','cobo','x9')"},
		{"customer at our bank account", "LP014 one of ours", virtualAccount + "'va9','w2','USD','bank','main-1',~va9~,1,#va9#,'0009')"},
		{"place registered twice", twice, strings.Replace(hotPlace, "'hot'", "'x'", 1)},
		{"place of two accounts", twice, strings.NewReplacer("'pool'", "'pool-2'", "'hot'", "'x'", hotTron, coldTron, "'wallet:vault'", "'wallet:vault:2'", "'USDT'", "'TRX'").Replace(hotPlace)},
		{"place registered by one person", "23514 channel_registration_two_people", strings.NewReplacer("'lead'", "'admin'", hotTron, coldTron[:33]+"7").Replace(strings.Replace(hotPlace, "'hot'", "'x'", 1))},
		{"place in no vault", "23502", strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'HOT'", "NULL").Replace(hotPlace)},
		{"place in an unknown vault", "23514 channel_own_receivers_vault_check", strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'HOT'", "'WARM'").Replace(hotPlace)},
		{"place without a pool", unfit, strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'wallet:vault'", "'wallet:none'").Replace(hotPlace)},
		{"hot place with the cold pool", unfit, strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'wallet:vault'", "'wallet:cold'").Replace(hotPlace)},
		{"cold place with the hot pool", unfit, strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'HOT'", "'COLD'").Replace(hotPlace)},
		{"place with the pool of another network", unfit, strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'wallet:vault'", "'wallet:ether'").Replace(hotPlace)},
		{"place with the pool of another account", unfit, strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'wallet:vault'", "'wallet:vault:2'").Replace(hotPlace)},
		{"place at an unknown account", "23503 channel_own_account", strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'cobo'", "'cobo-2'").Replace(hotPlace)},
		{"bank account on a network", "23514 channel_own_bank", strings.NewReplacer("'hot'", "'x'", hotTron, coldTron[:33]+"7", "'HOT'", "'BANK'", "'wallet:vault'", "'wallet:bank'", "'pool'", "'bank-1'", "'cobo'", "'bank'").Replace(hotPlace)},
		{"coin of another network", "23514 channel_own_asset", "SET LOCAL session_replication_role=replica;UPDATE channel_own_receivers SET asset='ETH' WHERE receiver_id='gas'"},
		{"end of nothing", "LP014 names another place", strings.Replace(endPlace("hot"), "pool_key,receiver_id) FROM", "pool_key,'hot-9') FROM", 1)},
		{"end of another place", "LP014 names another place", strings.Replace(endPlace("hot"), "pool_key,receiver_id) FROM", "pool_key,'ether') FROM", 1)},
		{"end in another vault", "LP014 names another place", strings.Replace(endPlace("hot"), "asset,vault,pool_key,receiver_id) FROM", "asset,'GAS',pool_key,receiver_id) FROM", 1)},
		{"end of an end", "LP014 names another place", endPlace("cold-end")},
		{"place ended twice", "23505 channel_own_once_ended", strings.Replace(endPlace("cold"), "||'-end'", "||'-again'", 1)},
		{"place rewritten", "LP003", "UPDATE channel_own_receivers SET pool_key='wallet:cold' WHERE receiver_id='hot'"},
		{"place erased", "LP003", "DELETE FROM channel_own_receivers"},
		{"account of two providers", "23505 channel_accounts_pkey", "SELECT test_account('cobo-2','SIMULATED','pool')"},
		{"account that nobody has approved", "LP013 nobody has approved", "INSERT INTO channel_accounts(entity_id,provider,environment,provider_account,registration,requested_by,approved_by,reference) VALUES('issuer','cobo','SIMULATED','pool-8','account-cobo-SIMULATED-pool','admin','lead','case-1')"},
		{"account approved by somebody else", "LP013 nobody has approved", asked + "UPDATE channel_registrations SET status='APPROVED',decided_by='other',decision_request='n2',decided_at=now() WHERE request='n1';" + account},
		{"place that nobody has approved", "LP013 nobody has approved", "INSERT INTO channel_own_receivers(entity_id,receiver_id,provider,environment,provider_account,network,location,asset,vault,pool_key,registration,requested_by,approved_by,reference) VALUES('issuer','x','cobo','SIMULATED','pool','TRC20','" + coldTron[:33] + "7','USDT','HOT','wallet:vault','place-hot','admin','lead','case-1')"},
		{"registration in another spelling of a name", "23514 channel_registrations_requested_by_check", strings.Replace(asked, "'admin'", "'Admin'", 1)},
		{"account that is only proposed", "LP013 nobody has approved", asked + account},
		{"account that was sent back", "LP013 nobody has approved", asked + "UPDATE channel_registrations SET status='RETURNED',decided_by='lead',decision_request='n2',decided_at=now(),return_reason='no' WHERE request='n1';" + account},
		{"registration decided twice", "LP013", "UPDATE channel_registrations SET status='RETURNED',return_reason='no' WHERE request='place-hot'"},
		{"registration rewritten", "LP003", "UPDATE channel_registrations SET content='{}' WHERE request='place-hot'"},
		{"registration without a decision", "23514 channel_registration_decision", asked + "UPDATE channel_registrations SET status='APPROVED',decided_by='lead' WHERE request='n1'"},
		{"registration under a used number", "23505 channel_requests_pkey", "INSERT INTO channel_registrations(entity_id,request,kind,content,requested_by) VALUES('issuer','place-hot-ok','channel_accounts','{}','admin')"},
		{"number of a request erased", "LP003", "DELETE FROM channel_requests"},
		{"account of another environment", "LP013 belongs to another environment", "SELECT test_account('cobo','PRODUCTION','pool-9')"},
		{"account given to another provider", "LP003", "UPDATE channel_accounts SET provider='bank' WHERE provider_account='pool'"},

		{"transfer to another place", other, arrive("t9", "USDT", "TRC20", "hot", coldTron)},
		{"transfer of another asset", other, arrive("t9", "USDT", "TRC20", "gas", hotTron)},
		{"transfer to the end of a place", other, arrive("t9", "USDT", "TRC20", "cold-end", coldTron)},
		{"transfer on another network", other, arrive("t9", "USDT", "ERC20", "hot", hotTron)},
		{"transfer at another account", other, strings.Replace(arrive("t9", "USDT", "TRC20", "hot", hotTron), "'pool'", "'pool-2'", 1)},
		{"transfer to a place without its receiver", "23514 channel_transfer_own", placed(walletArrival("w2", "t9", "USDT", "SOL", "tx9", "5", "DEPOSIT"), "own_receiver_id", "hot", "'SOL'", "'TRC20'")},
		{"transfer to nobody's place", "23503 channel_transfers_entity_id_own_receiver_id_fkey", arrive("t9", "USDT", "TRC20", "none", hotTron)},
		{"payout to a place", "23514 channel_transfer_own", placed(walletTransfer("t9", "USDT", "TRC20", "tx9", "5", "PAYOUT"), "own_receiver_id", "hot", "", "")},
		{"deposit from a place", "23514 channel_transfer_own", strings.Replace(arrive("t9", "USDT", "TRC20", "hot", hotTron), "own_receiver_id", "own_source_id", 1)},
		{"payment of an order from a place", "23514 channel_transfer_own", strings.NewReplacer("source_channel,", "payout_reference,source_channel,", "'STATEMENT',", "'p1','STATEMENT',").Replace(leave("t9", "hot"))},
		{"payment from the place of another account", other, strings.Replace(leave("t9", "hot"), "'pool'", "'pool-2'", 1)},
	})
	d.run(t, arrive("t1-hot", "USDT", "TRC20", "hot", hotTron), arrive("t1-ether", "USDT", "ERC20", "ether", strings.ToLower(hotEther)), arrive("t1-unnamed", "USDT", "TRC20", "", hotTron),
		arrive("t1-aba", "USD", "USD_ABA", "main", "main-1"), strings.Replace(arrive("t1-swift", "USD", "USD_ABA", "main", "main-1"), "'USD_ABA'", "'USD_SWIFT'", 1),
		arrive("t1-gas", "TRX", "TRC20", "gas", hotTron), leave("t1-out", "hot"), leave("t1-cold", "cold-2"), endPlace("hot"))
	d.refuse(t, []refusal{
		{"deposit at our place", ours, walletDeposit("d9", "t1-hot", "NULL", "USDT", "TRC20", "5")},
		{"deposit at our place in another case", ours, walletDeposit("d9", "t1-ether", "NULL", "USDT", "ERC20", "5")},
		{"deposit at our place without its registration", ours, walletDeposit("d9", "t1-unnamed", "NULL", "USDT", "TRC20", "5")},
		{"deposit at our bank account", ours, walletDeposit("d9", "t1-swift", "NULL", "USD", "USD_SWIFT", "5")},
		{"registration of a transfer changed", "LP003", "UPDATE channel_transfers SET own_receiver_id='gas' WHERE transfer_id='t1-hot'"},
		{"source of a transfer forgotten", "LP003", "UPDATE channel_transfers SET own_source_id=NULL WHERE transfer_id='t1-out'"},
		{"customer at a place that was ours", "LP014 one of ours", cryptoAddress + "'w9','TRC20','" + hotTron + "','cobo','x9')"},
		{"wire listed under both networks", "23505 channel_transfer_once_usd", strings.NewReplacer("'t1-aba'", "'t9'", "'USD_ABA'", "'USD_SWIFT'").Replace(arrive("t1-aba", "USD", "USD_ABA", "main", "main-1"))},
	})
	// The same number at the other bank is the customer's.
	d.run(t, strings.NewReplacer("'bank'", "'bank-2'", "'bank-1'", "'bank-2'", "'acct-w1'", "'main-1'").Replace(walletTransfer("t2", "USD", "USD_ABA", "tx2", "5", "DEPOSIT"))+walletDeposit("d8", "t2", "'w2'", "USD", "USD_ABA", "5"))
	// Nobody has claimed them, also after the place has ended.
	expect(t, d.b, "(SELECT array_agg(transfer_id ORDER BY transfer_id)='{t1-aba,t1-cold,t1-ether,t1-gas,t1-hot,t1-out,t1-swift}' FROM channel_transfers WHERE own_receiver_id IS NOT NULL OR kind='PAYOUT' AND payout_reference IS NULL)")
	expect(t, d.b, "(SELECT r.vault='COLD' AND r.pool_key='wallet:cold' FROM channel_transfers t JOIN channel_own_receivers r ON r.receiver_id=t.own_source_id WHERE t.transfer_id='t1-cold')")

	// Both sides at once. Whoever comes second sees what the first has written.
	other = solAddress[:43] + "V"
	place := func(at string) string {
		return ownPlace + "'" + at[40:] + "','SOL','" + at + "','USDT','HOT','wallet:vault:SOL')"
	}
	assign := func(at string) string { return cryptoAddress + "'w2','SOL','" + at + "','cobo','x7')" }
	d.onlyOne(t, place(solAddress), assign(solAddress), ours[:6]+"one of ours")
	d.onlyOne(t, assign(other), place(other), "LP014 customer receives")
}

// The payer and the receiver may be reported later, once. Everything else that was
// reported stays, unless two people decide that another report was right.
func TestWalletAdoptedReport(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	named := func(id, name string) string {
		return "UPDATE channel_transfers SET counterparty_cipher=~" + name + "~,counterparty_key_version=1 WHERE transfer_id='" + id + "'"
	}
	adopt := func(id, subject, set string) string {
		return "UPDATE channel_transfers SET adopted_case_id=(SELECT case_id FROM channel_cases WHERE subject='" + subject + "')," + set + " WHERE transfer_id='" + id + "'"
	}
	arrive := func(id string) string {
		return walletTransfer("t-"+id, "USDT", "TRC20", "tx-"+id, "5", "DEPOSIT") + walletDeposit(id, "t-"+id, "'w1'", "USDT", "TRC20", "5")
	}
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")
	d.run(t, arrive("d6"), arrive("d7"), named("t-d6", "a"),
		// The case is older than the deposit that it is about.
		caseRow+"'TRANSFER_DIVERGENT','t-d6','s6',#b#)", caseRow+"'TRANSFER_DIVERGENT','t-d5','s5',#b#)", caseRow+"'SCREENING_DIVERGENT','t-d7','s7',#b#)", caseRow+"'TRANSFER_DIVERGENT','t1','s1',#b#)",
		caseRow+"'MISMATCHED_ANSWER','t-d6','s0',#b#)",
		// Nobody knew where this one had arrived.
		walletArrival("", "t-d8", "USDT", "ERC20", "tx-d8", "5", "DEPOSIT")+walletDeposit("d8", "t-d8", "NULL", "USDT", "ERC20", "5"),
		walletArrival("", "t-d4", "USDT", "ERC20", "tx-d4", "5", "DEPOSIT")+walletDeposit("d4", "t-d4", "NULL", "USDT", "ERC20", "5"))
	d.hold(t, "d3", "", "USDT", "SOL", "50")
	found := "UPDATE channel_transfers SET destination_missing=NULL,destination='" + ethAddress + "' WHERE transfer_id='t-d8';"
	final := walletStep("deposit", "d7", "KYT_PENDING", walletFinal("USDT")) + ";" + postWallet("WALLET_DEPOSIT", "d7", "credit", "USDT", "D wallet:vault 5", "C wallet:w1 5") +
		walletStep("deposit", "d7", "AVAILABLE", "kyt_result='PASSED',journal_id="+journalOf("WALLET_DEPOSIT", "d7", "credit"))
	only, contradict := "LP013 only an approved case", "LP013 contradict each other"
	nobody := "LP013 nobody has approved"
	d.refuse(t, []refusal{
		{"payer replaced", only, named("t-d6", "b")},
		{"payer forgotten", only, "UPDATE channel_transfers SET counterparty_cipher=NULL,counterparty_key_version=NULL WHERE transfer_id='t-d6'"},
		{"amount replaced", only, "SET CONSTRAINTS ALL DEFERRED;UPDATE channel_transfers SET amount=6 WHERE transfer_id='t-d6'"},
		{"deduction replaced", only, "UPDATE channel_transfers SET deducted=1 WHERE transfer_id='t-d6'"},
		{"report adopted by a case that stays open", "LP014 adopted case is still open", proposeCase("s6", "ADOPT") + ";" + approveCase("s6") + ";" + adopt("t-d6", "s6", "counterparty_cipher=~b~,counterparty_key_version=1")},
		{"receiver replaced", "LP013 receiver was already reported", "UPDATE channel_transfers SET destination='" + walletReceivers["w2/TRC20"] + "' WHERE transfer_id='t-d6'"},
		{"receiver forgotten", "LP013 receiver was already reported", "UPDATE channel_transfers SET destination=NULL,destination_missing='NOT_REPORTED' WHERE transfer_id='t-d6'"},
		{"report adopted by nobody", nobody, adopt("t-d6", "s6", "amount=6")},
		{"report adopted by one person", nobody, proposeCase("s6", "ADOPT") + ";" + adopt("t-d6", "s6", "amount=6")},
		{"report adopted against the decision", nobody, proposeCase("s6", "KEEP") + ";" + approveCase("s6") + ";" + adopt("t-d6", "s6", "amount=6")},
		{"report adopted for another transfer", nobody, proposeCase("s6", "ADOPT") + ";" + approveCase("s6") + ";" + adopt("t-d7", "s6", "amount=6")},
		{"report adopted from another kind of case", nobody, payCase("RETURN_CLAIM", "claim", "ADOPT", "'t-d7'") + ";" + approveCase("claim") + ";" + adopt("t-d7", "claim", "amount=6")},
		{"report adopted when it is recorded", "LP014", strings.NewReplacer("source_channel,", "adopted_case_id,source_channel,", "'STATEMENT',", "1,'STATEMENT',").Replace(walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT"))},
		{"report adopted for a credited deposit", "LP013 booked already", proposeCase("s1", "ADOPT") + ";" + approveCase("s1") + ";" + adopt("t1", "s1", "counterparty_cipher=~b~,counterparty_key_version=1")},
		{"amount adopted for money on hold", "LP013 booked already", proposeCase("s5", "ADOPT") + ";" + approveCase("s5") + ";" + adopt("t-d5", "s5", "amount=6")},
		{"amount adopted for the transfer alone", "23503 wallet_deposit_source", proposeCase("s6", "ADOPT") + ";" + approveCase("s6") + ";" + adopt("t-d6", "s6", "amount=6")},
		{"credit under a contradiction", contradict, final},
		{"receiver taken as somebody else", "LP014 somebody else", found + walletStep("deposit", "d8", "OBSERVED", "wallet_account_id='w2'")},
		{"receiver taken without a report", "LP013 approved claim", walletStep("deposit", "d8", "OBSERVED", "wallet_account_id='w1'")},
		{"receiver taken for money on hold", "LP013 approved claim", strings.NewReplacer("t-d8", "t-d3", ethAddress, walletReceivers["w1/TRC20"]).Replace(found) + "SET LOCAL session_replication_role=replica;UPDATE wallet_crypto_addresses SET network='SOL' WHERE network='TRC20' AND wallet_account_id='w1';SET LOCAL session_replication_role=origin;" +
			walletStep("deposit", "d3", "COMPLIANCE_HOLD", "wallet_account_id='w1'")},
	})
	if refused := d.try(t.Context(), d.a, walletTransfer("t9", "USDT", "TRC20", "tx9", "1", "DEPOSIT")+walletDeposit("d9", "t9", "'w2'", "USDT", "TRC20", "1")); !refusedBy(refused, "LP014 wallet_deposit_receiver") {
		t.Fatal("the caller cannot tell that the receiver has changed", refused)
	}
	d.run(t, found+walletStep("deposit", "d8", "OBSERVED", "wallet_account_id='w1'"), named("t-d7", "late"),
		proposeCase("s6", "ADOPT"), approveCase("s6"), "UPDATE channel_cases SET attempts=attempts+1,due_at=now()+interval '1 minute' WHERE subject='s6'",
		adopt("t-d6", "s6", "amount=6,counterparty_cipher=~b~,counterparty_key_version=1")+";"+walletStep("deposit", "d6", "OBSERVED", "amount=6")+";"+executeCase("s6", ",replaced_cipher=~was~,replaced_key_version=1"),
		// On hold the payer alone may still be corrected.
		proposeCase("s5", "ADOPT"), approveCase("s5"), adopt("t-d5", "s5", "counterparty_cipher=~b~,counterparty_key_version=1")+";"+executeCase("s5", ",replaced_cipher=~was~,replaced_key_version=1"),
		proposeCase("s7", "KEEP"), approveCase("s7"), executeCase("s7", ""))
	expect(t, d.b, "(SELECT amount=6 AND adopted_case_id IS NOT NULL FROM channel_transfers WHERE transfer_id='t-d6') AND (SELECT attempts=2 AND approved_at>=proposed_at AND executed_at>=approved_at FROM channel_cases WHERE subject='s6')")
	d.refuse(t, []refusal{
		{"second report adopted", nobody, "SET LOCAL session_replication_role=replica;UPDATE channel_cases SET transfer_id='t-d6',status='APPROVED',closed_at=NULL,executed_at=NULL,replaced_cipher=NULL,replaced_key_version=NULL WHERE subject='s5';SET LOCAL session_replication_role=origin;" + adopt("t-d6", "s5", "amount=7")},
		// Two screenings that differ are a clear one and a risky one, whatever was decided.
		{"credit after a screening that differs", "LP013 called this money risky", final},
		{"late payer replaced", only, named("t-d7", "other")},
	})
	d.rekey(t, "channel_transfers", "channel_cases")
}

// Two people decide, and the process that carries it out closes the case.
func TestWalletCases(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	pay := func(kind, subject string) string { return payCase(kind, subject, "UNPAID", "NULL") }
	for _, kind := range []string{"PAYOUT_DISPUTE", "PAYOUT_RESOLUTION", "COST_CONFLICT", "RETURN_CLAIM"} {
		d.run(t, pay(kind, kind))
	}
	for _, kind := range []string{"FAKE_TOKEN", "BAD_LINE", "SECOND_SPELLING", "NATIVE_TO_CUSTOMER", "REBOOKED", "MISMATCHED_ANSWER", "SCREENING_DIVERGENT", "TRANSFER_DIVERGENT"} {
		d.run(t, caseRow+"'"+kind+"','t1','"+kind+"',#a#)")
	}
	d.run(t, caseRow+"'FAKE_TOKEN','t1','proposed',#a#)", proposeCase("proposed", "RECHECK"), caseRow+"'FAKE_TOKEN','t1','approved',#a#)", proposeCase("approved", "DISMISS"), approveCase("approved"),
		caseRow+"'FAKE_TOKEN','t1','over',#a#)", proposeCase("over", "DISMISS"), approveCase("over"), executeCase("over", ""),
		caseRow+"'FAKE_TOKEN','t1','back',#a#)", proposeCase("back", "DISMISS"), approveCase("back"), "UPDATE channel_cases SET attempts=1 WHERE subject='back'", returnCase("back"), proposeCase("back", "RECHECK"), returnCase("back"),
		caseRow+"'BAD_LINE',NULL,'nameless',#a#)", caseRow+"'BAD_LINE',NULL,'line',#b#)", strings.Replace(proposeCase("line", "RECHECK"), "grounds=", "asked_movement='{}',grounds=", 1),
		caseRow+"'TRANSFER_DIVERGENT','t1','counted',#b#)", "UPDATE channel_cases SET confirmations=3,required_confirmations=3,policy_version=1 WHERE subject='counted'",
		// The same report once more counts, and after the end it is a new case.
		"UPDATE channel_cases SET seen=2,last_seen_at='2001-01-01' WHERE subject='proposed'", caseRow+"'FAKE_TOKEN','t1','over',#a#)",
		"UPDATE channel_cases SET status='CLOSED',closed_at=now(),returned_by='ops-2',return_reason='the letter is about another payment' WHERE subject='RETURN_CLAIM'")
	expect(t, d.b, `(SELECT jsonb_array_length(rounds)=2 AND rounds->0->>'decision'='DISMISS' AND rounds->0->>'approved_by'='ops-2' AND rounds->0->>'attempts'='1' AND rounds->0->>'returned_by'='wallet-funds'
 AND rounds->1->>'decision'='RECHECK' AND rounds->1->>'proposed_by'='ops-1' AND rounds->1->>'approved_by' IS NULL AND attempts=0 FROM channel_cases WHERE subject='back')`)
	with := func(subject, set string) string {
		return "UPDATE channel_cases SET " + set + " WHERE subject='" + subject + "'"
	}
	// The count is that of the last report, which may not be final any more.
	d.run(t, with("counted", "confirmations=4"), with("counted", "confirmations=NULL,required_confirmations=NULL,policy_version=NULL"))
	d.run(t, caseRow+"'TRANSFER_DIVERGENT','t1','failed',#c#)", proposeCase("failed", "KEEP"), approveCase("failed"), with("failed", "attempts=1"))
	failed := "LP013 two people take back"
	byHand := func(name string) string {
		return strings.Replace(returnCase("failed"), "'wallet-funds'", "'"+name+"'", 1)
	}
	recall := with("failed", "recall_by='ops-3',recall_request='r-1',recall_reason='it cannot be done',recalled_at=now()")
	made, start, count := "LP013 decision was already made", "LP013 cannot start like this", "LP013 over or was counted wrongly"
	refusals := []refusal{
		{"same report opens a second case", "23505 channel_case_open", caseRow + "'FAKE_TOKEN','t1','FAKE_TOKEN',#a#)"},
		{"case starts decided", start, strings.Replace(pay("PAYOUT_DISPUTE", "x"), "'PAYOUT_DISPUTE'", "'FAKE_TOKEN'", 1)},
		{"payment case without a proposal", start, caseRow + "'PAYOUT_DISPUTE',NULL,'x',#x#)"},
		{"case starts with a history", start, strings.Replace(caseRow, "transfer_id,", "rounds,transfer_id,", 1) + "'FAKE_TOKEN','[1]','t1','x',#x#)"},
		{"case starts seen twice", start, strings.Replace(caseRow, "transfer_id,", "seen,transfer_id,", 1) + "'FAKE_TOKEN',2,'t1','x',#x#)"},
		{"case at an unknown account", "23503", strings.Replace(caseRow, "'pool'", "'pool-9'", 1) + "'FAKE_TOKEN','t1','x',#x#)"},
		{"case without its report", "23502", strings.Replace(caseRow, "~report~", "NULL", 1) + "'FAKE_TOKEN','t1','x',#x#)"},
		{"payment case without its evidence", "23502", strings.Replace(pay("PAYOUT_DISPUTE", "x"), "~report~", "NULL", 1)},
		{"payment case without a letter", "23514 channel_case_payment", strings.Replace(pay("PAYOUT_DISPUTE", "x"), "'L-1'", "NULL", 1)},
		{"payment case without a declaration", "23514 channel_case_payment", strings.Replace(pay("PAYOUT_DISPUTE", "x"), "'not paid out'", "NULL", 1)},
		{"payment case opened again", "23514 channel_case_payment", returnCase("PAYOUT_DISPUTE")},
		{"deposit case with a letter", "23514 channel_case_payment", strings.Replace(caseRow, "transfer_id,", "letter_number,transfer_id,", 1) + "'FAKE_TOKEN','L-1','t1','x',#x#)"},
		{"deposit case refused for good", "23514 channel_case_payment", with("proposed", "status='CLOSED',closed_at=now(),returned_by='ops-2',return_reason='no'")},
		{"cost without an amount", "23514 channel_case_costs", strings.NewReplacer("letter_number,", "seen_cost_asset,letter_number,", "'L-1'", "'TRX','L-1'").Replace(pay("COST_CONFLICT", "x"))},
		{"decided cost without an amount", "23514 channel_case_costs", strings.NewReplacer("letter_number,", "revised_cost_asset,letter_number,", "'L-1'", "'TRX','L-1'").Replace(pay("COST_CONFLICT", "x"))},
		{"approved by the same person", "23514 channel_case_two_people", strings.Replace(approveCase("proposed"), "'ops-2'", "'ops-1'", 1)},
		{"approved without a proposal", "LP013 cannot move", approveCase("FAKE_TOKEN")},
		{"closed without an approval", "LP013 cannot move", with("FAKE_TOKEN", "status='CLOSED',closed_at=now()")},
		{"closed before it was carried out", "23514 channel_case_", with("approved", "status='CLOSED',closed_at=now()")},
		{"carried out and still open", "23514 channel_case_end", with("approved", "executed_at=now()")},
		{"closed without a time", "23514 channel_case_end", with("PAYOUT_DISPUTE", "status='CLOSED',returned_by='ops-2',return_reason='no'")},
		{"carried out without an approval", "23514 channel_case_approval", strings.Replace(executeCase("proposed", ""), "attempts=attempts+1,", "", 1)},
		{"proposal without grounds", "23514 channel_case_proposal", strings.Replace(proposeCase("FAKE_TOKEN", "RECHECK"), "'as agreed'", "NULL", 1)},
		{"proposal without the facts", "23514 channel_case_proposal", strings.Replace(proposeCase("FAKE_TOKEN", "RECHECK"), "#facts#", "NULL", 1)},
		{"approval without a time limit", "23514 channel_case_approval", strings.Replace(approveCase("proposed"), "now()+interval '1 day'", "NULL", 1)},
		{"attempt before an approval", "23514 channel_case_approval", with("proposed", "attempts=1")},
		{"approval of something else", made, strings.Replace(approveCase("proposed"), "status='APPROVED'", "status='APPROVED',decision='DISMISS'", 1)},
		{"approval on other facts", made, strings.Replace(approveCase("proposed"), "status='APPROVED'", "status='APPROVED',decided_digest=#other#", 1)},
		{"proposal changed", made, with("proposed", "decision='DISMISS'")},
		{"approver replaced", made, with("approved", "approved_by='ops-3'")},
		{"time limit moved", made, with("approved", "execute_by=execute_by+interval '1 day'")},
		{"something else carried out", made, executeCase("approved", ",decision='RECHECK'")},
		{"returned by nobody", "23514 channel_case_return", strings.Replace(returnCase("proposed"), "returned_by='wallet-funds'", "returned_by=NULL", 1)},
		{"proposed beside its return", "23514 channel_case_return", strings.Replace(proposeCase("back", "RECHECK"), ",returned_by=NULL,return_reason=NULL", "", 1)},
		{"history rewritten", "LP003", with("back", "rounds='[]'")},
		{"report rewritten", "LP003", with("FAKE_TOKEN", "evidence_cipher=~other~")},
		{"case about something else", "LP003", with("FAKE_TOKEN", "transfer_id='t2'")},
		{"case erased", "LP003", "DELETE FROM channel_cases"},
		{"case changed after its end", count, "UPDATE channel_cases SET seen=seen+1 WHERE subject='over' AND status='CLOSED'"},
		{"report forgotten", count, with("proposed", "seen=1")},
		{"report counted twice", count, with("proposed", "seen=4")},
		{"attempt forgotten", count, with("approved", "attempts=attempts+2")},
		{"request used twice", "23505 channel_requests_pkey", strings.Replace(proposeCase("FAKE_TOKEN", "RECHECK"), "'p-'||case_id||'-'||jsonb_array_length(rounds)", "'p-RETURN_CLAIM'", 1)},
		{"approval used twice", "23505 channel_requests_pkey", strings.Replace(approveCase("proposed"), "'a-'||case_id||'-'||jsonb_array_length(rounds)", "(SELECT approve_request FROM channel_cases WHERE subject='approved')", 1)},
		{"movement for a case that has one", "23514 channel_case_movement", strings.Replace(proposeCase("BAD_LINE", "RECHECK"), "grounds=", "asked_movement='{}',grounds=", 1)},
		{"line asked about without a movement", "23514 channel_case_movement", proposeCase("nameless", "RECHECK")},
		{"dismissed line with a movement", "23514 channel_case_movement", strings.Replace(proposeCase("nameless", "DISMISS"), "grounds=", "asked_movement='{}',grounds=", 1)},
		{"approval of another movement", made, strings.Replace(approveCase("line"), "status='APPROVED'", "status='APPROVED',asked_movement='[]'", 1)},
		{"count for a report that contradicts nothing", "23514 channel_case_final", with("FAKE_TOKEN", "confirmations=3,required_confirmations=3")},
		{"count without its rule", "23514 channel_case_final", with("TRANSFER_DIVERGENT", "confirmations=3")},
		{"policy without a count", "23514 channel_case_final", with("TRANSFER_DIVERGENT", "policy_version=1")},
		{"too few confirmations", "23514 channel_case_final", with("TRANSFER_DIVERGENT", "confirmations=2,required_confirmations=3")},
		{"count changed after the end", count, "UPDATE channel_cases SET confirmations=4,required_confirmations=3 WHERE subject='over' AND status='CLOSED'"},
		{"recall before it has failed", failed, strings.Replace(recall, "'failed'", "'approved'", 1)},
		{"recall of a proposal", failed, strings.Replace(recall, "'failed'", "'proposed'", 1)},
		{"second recall", failed, recall + ";" + strings.NewReplacer("'ops-3'", "'ops-4'", "'r-1'", "'r-2'").Replace(recall)},
		{"recall without a reason", "23514 channel_case_recall", strings.Replace(recall, "'it cannot be done'", "NULL", 1)},
		{"taken back without a recall", failed, byHand("ops-3")},
		{"taken back by one person", failed, recall + ";" + byHand("ops-3")},
		{"recall under a used number", "23505 channel_requests_pkey", strings.Replace(recall, "'r-1'", "'p-RETURN_CLAIM'", 1)},
		{"replacement without its key", "23514 channel_case_replaced", proposeCase("TRANSFER_DIVERGENT", "ADOPT") + ";" + approveCase("TRANSFER_DIVERGENT") + ";" + executeCase("TRANSFER_DIVERGENT", ",replaced_cipher=~was~")},
		{"replacement that nobody decided", "23514 channel_case_replaced", executeCase("approved", ",replaced_cipher=~was~,replaced_key_version=1")},
		{"replacement that nobody kept", "23514 channel_case_replaced", proposeCase("TRANSFER_DIVERGENT", "ADOPT") + ";" + approveCase("TRANSFER_DIVERGENT") + ";" + executeCase("TRANSFER_DIVERGENT", "")},
	}
	for kind, decision := range map[string]string{"TRANSFER_DIVERGENT": "RECHECK", "SCREENING_DIVERGENT": "ADOPT", "FAKE_TOKEN": "KEEP", "REBOOKED": "ADOPT"} {
		refusals = append(refusals, refusal{"decision that does not fit " + kind, "23514 channel_case_decision", proposeCase(kind, decision)})
	}
	d.refuse(t, refusals)
	d.run(t, recall+";"+byHand("ops-4"))
	expect(t, d.b, "(SELECT status='OPEN' AND recall_by IS NULL AND rounds->0->>'recall_by'='ops-3' AND rounds->0->>'returned_by'='ops-4' FROM channel_cases WHERE subject='failed')")
	// Two processes carry out the same decision.
	d.onlyOne(t, executeCase("approved", ""), executeCase("approved", ""), count)
}

// The customer is found through the index, whatever the number of addresses.
func TestWalletReceiverIndex(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `SET LOCAL session_replication_role=replica;INSERT INTO wallet_crypto_addresses(entity_id,wallet_account_id,network,address,provider,provider_reference)
 SELECT 'issuer','many-'||n,'ERC20','0x'||lpad(to_hex(n),40,'0'),'cobo','many-'||n FROM generate_series(1,5000) n;`+walletArrival("w1", "t9", "USDT", "ERC20", "tx9", "5", "DEPOSIT"))
		return err
	}))
	_, err := d.a.Exec(t.Context(), "ANALYZE wallet_crypto_addresses")
	requireOK(t, err)
	var owner string
	var read int64
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), "SELECT wallet_transfer_owner('issuer','t9')").Scan(&owner); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `SELECT pg_stat_get_xact_tuples_returned('wallet_crypto_addresses'::regclass)+sum(pg_stat_get_xact_tuples_returned(indexrelid))
 FROM pg_index WHERE indrelid='wallet_crypto_addresses'::regclass`).Scan(&read)
	}))
	if owner != "w1" || read < 1 || read > 9 {
		t.Fatal("the addresses were read one by one", owner, read)
	}
}
