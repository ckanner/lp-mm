//go:build integration

package integration

import (
	"strings"
	"testing"
)

const (
	walletAccountRows = "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1'),('issuer','w2','u2','party2'); UPDATE wallet_accounts SET status='ACTIVE'"
	virtualAccount    = "INSERT INTO wallet_virtual_accounts(entity_id,account_hmac_key_version,virtual_account_id,wallet_account_id,currency,provider,provider_reference,details_cipher,details_key_version,account_hmac,account_last4) VALUES('issuer',1,"
	cryptoAddress     = "INSERT INTO wallet_crypto_addresses(entity_id,wallet_account_id,network,address,provider,provider_reference) VALUES('issuer',"
	beneficiary       = "INSERT INTO wallet_beneficiaries(entity_id,saved,intent_hmac_key_version,target_hmac_key_version,beneficiary_id,wallet_account_id,client_beneficiary_id,intent_hmac,currency,rail,target_cipher,target_key_version,target_hmac,display_target) VALUES('issuer',true,1,1,"
	// One that a withdrawal has written. The second value tells whether it is saved.
	unnumbered      = "INSERT INTO wallet_beneficiaries(entity_id,target_hmac_key_version,beneficiary_id,wallet_account_id,saved,currency,rail,target_cipher,target_key_version,target_hmac,display_target) VALUES('issuer',1,"
	webhookEvent    = "INSERT INTO channel_webhook_events(provider,content_hmac_key_version,subject,evidence_cipher,evidence_key_version,delivery_event_id,entity_id,kind,content_hmac,raw_cipher,raw_key_version,detail) VALUES('cobo',1,'payout:cobo:p1',~seen~,1,"
	webhookConflict = "INSERT INTO channel_webhook_conflicts(provider,content_hmac_key_version,delivery_event_id,content_hmac,raw_cipher,raw_key_version) VALUES('cobo',1,"
	transferDetail  = `{"env":"SIMULATED","provider_account":"pool","asset":"USDT","network":"TRC20","external_tx_id":"tx1","line_index":"0","kind":"DEPOSIT","status":"BOOKED","amount":"100.000001"}`
	ethAddress      = "0xAbCdEf0123456789aBcDeF0123456789abcdef01"
	tronAddress     = "TXyz123456789ABCDEFGHJKLMNPQRSTUVW"
	solAddress      = "7xKXtg2CW87d97TXJSDpbD5jBkheTqA83TZRuJosgAsU"
)

const lookup = "INSERT INTO channel_lookups(entity_id,provider,environment,kind,reference,recorded,triggers,due_at) VALUES('issuer','cobo','sandbox',"

// lookupOf asks about a movement. The rest is the count of messages and the line.
func lookupOf(kind, reference, line string) string {
	return "INSERT INTO channel_lookups(entity_id,provider,environment,kind,reference,recorded,triggers,due_at,provider_account,asset,network,external_tx_id,line_index) VALUES('issuer','cobo','sandbox','" +
		kind + "','" + reference + "',false,1,now(),'pool','USDT','TRC20','tx1'," + line + ")"
}

func lookupClaim(reference, until string) string {
	return "UPDATE channel_lookups SET claimed_by='w1',claimed_until=" + until + ",claimed_triggers=triggers,attempts=attempts+1 WHERE ended_at IS NULL AND reference='" + reference + "'"
}

func lookupEnd(reference, result string) string {
	return "UPDATE channel_lookups SET claimed_by=NULL,claimed_until=NULL,result='" + result + "',ended_at='2001-01-01' WHERE ended_at IS NULL AND reference='" + reference + "'"
}

func TestWalletChannelTables(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	d.reversible(t, "00040_wallet_channels")
	tables := []string{"wallet_virtual_accounts", "wallet_crypto_addresses", "wallet_beneficiaries", "channel_webhook_events", "channel_webhook_conflicts", "channel_lookups", "channel_facts", "channel_fact_seals"}
	d.names = append(d.names, tables...)
	d.users(t)
	unreadable := "unreadable:" + strings.Repeat("e", 128) + ":" + strings.Repeat("0a", 32)
	d.run(t, walletAccountRows,
		virtualAccount+"'va1','w1','USD','bank','acct1',~va1~,1,#va1#,'6789')", virtualAccount+"'va0','w2','USD','bank','acct0',~va0~,1,#va0#,'0001')",
		"UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va0'", virtualAccount+"'va2','w2','USD','bank','acct2',~va2~,1,#va2#,'0002')",
		cryptoAddress+"'w1','ERC20','"+ethAddress+"','cobo','x1'),('issuer','w1','TRC20','"+tronAddress+"','cobo','x2'),('issuer','w1','SOL','"+solAddress+"','cobo','x3')",
		cryptoAddress+"'w2','SOL','SIMSOL"+strings.Repeat("ab", 20)+"','cobo','x4')",
		beneficiary+"'b1','w1','c1',#i1#,'USD','USD_ABA',~t1~,1,#t1#,'****6789')", beneficiary+"'b2','w1','c2',#i2#,'USDT','TRC20',~t2~,1,#t2#,'"+tronAddress+"')",
		beneficiary+"'b0','w1','c0',#i0#,'USDT','SOL',~t0~,1,#t0#,'"+solAddress+"')",
		"UPDATE wallet_beneficiaries SET verified_at='2001-01-01',verified_by='reviewer' WHERE beneficiary_id IN ('b0','b1')",
		"UPDATE wallet_beneficiaries SET deleted_at='2001-01-01' WHERE beneficiary_id='b0'",
		// A payment to a deleted target may be waiting, so it can still be revoked.
		"UPDATE wallet_beneficiaries SET revoked_at='2001-01-01',revoked_by='compliance',revoke_reference='case-1' WHERE beneficiary_id='b0'",
		// The same target again, without the earlier verification.
		beneficiary+"'b3','w1','c3',#i3#,'USDT','SOL',~t0~,1,#t0#,'"+solAddress+"')",
		// What was typed for one withdrawal leaves the place free, however often.
		unnumbered+"'b4','w1',false,'USDT','SOL',~t0~,1,#t0#,'"+solAddress+"'),('issuer',1,'b5','w1',false,'USDT','SOL',~t0~,1,#t0#,'"+solAddress+"')",
		unnumbered+"'b6','w1',true,'USDT','ERC20',~t6~,1,#t6#,'"+ethAddress+"')", "UPDATE wallet_beneficiaries SET deleted_at='2001-01-01' WHERE beneficiary_id='b6'",
		webhookEvent+"'e1','issuer','TRANSFER',#e1#,~e1~,1,'"+transferDetail+"'),('cobo',1,'payout:cobo:p2',~seen~,1,'e2','issuer','PAYOUT',#e2#,~e2~,1,'{}'),('cobo',1,'account:cobo:a1',~seen~,1,'e3','issuer','ACCOUNT',#e3#,~e3~,1,'{}')",
		strings.Replace(webhookEvent, ",detail)", ",detail,counterparty_cipher,counterparty_key_version)", 1)+"'e4','issuer','TRANSFER',#e4#,~e4~,1,'"+transferDetail+"',~name~,1)",
		"UPDATE channel_webhook_events SET attempts=1,last_error='HANDLER_FAILED' WHERE delivery_event_id='e1'",
		"UPDATE channel_webhook_events SET state='PROCESSED',disposition='TRIGGERED',reference='payout1',unverified=true,cost_conflict='payout:cobo:p2#cost:TRX:1',processed_at='2001-01-01' WHERE delivery_event_id='e2'",
		webhookConflict+"'e1',#e1-other#,~other~,1)",
		// It is compared with its own event only.
		webhookConflict+"'e2',#e1#,~e1~,1)",
		strings.Replace(webhookEvent, "'cobo'", "'bank'", 1)+"'e1','issuer','PAYOUT',#bank#,~bank~,1,'{}')", webhookConflict+"'e1',#bank#,~bank~,1)",
		// A delivery whose own number has the full length cannot be read.
		webhookEvent+"'"+unreadable+"','issuer','UNREADABLE',#e5#,~e5~,1,'{}')", "UPDATE channel_webhook_events SET state='PROCESSED',disposition='UNREADABLE',unverified=false,processed_at=now() WHERE kind='UNREADABLE'",
	)
	d.run(t, webhookEvent+"'e6','issuer','PAYOUT',#e6#,~e6~,1,'{}'),('cobo',1,'payout:cobo:p7',~seen~,1,'e7','issuer','PAYOUT',#e7#,~e7~,1,'{}')",
		"UPDATE channel_webhook_events SET attempts=8,failures=8,lease_until=now(),due_at={60} WHERE delivery_event_id IN ('e6','e7')",
		"UPDATE channel_webhook_events SET state='SUSPENDED',lease_until=NULL,last_error='HANDLER_FAILED',suspended_at='2001-01-01' WHERE delivery_event_id IN ('e6','e7')",
		"UPDATE channel_webhook_events SET state='RECEIVED',failures=0,suspended_at=NULL,released_by='operator',release_reference='case-1',released_at='2001-01-01' WHERE delivery_event_id='e7'",
		"INSERT INTO channel_facts(entity_id,subject,created_at,changed_at) VALUES('issuer','payout:cobo:p0','2001-01-01','2001-01-01'),('issuer','payout:cobo:p1',now(),now()),('issuer','payout:cobo:p2',now(),now())",
		"UPDATE channel_facts SET stage='PLANNED',outcome='REQUESTED',registered=true,observed_at=now(),source_channel='REQUEST' WHERE subject='payout:cobo:p1'",
		"UPDATE channel_facts SET stage='OPEN',outcome='PARTIAL',progress=600,unverified=true,source_channel='QUERY',cost_asset='ETH',cost_amount=0,cost_at=now(),cost_stage='OPEN',cost_progress=600,cost_conflicts='{a,b}' WHERE subject='payout:cobo:p1'",
		"UPDATE channel_facts SET stage='FINAL',outcome='SUCCEEDED',progress=1000,observed_at=now(),source_channel='QUERY',source_reference='e2' WHERE subject='payout:cobo:p2'",
		"INSERT INTO channel_fact_seals(entity_id,subject,name,seal_hmac,seal_hmac_key_version,recorded_at) VALUES('issuer','payout:cobo:p1','target',#target#,1,'2001-01-01'),('issuer','payout:cobo:p2','target',#target2#,1,'2001-01-01')")
	d.run(t, lookup+"'PAYOUT','p1',true,0,'2001-01-01')", lookup+"'PAYOUT','p2',true,1,now())", lookup+"'PAYOUT','p3',false,1,now())", lookup+"'DECISION','app1:1',true,1,now())", lookupOf("TRANSFER", "t1", "0"),
		lookupClaim("p2", "{600}"), lookupClaim("app1:1", "clock_timestamp()+interval '10 milliseconds'"), "SELECT pg_sleep(0.02)", lookupClaim("app1:1", "{600}"),
		// A question that has ended leaves room for the next one about the same.
		lookupClaim("t1", "{600}"), lookupEnd("t1", "FINAL"), lookupOf("TRANSFER", "t1", "0"))
	expect(t, d.b, "(SELECT bool_and(created_at>now()-interval '1 hour' AND (ended_at IS NULL OR ended_at>created_at)) FROM channel_lookups)")
	expect(t, d.b, "(SELECT bool_and(created_at>now()-interval '1 hour' AND (changed_at>created_at OR stage='NONE')) FROM channel_facts) AND (SELECT bool_and(recorded_at>now()-interval '1 hour') FROM channel_fact_seals)")
	expect(t, d.b, "(SELECT bool_and(coalesce(suspended_at,released_at)>=received_at) FROM channel_webhook_events WHERE delivery_event_id IN ('e6','e7'))")
	for _, disposition := range []string{"TRIGGERED", "UNKNOWN_REFERENCE", "OVERLOADED", "ENDED"} {
		d.run(t, webhookEvent+"'e-"+disposition+"','issuer','PAYOUT',#e#,~e~,1,'{}')", "UPDATE channel_webhook_events SET state='PROCESSED',disposition='"+disposition+"',unverified=false,processed_at=now() WHERE delivery_event_id='e-"+disposition+"'")
	}
	expect(t, d.b, "(SELECT bool_and(verified_at>=created_at) AND NOT bool_or(deleted_at<verified_at) FROM wallet_beneficiaries WHERE verified_at IS NOT NULL) AND (SELECT verified_at IS NULL FROM wallet_beneficiaries WHERE beneficiary_id='b3')")
	expect(t, d.b, "(SELECT revoked_at>=deleted_at AND verified_by='reviewer' FROM wallet_beneficiaries WHERE beneficiary_id='b0')")
	expect(t, d.b, "(SELECT processed_at>=received_at FROM channel_webhook_events WHERE delivery_event_id='e2') AND (SELECT status_at>created_at FROM wallet_virtual_accounts WHERE virtual_account_id='va0')")

	// What a message would write if it could.
	told := func(subject string) string {
		return "INSERT INTO channel_facts(entity_id,subject) VALUES('issuer','" + subject + "');UPDATE channel_facts SET stage='OPEN',outcome='REPORTED',source_channel='WEBHOOK',source_reference='e2' WHERE subject='" + subject + "'"
	}
	d.refuse(t, []refusal{
		{"event that decides something", "23514 channel_webhook_events_disposition_check", "UPDATE channel_webhook_events SET state='PROCESSED',disposition='APPLIED',unverified=false,processed_at=now() WHERE delivery_event_id='e1'"},
		{"second bank account", "23505 wallet_va_one_active", virtualAccount + "'va9','w1','USD','bank','acct9',~va9~,1,#va9#,'0009')"},
		{"bank account shared", "23505 wallet_va_number", "UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va1';" + virtualAccount + "'va9','w1','USD','bank','acct9',~va9~,1,#va2#,'0009')"},
		{"provider number shared", "23505 wallet_va_reference", "UPDATE wallet_virtual_accounts SET status='CLOSED' WHERE virtual_account_id='va1';" + virtualAccount + "'va9','w1','USD','bank','acct2',~va9~,1,#va9#,'0009')"},
		{"bank account moved", "LP003", "UPDATE wallet_virtual_accounts SET wallet_account_id='w2' WHERE virtual_account_id='va1'"},
		{"bank account reopened", "LP013 cannot move", "UPDATE wallet_virtual_accounts SET status='ACTIVE' WHERE virtual_account_id='va0'"},
		{"bank account of nobody", "23503", virtualAccount + "'va9','w9','USD','bank','acct9',~va9~,1,#va9#,'0009')"},
		{"address for two customers", "23505 wallet_address_once", cryptoAddress + "'w2','ERC20','" + ethAddress + "','cobo','x9')"},
		{"address in another case", "23505 wallet_address_once", cryptoAddress + "'w2','ERC20','" + strings.ToLower(ethAddress) + "','cobo','x9')"},
		{"tron address for two customers", "23505 wallet_address_once", cryptoAddress + "'w2','TRC20','" + tronAddress + "','cobo','x9')"},
		{"second address on a network", "23505 wallet_crypto_addresses_pkey", cryptoAddress + "'w1','ERC20','0x" + strings.Repeat("1", 40) + "','cobo','x9')"},
		{"address of another chain", "23514 wallet_address_shape", cryptoAddress + "'w2','ERC20','" + tronAddress + "','cobo','x9')"},
		{"simulated address of another chain", "23514 wallet_address_shape", cryptoAddress + "'w2','ERC20','SIMTRC20" + strings.Repeat("ab", 20) + "','cobo','x9')"},
		{"simulated address malformed", "23514 wallet_address_shape", cryptoAddress + "'w2','ERC20','SIMERC20" + strings.Repeat("z", 40) + "','cobo','x9')"},
		{"address of an unsupported chain", "23514 wallet_crypto_addresses_network_check", cryptoAddress + "'w2','BTC','" + solAddress + "','cobo','x9')"},
		{"address replaced", "LP003", "UPDATE wallet_crypto_addresses SET address='" + solAddress + "' WHERE network='SOL' AND wallet_account_id='w2'"},
		{"address released", "LP003", "DELETE FROM wallet_crypto_addresses"},
		{"address of nobody", "23503", cryptoAddress + "'w9','ERC20','0x" + strings.Repeat("1", 40) + "','cobo','x9')"},
		{"target edited", "LP003", "UPDATE wallet_beneficiaries SET target_cipher=~evil~,target_hmac=#evil# WHERE beneficiary_id='b1'"},
		{"target text edited", "LP003", "UPDATE wallet_beneficiaries SET display_target='****0000' WHERE beneficiary_id='b1'"},
		{"target moved to another customer", "LP003", "UPDATE wallet_beneficiaries SET wallet_account_id='w2' WHERE beneficiary_id='b2'"},
		{"target erased", "LP003", "DELETE FROM wallet_beneficiaries"},
		{"target added twice", "23505 wallet_beneficiary_target", beneficiary + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t1~,1,#t1#,'****6789')"},
		{"target request repeated", "23505 wallet_beneficiary_request", beneficiary + "'b9','w1','c1',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789')"},
		{"target saved twice by withdrawals", "23505 wallet_beneficiary_target", unnumbered + "'b9','w1',true,'USD','USD_ABA',~t1~,1,#t1#,'****6789')"},
		{"target with a number and no digest", "23514 wallet_beneficiary_intent", "INSERT INTO wallet_beneficiaries SELECT (jsonb_populate_record(b,'{\"beneficiary_id\":\"b9\",\"client_beneficiary_id\":\"c9\",\"deleted_at\":null,\"revoked_at\":null,\"revoked_by\":null,\"revoke_reference\":null}')).* FROM wallet_beneficiaries b WHERE beneficiary_id='b6'"},
		{"target with a digest and no number", "23514 wallet_beneficiary_intent", "INSERT INTO wallet_beneficiaries SELECT (jsonb_populate_record(b,'{\"beneficiary_id\":\"b9\",\"client_beneficiary_id\":null,\"deleted_at\":null,\"revoked_at\":null,\"revoked_by\":null,\"revoke_reference\":null,\"verified_at\":null,\"verified_by\":null}')).* FROM wallet_beneficiaries b WHERE beneficiary_id='b0'"},
		{"numbered target that is not saved", "23514 wallet_beneficiary_saved", strings.Replace(beneficiary, "true", "false", 1) + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789')"},
		{"target of one withdrawal deleted", "23514 wallet_beneficiary_saved", "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='b4'"},
		{"target of one withdrawal saved afterwards", "LP003", "UPDATE wallet_beneficiaries SET saved=true WHERE beneficiary_id='b4'"},
		{"deleted target without a number restored", "LP013", "UPDATE wallet_beneficiaries SET deleted_at=NULL WHERE beneficiary_id='b6'"},
		{"target of nobody", "23503", beneficiary + "'b9','w9','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789')"},
		{"target added as verified", "LP013", strings.Replace(beneficiary, "display_target)", "display_target,verified_at,verified_by)", 1) + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789',now(),'reviewer')"},
		{"target verified again", "LP013", "UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='other' WHERE beneficiary_id='b1'"},
		{"target verification withdrawn", "LP013", "UPDATE wallet_beneficiaries SET verified_at=NULL,verified_by=NULL WHERE beneficiary_id='b1'"},
		{"target verified by nobody", "23514 wallet_beneficiary_reviewer", "UPDATE wallet_beneficiaries SET verified_at=now() WHERE beneficiary_id='b2'"},
		{"deleted target restored", "LP013", "UPDATE wallet_beneficiaries SET deleted_at=NULL WHERE beneficiary_id='b0'"},
		{"deleted target verified", "LP013", "UPDATE wallet_beneficiaries SET deleted_at=now() WHERE beneficiary_id='b2'; UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE beneficiary_id='b2'"},
		{"target revoked twice", "LP013 was already decided", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='other',revoke_reference='case-2' WHERE beneficiary_id='b0'"},
		{"revocation taken back", "LP013 was already decided", "UPDATE wallet_beneficiaries SET revoked_at=NULL,revoked_by=NULL,revoke_reference=NULL WHERE beneficiary_id='b0'"},
		{"revoked target verified", "LP013 was already decided", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='compliance',revoke_reference='case-2' WHERE beneficiary_id='b2'; UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE beneficiary_id='b2'"},
		{"deleted target revoked and restored", "LP013 was already decided", "UPDATE wallet_beneficiaries SET deleted_at=NULL,revoked_at=now(),revoked_by='compliance',revoke_reference='case-2' WHERE beneficiary_id='b6'"},
		{"deleted target revoked and verified", "LP013 was already decided", "UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='compliance',revoked_at=now(),revoked_by='compliance',revoke_reference='case-2' WHERE beneficiary_id='b6'"},
		{"target revoked by nobody", "23514 wallet_beneficiary_revoker", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoke_reference='case-2' WHERE beneficiary_id='b2'"},
		{"target revoked without a case", "23514 wallet_beneficiary_revoker", "UPDATE wallet_beneficiaries SET revoked_at=now(),revoked_by='compliance' WHERE beneficiary_id='b2'"},
		{"target added as revoked", "LP013 was already decided", strings.Replace(beneficiary, "display_target)", "display_target,revoked_at,revoked_by,revoke_reference)", 1) + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789',now(),'compliance','case-2')"},
		{"target rail of another currency", "23514 wallet_beneficiary_rail", beneficiary + "'b9','w1','c9',#i9#,'USDT','USD_ABA',~t9~,1,#t9#,'****6789')"},
		{"target number with a slash", "23514 wallet_beneficiaries_client_beneficiary_id_check", beneficiary + "'b9','w1','c/9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****6789')"},
		{"target text on two lines", "23514 wallet_beneficiaries_display_target_check", beneficiary + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'****'||chr(10)||'6789')"},
		{"target account number in clear", "23514 wallet_beneficiary_masked", beneficiary + "'b9','w1','c9',#i9#,'USD','USD_ABA',~t9~,1,#t9#,'123456789')"},
		{"event number with other content", "23505 channel_webhook_events_pkey", webhookEvent + "'e1','issuer','TRANSFER',#e1-other#,~e1~,1,'" + transferDetail + "')"},
		{"event number too long", "23514 channel_webhook_events_delivery_event_id_check", webhookEvent + "'" + strings.Repeat("e", 129) + "','issuer','PAYOUT',#e9#,~e9~,1,'{}')"},
		{"unreadable event without its digest", "23514 channel_webhook_events_delivery_event_id_check", webhookEvent + "'" + strings.TrimSuffix(unreadable, "0a") + "','issuer','UNREADABLE',#e9#,~e9~,1,'{}')"},
		{"event with an unknown result", "23514 channel_webhook_events_disposition_check", "UPDATE channel_webhook_events SET state='PROCESSED',disposition='IGNORED',unverified=false,processed_at=now() WHERE delivery_event_id='e1'"},
		{"event overwritten", "LP003", "UPDATE channel_webhook_events SET content_hmac=#e1-other#,raw_cipher=~other~ WHERE delivery_event_id='e1'"},
		{"event processed again", "LP013", "UPDATE channel_webhook_events SET attempts=9 WHERE delivery_event_id='e2'"},
		{"event reopened", "LP013", "UPDATE channel_webhook_events SET state='RECEIVED',disposition=NULL,reference=NULL,unverified=NULL,cost_conflict=NULL,processed_at=NULL WHERE delivery_event_id='e2'"},
		{"event attempts forgotten", "LP013", "UPDATE channel_webhook_events SET attempts=0 WHERE delivery_event_id='e1'"},
		{"event processed without a result", "23514 channel_event_result", "UPDATE channel_webhook_events SET state='PROCESSED',processed_at=now() WHERE delivery_event_id='e1'"},
		{"event arrives processed", "LP013 cannot start", strings.Replace(webhookEvent, ",detail)", ",detail,state,disposition,unverified,processed_at)", 1) + "'e9','issuer','PAYOUT',#e9#,~e9~,1,'{}','PROCESSED','TRIGGERED',false,now())"},
		{"event amount as a number", "23514 channel_event_text", webhookEvent + "'e9','issuer','PAYOUT',#e9#,~e9~,1,'{\"amount\":0.1}')"},
		{"event without its identity", "23514 channel_event_transfer", webhookEvent + "'e9','issuer','TRANSFER',#e9#,~e9~,1,'" + strings.Replace(transferDetail, "external_tx_id", "other", 1) + "')"},
		{"event amount malformed", "23514 channel_event_transfer", webhookEvent + "'e9','issuer','TRANSFER',#e9#,~e9~,1,'" + strings.Replace(transferDetail, "100.000001", "1e2", 1) + "')"},
		{"event line malformed", "23514 channel_event_transfer", webhookEvent + "'e9','issuer','TRANSFER',#e9#,~e9~,1,'" + strings.Replace(transferDetail, `"line_index":"0"`, `"line_index":"-1"`, 1) + "')"},
		{"event detail not an object", "23514 channel_webhook_events_detail_check", webhookEvent + "'e9','issuer','PAYOUT',#e9#,~e9~,1,'[]')"},
		{"event name without its key", "23514 channel_event_counterparty", strings.Replace(webhookEvent, ",detail)", ",detail,counterparty_cipher)", 1) + "'e9','issuer','PAYOUT',#e9#,~e9~,1,'{}',~name~)"},
		{"event result without its mark", "23514 channel_event_result", "UPDATE channel_webhook_events SET state='PROCESSED',disposition='TRIGGERED',processed_at=now() WHERE delivery_event_id='e1'"},
		{"event result before its time", "23514 channel_event_result", "UPDATE channel_webhook_events SET reference='payout1' WHERE delivery_event_id='e1'"},
		{"event contradiction before its time", "23514 channel_event_result", "UPDATE channel_webhook_events SET cost_conflict='c' WHERE delivery_event_id='e1'"},
		{"event suspended at no time", "23514 channel_event_suspended", "UPDATE channel_webhook_events SET state='SUSPENDED' WHERE delivery_event_id='e1'"},
		{"event suspended but received", "23514 channel_event_suspended", "UPDATE channel_webhook_events SET suspended_at=now() WHERE delivery_event_id='e1'"},
		{"event due while under way", "23514 channel_event_lease", "UPDATE channel_webhook_events SET lease_until=due_at+interval '1 second' WHERE delivery_event_id='e1'"},
		{"suspended event under way", "23514 channel_event_suspended", "UPDATE channel_webhook_events SET lease_until=now() WHERE delivery_event_id='e6'"},
		{"suspended event processed", "LP013 cannot move", "UPDATE channel_webhook_events SET state='PROCESSED',suspended_at=NULL,disposition='TRIGGERED',unverified=false,processed_at=now() WHERE delivery_event_id='e6'"},
		{"event released by nobody", "23514 channel_event_released", "UPDATE channel_webhook_events SET state='RECEIVED',suspended_at=NULL,release_reference='case-1',released_at=now() WHERE delivery_event_id='e6'"},
		{"event about something else", "LP003", "UPDATE channel_webhook_events SET subject='payout:cobo:p9' WHERE delivery_event_id='e1'"},
		{"event reading replaced", "LP003", "UPDATE channel_webhook_events SET evidence_cipher=~other~ WHERE delivery_event_id='e1'"},
		{"fact arrives known", "LP013 cannot start", "INSERT INTO channel_facts(entity_id,subject,stage,source_channel) VALUES('issuer','payout:cobo:p9','OPEN','QUERY')"},
		{"fact stored twice", "23505 channel_facts_pkey", "INSERT INTO channel_facts(entity_id,subject) VALUES('issuer','payout:cobo:p1')"},
		{"fact moves back", "LP013 cannot move", "UPDATE channel_facts SET stage='PLANNED' WHERE subject='payout:cobo:p1'"},
		{"final fact reopened", "LP013 cannot move", "UPDATE channel_facts SET stage='OPEN' WHERE subject='payout:cobo:p2'"},
		{"fact from nowhere", "23514 channel_fact_empty", "UPDATE channel_facts SET stage='OPEN' WHERE subject='payout:cobo:p0'"},
		{"empty fact with an outcome", "23514 channel_fact_empty", "UPDATE channel_facts SET outcome='ACCEPTED' WHERE subject='payout:cobo:p0'"},
		{"empty fact with an amount", "23514 channel_fact_empty", "UPDATE channel_facts SET progress=1 WHERE subject='payout:cobo:p0'"},
		{"empty fact registered", "23514 channel_fact_empty", "UPDATE channel_facts SET registered=true WHERE subject='payout:cobo:p0'"},
		{"empty fact unverified", "23514 channel_fact_empty", "UPDATE channel_facts SET unverified=true WHERE subject='payout:cobo:p0'"},
		{"empty fact with a time", "23514 channel_fact_empty", "UPDATE channel_facts SET observed_at=now() WHERE subject='payout:cobo:p0'"},
		{"empty fact with a cost", "23514 channel_fact_empty", "UPDATE channel_facts SET cost_asset='TRX',cost_amount=1,cost_stage='OPEN',cost_progress=0 WHERE subject='payout:cobo:p0'"},
		{"fact changed by a message", "23514 channel_facts_source_channel_check", "UPDATE channel_facts SET source_channel='WEBHOOK',source_reference='e2' WHERE subject='payout:cobo:p1'"},
		{"payment told by a message", "23514 channel_facts_source_channel_check", told("payout:cobo:p9")},
		{"review told by a message", "23514 channel_facts_source_channel_check", told("kyc:sim:app1:1")},
		{"account told by a message", "23514 channel_facts_source_channel_check", told("account:bank:a1")},
		{"transfer told by a message", "23514 channel_facts_source_channel_check", told("transfer:cobo:t1")},
		{"screening told by a message", "23514 channel_facts_source_channel_check", told("screening:kyt:s1")},
		{"reversal told by a message", "23514 channel_facts_source_channel_check", told("reversal:bank:r1")},
		{"anything else told by a message", "23514 channel_facts_source_channel_check", told("notice:cobo:n1")},
		{"number without a channel", "23514 channel_fact_source", "UPDATE channel_facts SET source_reference='e9' WHERE subject='payout:cobo:p0'"},
		{"cost without an amount", "23514 channel_fact_cost", "UPDATE channel_facts SET cost_amount=NULL WHERE subject='payout:cobo:p1'"},
		{"cost without an asset", "23514 channel_fact_cost", "UPDATE channel_facts SET cost_asset=NULL WHERE subject='payout:cobo:p1'"},
		{"cost time without a cost", "23514 channel_fact_cost", "UPDATE channel_facts SET cost_at=now() WHERE subject='payout:cobo:p2'"},
		{"cost conflict without its number", "23514 channel_facts_cost_conflicts_check", "UPDATE channel_facts SET cost_conflicts='{a,b,NULL}' WHERE subject='payout:cobo:p1'"},
		{"paid amount taken back", "LP013 taken back", "UPDATE channel_facts SET progress=599 WHERE subject='payout:cobo:p1'"},
		{"registration forgotten", "LP013 taken back", "UPDATE channel_facts SET registered=false WHERE subject='payout:cobo:p1'"},
		{"final outcome changed", "LP013 taken back", "UPDATE channel_facts SET outcome='FAILED_UNPAID' WHERE subject='payout:cobo:p2'"},
		{"final amount changed", "LP013 taken back", "UPDATE channel_facts SET progress=1001 WHERE subject='payout:cobo:p2'"},
		{"cost conflict forgotten", "LP013 taken back", "UPDATE channel_facts SET cost_conflicts='{a}' WHERE subject='payout:cobo:p1'"},
		{"cost conflict rewritten", "LP013 taken back", "UPDATE channel_facts SET cost_conflicts='{b,a,c}' WHERE subject='payout:cobo:p1'"},
		{"fact about something else", "LP003", "UPDATE channel_facts SET subject='payout:cobo:p9' WHERE subject='payout:cobo:p0'"},
		{"fact erased", "LP003", "DELETE FROM channel_facts WHERE subject='payout:cobo:p0'"},
		{"question asked twice", "23505 channel_lookup_open", lookup + "'PAYOUT','p1',true,1,now())"},
		{"question about nothing", "23514 channel_lookups_reference_check", lookup + "'PAYOUT','',true,1,now())"},
		{"question of an unknown kind", "23514 channel_lookups_kind_check", lookup + "'UNREADABLE','p9',true,1,now())"},
		{"question that somebody else is asking", "LP013 somebody else", lookupClaim("p2", "{600}")},
		{"question asked without counting it", "LP013 every question is an attempt", "UPDATE channel_lookups SET claimed_by='w2',claimed_until={600},claimed_triggers=triggers WHERE reference='p1'"},
		{"question taken over without counting it", "LP013 every question is an attempt", "UPDATE channel_lookups SET claimed_by='w2' WHERE reference='app1:1'"},
		{"question that skips an attempt", "LP013 somebody else", "UPDATE channel_lookups SET claimed_by='w1',claimed_until={600},claimed_triggers=triggers,attempts=attempts+2 WHERE reference='p1'"},
		{"question that misses a message", "LP013 somebody else", "UPDATE channel_lookups SET claimed_by='w1',claimed_until={600},claimed_triggers=0,attempts=attempts+1 WHERE reference='p3'"},
		{"message forgotten during a question", "LP013 every question is an attempt", "UPDATE channel_lookups SET triggers=triggers+1 WHERE reference='p2';UPDATE channel_lookups SET claimed_triggers=triggers WHERE reference='p2'"},
		{"question ended over a message", "23514 channel_lookup_end", "UPDATE channel_lookups SET triggers=triggers+1 WHERE reference='p2';" + lookupEnd("p2", "FINAL")},
		{"question answered by nobody", "LP013 nobody has asked", "UPDATE channel_lookups SET claimed_triggers=triggers,result='FINAL',ended_at=now() WHERE reference='p1'"},
		{"message counted that never came", "23514 channel_lookup_heard", "UPDATE channel_lookups SET claimed_triggers=triggers+1 WHERE reference='p1'"},
		{"question asked at no time", "23514 channel_lookup_asked", strings.Replace(lookup, "due_at)", "due_at,attempts)", 1) + "'PAYOUT','p9',true,1,now(),1)"},
		{"question ended while it is asked", "23514 channel_lookup_end", "UPDATE channel_lookups SET result='FINAL',ended_at=now() WHERE reference='p2'"},
		{"question ended without a result", "23514 channel_lookup_end", "UPDATE channel_lookups SET claimed_by=NULL,claimed_until=NULL,ended_at=now() WHERE reference='p2'"},
		{"question with a text as its result", "23514 channel_lookups_result_check", lookupEnd("p2", "account 1 is closed")},
		{"question kept without an end", "23514 channel_lookup_claim", "UPDATE channel_lookups SET claimed_until=NULL WHERE reference='p2'"},
		{"messages forgotten", "LP013 taken back", "UPDATE channel_lookups SET triggers=0 WHERE reference='p3'"},
		{"record forgotten", "LP013 taken back", "UPDATE channel_lookups SET recorded=false WHERE reference='p1'"},
		{"answers counted twice", "LP013 taken back", "UPDATE channel_lookups SET misses=misses+2 WHERE reference='p3'"},
		{"question opened again", "LP013 taken back", "UPDATE channel_lookups SET result=NULL,ended_at=NULL WHERE result='FINAL'"},
		{"question about something else", "LP003", "UPDATE channel_lookups SET reference='p9' WHERE reference='p1'"},
		{"question erased", "LP003", "DELETE FROM channel_lookups"},
		{"question about an unnamed transfer", "23514 channel_lookup_movement", lookup + "'TRANSFER','t9',false,1,now())"},
		{"question about an unnamed reversal", "23514 channel_lookup_movement", lookup + "'REVERSAL','t9',false,1,now())"},
		{"question about half a transfer", "23514 channel_lookup_movement", lookupOf("TRANSFER", "t9", "NULL")},
		{"question about a review with a transfer", "23514 channel_lookup_movement", lookupOf("DECISION", "app1:9", "0")},
		{"question about a line before the first", "23514 channel_lookups_line_index_check", lookupOf("REVERSAL", "t9", "-1")},
		{"question about another line", "LP003", "UPDATE channel_lookups SET line_index=1 WHERE reference='t1' AND ended_at IS NULL"},
		{"question about a screening alone", "23514 channel_lookups_kind_check", lookup + "'SCREENING','t9',false,1,now())"},
		{"record never found", "23514 channel_lookup_patience", lookupEnd("p2", "NOT_FOUND")},
		{"record given up", "23514 channel_lookup_patience", lookupEnd("p2", "EXHAUSTED")},
		{"record answered for another", "23514 channel_lookup_patience", lookupEnd("p2", "MISMATCH")},
		{"seal replaced", "LP003", "UPDATE channel_fact_seals SET seal_hmac=#evil#"},
		{"seal erased", "LP003", "DELETE FROM channel_fact_seals"},
		{"seal of another subject", "LP003", "UPDATE channel_fact_seals SET subject='payout:cobo:p0' WHERE subject='payout:cobo:p1'"},
		{"seal stored twice", "23505 channel_fact_seals_pkey", "INSERT INTO channel_fact_seals(entity_id,subject,name,seal_hmac,seal_hmac_key_version) VALUES('issuer','payout:cobo:p1','target',#other#,2)"},
		{"seal of nothing", "23503", "INSERT INTO channel_fact_seals(entity_id,subject,name,seal_hmac,seal_hmac_key_version) VALUES('issuer','payout:cobo:p9','target',#target#,1)"},
		{"repeat filed as a conflict", "LP014 repeat", webhookConflict + "'e1',#e1#,~e1~,1)"},
		{"repeat under another digest key", "LP014 repeat", strings.Replace(webhookConflict, "'cobo',1,", "'cobo',2,", 1) + "'e1',#e1-newkey#,~e1~,1)"},
		{"conflict filed twice", "23505 channel_conflict_once", webhookConflict + "'e1',#e1-other#,~other~,1)"},
		{"conflict of nothing", "23503", webhookConflict + "'e9',#e9#,~e9~,1)"},
		{"conflict erased", "LP003", "DELETE FROM channel_webhook_conflicts"},
	})
	d.rekey(t, "wallet_virtual_accounts", "wallet_beneficiaries", "channel_webhook_events", "channel_fact_seals")
	t.Run("malformed", func(t *testing.T) { d.malformed(t, "", tables...) })
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, "00040_wallet_channels", tables...) })
	d.run(t, "UPDATE channel_webhook_events SET state='PROCESSED',attempts=2,disposition='TRIGGERED',unverified=false,processed_at=now() WHERE delivery_event_id='e1'",
		"UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE beneficiary_id='b3'")
}

func TestWalletChannelRaces(t *testing.T) {
	d := openTables(t, "00040_wallet_channels")
	d.users(t)
	d.run(t, walletAccountRows)
	// One delivery stored by two receivers, and one address given out twice.
	first := webhookEvent + "'e1','issuer','PAYOUT',#e1#,~e1~,1,'{}')"
	d.onlyOne(t, first, first+" ON CONFLICT DO NOTHING", "")
	d.onlyOne(t, cryptoAddress+"'w1','ERC20','"+ethAddress+"','cobo','x1')", cryptoAddress+"'w2','ERC20','"+strings.ToLower(ethAddress)+"','cobo','x2')", "23505 wallet_address_once")
	done := "UPDATE channel_webhook_events SET state='PROCESSED',disposition='TRIGGERED',unverified=false,processed_at=now() WHERE delivery_event_id='e1'"
	d.onlyOne(t, done, done, "LP013")
	// Two reviewers verify one target.
	d.run(t, beneficiary+"'b1','w1','c1',#i1#,'USD','USD_ABA',~t1~,1,#t1#,'****6789')")
	verify := "UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='REVIEWER' WHERE beneficiary_id='b1'"
	d.onlyOne(t, strings.Replace(verify, "REVIEWER", "first", 1), strings.Replace(verify, "REVIEWER", "second", 1), "LP013")
	expect(t, d.b, "(SELECT count(*)=1 FROM channel_webhook_events) AND (SELECT count(*)=1 FROM wallet_crypto_addresses) AND (SELECT verified_by='first' FROM wallet_beneficiaries)")
}
