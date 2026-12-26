//go:build integration

package integration

import (
	"fmt"
	"strings"
	"testing"
)

const (
	kycDraft      = "INSERT INTO kyc_drafts(entity_id,application_id,uid,applicant_type,payload_cipher,payload_key_version,schema_version) VALUES('issuer',"
	kycSubmit     = "INSERT INTO kyc_applications(entity_id,application_id,version,uid,applicant_type,client_submission_id,content_hmac_key_version,content_hmac,draft_revision,payload_cipher,payload_key_version,owner_count,attachment_count,schema_version) VALUES('issuer',"
	kycOwner      = "INSERT INTO kyc_beneficial_owners(entity_id,application_id,version,owner_id,details_cipher,details_key_version,principal,ownership_percent,controls) VALUES('issuer',"
	kycAttachment = "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,owner_id,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version) VALUES('issuer',"
	kycBind       = "INSERT INTO kyc_application_attachments(entity_id,application_id,version,uid,attachment_id) VALUES('issuer',"
	kycReview     = "INSERT INTO kyc_review_events(entity_id,application_id,version,actor,source,from_status,to_status,customer_reason,revision,reason_code,request_id,reference) VALUES('issuer',"
	kycStep       = "INSERT INTO wallet_provisioning_steps(entity_id,application_id,version,step,request_id) VALUES('issuer',"
	kycClean      = "UPDATE kyc_attachments SET scan_status='CLEAN',scan_report='clamav 1.4.3/27500',scanned_at='2001-01-01' WHERE attachment_id="
)

// kycFirst is the event that comes with every submission.
func kycFirst(app string, version int, uid string) string {
	return fmt.Sprintf(";%s'%s',%d,'%s','CUSTOMER','UNSUBMITTED','PENDING_INTERNAL','',1,'',NULL,NULL)", kycReview, app, version, uid)
}

// kycListed adds what an approval has to say, and what else it writes.
func kycListed(insert, to string) (string, string) {
	if to != "APPROVED_INTERNAL" {
		return insert, ""
	}
	return strings.Replace(insert, "reference)", "reference,checklist_version,checklist_items)", 1), ",1,'documentValid,nameMatches'"
}

// kycMove changes the status together with its event. A person has a reason.
func kycMove(app string, version int, source, from, to string) string {
	row := fmt.Sprintf(" WHERE application_id='%s' AND version=%d", app, version)
	basis := "'',NULL,NULL"
	if source == "OPERATOR" {
		basis = "'TEST',application_id||':'||version||':'||revision,'case-1'"
	}
	reason := ""
	if strings.HasPrefix(to, "REJECTED") {
		reason = "The document is unreadable."
	}
	answer := ""
	if source == "KYC_VENDOR" {
		answer = "DO $a$ BEGIN IF to_regclass('channel_facts') IS NOT NULL THEN " + kycAnswer(app, version, "QUERY", strings.TrimSuffix(to, "_KYC_VENDOR")) + "; END IF; END $a$;"
	}
	review := kycReview
	if kind := map[string]string{"SUSPENDED>ACTIVE": "RESUME", "REJECTED_KYC_VENDOR>REJECTED_KYC_VENDOR": "RELEASE"}[from+">"+to]; kind != "" {
		answer, basis = kycPair(app, version, kind)+";"+kycAgree(app, version, kind)+";", basis+",'"+kind+":'||application_id||':'||version||':'||revision-1"
		review = strings.Replace(kycReview, "reference)", "reference,paired_review)", 1)
	}
	review, listed := kycListed(review, to)
	basis += listed
	return answer + "UPDATE kyc_applications SET revision=revision+1,status='" + to + "'" + row + ";" + strings.Replace(review, "VALUES('issuer',", "SELECT 'issuer',", 1) +
		fmt.Sprintf("application_id,version,'ops-1','%s','%s','%s','%s',revision,%s FROM kyc_applications", source, from, to, reason, basis) + row
}

// kycPair is what the first of two people does, about the version as it is now.
func kycPair(app string, version int, kind string) string {
	return fmt.Sprintf("INSERT INTO kyc_paired_reviews(entity_id,review_id,application_id,version,kind,revision,proposed_by,reason_code,reference,reason_cipher,reason_key_version)"+
		" SELECT entity_id,'%[3]s:'||application_id||':'||version||':'||revision,application_id,version,'%[3]s',revision,'ops-2','TEST','case-1',~why~,1 FROM kyc_applications WHERE application_id='%[1]s' AND version=%[2]d", app, version, kind)
}

// kycWeek lets the week pass that a second person has.
const kycWeek = "SET LOCAL session_replication_role=replica;UPDATE kyc_paired_reviews SET created_at=clock_timestamp()-interval '168 hours' WHERE status='PENDING';SET LOCAL session_replication_role=origin"

// kycAgree is what the second one adds, with the number of the event that follows.
func kycAgree(app string, version int, kind string) string {
	return fmt.Sprintf("UPDATE kyc_paired_reviews SET status='APPROVED',decided_by='ops-1',decision_request=application_id||':'||version||':'||revision+1,decision_code='TEST',decision_reference='case-1',"+
		"decision_cipher=~yes~,decision_key_version=1,decided_at='2001-01-01' WHERE application_id='%s' AND version=%d AND kind='%s' AND status='PENDING'", app, version, kind)
}

// kycAnswer is what the provider of the request has said at last.
func kycAnswer(app string, version int, channel, outcome string) string {
	return fmt.Sprintf("INSERT INTO channel_facts(entity_id,subject) SELECT entity_id,'kyc:'||provider||':%s:%d' FROM wallet_provisioning_steps WHERE application_id='%[1]s' AND version=%[2]d AND step='KYC_SUBMIT'"+
		";UPDATE channel_facts SET stage='FINAL',outcome='%[3]s',source_channel='%[4]s' WHERE stage='NONE'", app, version, outcome, channel)
}

func kycRefuse(app string, version int) string {
	return kycMove(app, version, "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL")
}

// kycSent claims a step and ends it with the number of the provider.
func kycSent(app string, version int, step string) string {
	row := fmt.Sprintf(" WHERE application_id='%s' AND version=%d AND step='%s'", app, version, step)
	return "UPDATE wallet_provisioning_steps SET status='SENDING',attempts=attempts+1,level=(SELECT 'L1' WHERE step LIKE 'KYC%'),provider='sim',environment='sandbox',lease_owner='w1',lease_until={600}" + row +
		";UPDATE wallet_provisioning_steps SET status='DONE',lease_owner=NULL,lease_until=NULL,external_reference='ref-'||application_id||version,due_at=NULL" + row
}

// kycPath leads a submitted version to this status, one transaction for each move.
func kycPath(app string, version int, to string) (out []string) {
	step := func(name string) string {
		return fmt.Sprintf(";%s'%s',%d,'%s','%[2]s:%[3]d:%[4]s')", kycStep, app, version, name)
	}
	for _, k := range []struct{ source, from, to, more string }{
		{"OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", step("KYC_SUBMIT")},
		{"SYSTEM", "APPROVED_INTERNAL", "PENDING_KYC_VENDOR", ";" + kycSent(app, version, "KYC_SUBMIT")},
		{"KYC_VENDOR", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR", ""},
		{"SYSTEM", "APPROVED_KYC_VENDOR", "PENDING_VA_PROVIDER", step("VA_OPEN")},
		{"VA_PROVIDER", "PENDING_VA_PROVIDER", "VA_OPENED", ""},
		{"SYSTEM", "VA_OPENED", "ALLOCATING_ADDRESSES", ""},
		{"SYSTEM", "ALLOCATING_ADDRESSES", "ACTIVE", ""},
	} {
		out = append(out, kycMove(app, version, k.source, k.from, k.to)+k.more)
		if k.to == to {
			return out
		}
	}
	panic("no such status " + to)
}

// kycApplies gives another customer a submitted version.
func kycApplies(app, uid string) []string {
	return []string{strings.ReplaceAll(walletAuthUser, "UID", uid), verifiedUser(uid, uid),
		kycAttachment + "@" + uid + "doc@,'" + uid + "','passport',NULL,'image/png',1,#" + uid + "#,'kyc/" + uid + "',~" + uid + "~,1)", kycClean + "@" + uid + "doc@",
		kycDraft + "'" + app + "','" + uid + "','INDIVIDUAL',~" + uid + "~,1,3)",
		kycSubmit + "'" + app + "',1,'" + uid + "','INDIVIDUAL','sub1',1,#" + uid + "#,1,~" + uid + "~,1,0,1,3);" + kycBind + "'" + app + "',1,'" + uid + "',@" + uid + "doc@)" + kycFirst(app, 1, uid)}
}

// u1 is an individual in review and u2 a business whose first version was
// refused. Both keep their documents. u3 has only a draft.
func (d *walletTables) applicants(t *testing.T) {
	t.Helper()
	d.users(t)
	document := func(id, uid, slot, owner string) {
		d.run(t, kycAttachment+"@"+id+"@,'"+uid+"','"+slot+"',"+owner+",'image/png',5242880,#"+id+"#,'kyc/"+id+"',~"+id+"~,1)")
		if !strings.HasPrefix(id, "raw") {
			d.run(t, kycClean+"@"+id+"@")
		}
	}
	document("a1", "u1", "passport", "NULL")
	document("a2", "u1", "addressProof", "NULL")
	document("a3", "u1", "recoveryIdentity", "NULL")
	document("raw1", "u1", "selfieWithNote", "NULL")
	document("b1", "u2", "incorporation", "NULL")
	document("b2", "u2", "ownerId", "@o1@")
	d.run(t,
		"UPDATE kyc_attachments SET detached_at='2001-01-01',deleted_at='2001-01-01' WHERE attachment_id=@a2@",
		kycDraft+"'app1','u1','INDIVIDUAL',~d1~,1,3)", kycDraft+"'app2','u2','BUSINESS',~d2~,1,3)",
		"UPDATE kyc_drafts SET revision=2,payload_cipher=~d1b~ WHERE application_id='app1'",
		kycSubmit+"'app1',1,'u1','INDIVIDUAL','sub1',1,#c1#,2,~p1~,1,0,1,3);"+kycBind+"'app1',1,'u1',@a1@)"+kycFirst("app1", 1, "u1"),
		kycSubmit+"'app2',1,'u2','BUSINESS','sub1',1,#c2#,1,~p2~,1,1,2,3);"+kycOwner+"'app2',1,@o1@,~o1~,1,true,25.5,true);"+kycBind+"'app2',1,'u2',@b1@),('issuer','app2',1,'u2',@b2@)"+kycFirst("app2", 1, "u2"),
		kycRefuse("app2", 1),
	)
}

// Somebody opens a document, or a part of the answers.
const (
	kycSeen = "INSERT INTO kyc_attachment_views(entity_id,uid,attachment_id,application_id,version,recovery_id,viewer,purpose,request_id,reference,page) VALUES('issuer',"
	kycRead = "INSERT INTO kyc_field_views(entity_id,application_id,version,owner_id,section,viewer,purpose,request_id,reference) VALUES('issuer',"
)

func TestWalletKYCTables(t *testing.T) {
	d := openTables(t, "00038_wallet_auth")
	d.reversible(t, "00039_wallet_kyc")
	tables := []string{"kyc_drafts", "kyc_applications", "kyc_beneficial_owners", "kyc_attachments", "kyc_application_attachments", "kyc_paired_reviews", "kyc_review_events",
		"kyc_attachment_views", "kyc_field_views", "wallet_accounts", "wallet_provisioning_steps"}
	d.names = append(d.names, tables...)
	d.applicants(t)
	d.past(t, "INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) SELECT 'issuer','ops-1','v'||n,1,'WALLET_VIEW_PAPER',repeat('0',64) FROM generate_series(1,5) n")
	d.run(t,
		kycSeen+"'u1',@a1@,'app1',1,NULL,'worker-1','KYC_SUBMIT','app1:1',NULL,NULL)",
		kycSeen+"'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v1','CASE-1',1)", "UPDATE kyc_attachment_views SET pages=2,shown_at='2001-01-01' WHERE request_id='v1'",
		kycRead+"'app2',1,@o1@,'OWNER','ops-1','RECHECK','v4','CASE-1')",
		"INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1'),('issuer','w2','u2','party2')",
		"UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w2'",
	)
	// Another customer waits for the bank and for addresses.
	d.run(t, kycApplies("app4", "u4")...)
	d.run(t, kycPath("app4", 1, "PENDING_VA_PROVIDER")...)
	d.run(t, kycAttachment+"@r1@,'u4','recoveryIdentity',NULL,'image/png',1,#r1#,'kyc/r1',~r1~,1)", kycClean+"@r1@",
		"INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','u4','LOST_TOTP',@r1@,1)",
		kycSeen+"'u4',@r1@,NULL,NULL,'r1','ops-1','RECOVERY_REVIEW','v2','CASE-1',1)", kycSeen+"'u4',@u4doc@,'app4',1,'r1','ops-1','RECOVERY_REVIEW','v3','CASE-1',1)")
	const claim = "UPDATE wallet_provisioning_steps SET status='SENDING',attempts=1,level=(SELECT 'L1' WHERE step LIKE 'KYC%'),provider='sim',environment='sandbox',lease_owner='w1',lease_until="
	d.run(t,
		claim+"{600} WHERE step='VA_OPEN'",
		"UPDATE wallet_provisioning_steps SET status='UNKNOWN',error_code='TIMEOUT',lease_owner=NULL,lease_until=NULL WHERE step='VA_OPEN'",
		kycMove("app4", 1, "VA_PROVIDER", "PENDING_VA_PROVIDER", "VA_OPENED"),
		strings.NewReplacer("reference)", "reference,note_cipher,note_key_version)", " FROM", ",~note~,1 FROM").Replace(kycMove("app4", 1, "SYSTEM", "VA_OPENED", "ALLOCATING_ADDRESSES")),
		kycStep+"'app4',1,'ADDRESS:ERC20','q3'),('issuer','app4',1,'ADDRESS:SOL','q4')",
		claim+"clock_timestamp()+interval '500 milliseconds' WHERE step='ADDRESS:ERC20'",
		"SELECT pg_sleep(0.55)",
	)
	// Two people have released a final refusal. Another one waits for the
	// second person.
	for app, uid := range map[string]string{"app5": "u5", "app6": "u6"} {
		d.run(t, kycApplies(app, uid)...)
		d.run(t, kycPath(app, 1, "PENDING_KYC_VENDOR")...)
		d.run(t, strings.Replace(kycMove(app, 1, "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET refusal_final=true,revision", 1))
	}
	d.run(t, strings.Replace(kycMove("app5", 1, "OPERATOR", "REJECTED_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET released_by='ops-1',release_reference='case-1',released_at='2001-01-01',revision", 1),
		kycPair("app6", 1, "RELEASE"))
	expect(t, d.b, "(SELECT bool_and(scanned_at>=created_at) AND bool_and(deleted_at IS NULL OR deleted_at>=scanned_at) FROM kyc_attachments)")
	expect(t, d.b, "(SELECT updated_at>created_at FROM kyc_drafts WHERE application_id='app1') AND (SELECT status_at>submitted_at FROM kyc_applications WHERE application_id='app2')")
	expect(t, d.b, "(SELECT status_at>created_at FROM wallet_accounts WHERE wallet_account_id='w2') AND (SELECT status_at>created_at FROM wallet_provisioning_steps WHERE step='VA_OPEN')")

	again := kycRefuse("app1", 1) + ";" + kycSubmit + "'app1',"
	d.refuse(t, []refusal{
		{"draft saved over a newer one", "LP013 changed by someone else", "UPDATE kyc_drafts SET revision=2,payload_cipher=~old~ WHERE application_id='app1'"},
		{"second draft", "23505 kyc_one_draft", kycDraft + "'app9','u1','INDIVIDUAL',~d~,1,3)"},
		{"draft moved to another user", "LP003", "UPDATE kyc_drafts SET uid='u2',revision=3 WHERE application_id='app1'"},
		{"submission changed", "LP003", "UPDATE kyc_applications SET payload_cipher=~evil~ WHERE application_id='app1'"},
		{"submission number with a slash", "23514 kyc_applications_client_submission_id_check", again + "2,'u1','INDIVIDUAL','sub/2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission of an old draft", "LP013 draft has changed", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,1,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission of another application's draft", "LP013 draft has changed", kycSubmit + "'app2',2,'u2','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission of another type", "LP013 draft has changed", again + "2,'u1','BUSINESS','sub2',1,#c#,2,~p~,1,1,1,3)"},
		{"submission under another schema", "LP013 draft has changed", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,2);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission by a stopped user", "LP013 stopped", "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1 WHERE uid='u1';" + again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission before verification", "LP013 not verified", strings.ReplaceAll(walletAuthUser, "UID", "u3") + ";" + kycDraft + "'app3','u3','INDIVIDUAL',~d~,1,3);" + kycSubmit + "'app3',1,'u3','INDIVIDUAL','sub1',1,#c#,1,~p~,1,0,1,3)"},
		{"submission of another user's draft", "23503", kycRefuse("app1", 1) + ";" + kycSubmit + "'app1',2,'u2','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission skips a version", "LP013 must continue", again + "3,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"second application under way", "23505 kyc_one_in_flight", kycSubmit + "'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission repeated", "23505 kyc_one_submission", again + "2,'u1','INDIVIDUAL','sub1',1,#c#,2,~p~,1,0,1,3)"},
		{"business without owners", "23514 kyc_owners_for_business", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,0,1,3)"},
		{"approval skips the vendor", "LP013 cannot move", "UPDATE kyc_applications SET status='ACTIVE',revision=2 WHERE application_id='app1'"},
		{"late answer to an old version", "LP013 cannot move from REJECTED_INTERNAL", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycOwner + "'app2',2,@o1@,~o1~,1,true,NULL,false);" + kycBind + "'app2',2,'u2',@b1@); UPDATE kyc_applications SET status='APPROVED_INTERNAL',revision=3 WHERE application_id='app2' AND version=1"},
		{"submission starts approved", "LP013 cannot start", strings.Replace(kycSubmit, "schema_version)", "schema_version,status)", 1) + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3,'APPROVED_INTERNAL')"},
		{"submission without its documents", "LP016 incomplete", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,2,3);" + kycBind + "'app1',2,'u1',@a1@)" + kycFirst("app1", 2, "u1")},
		{"submission without any document", "LP016 incomplete", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)" + kycFirst("app1", 2, "u1")},
		{"submission without its owners", "LP016 incomplete", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycBind + "'app2',2,'u2',@b1@)" + kycFirst("app2", 2, "u2")},
		{"document added after submission", "LP016 already closed", kycAttachment + "@a9@,'u1','wealthProof',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1);" + kycClean + "@a9@;" + kycBind + "'app1',1,'u1',@a9@)"},
		{"owner added after submission", "LP016 already closed", kycOwner + "'app2',1,@o2@,~o2~,1,false,30,false)"},
		{"document of another user", "23503 kyc_binding_attachment", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycOwner + "'app2',2,@o1@,~o1~,1,true,NULL,false);" + kycBind + "'app2',2,'u2',@a1@)"},
		{"document into another user's version", "23503 kyc_binding_application", kycBind + "'app1',1,'u2',@b1@)"},
		{"document not scanned", "LP013 cannot be submitted", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@raw1@)"},
		{"document deleted before", "LP013 cannot be submitted", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a2@)"},
		{"recovery document submitted", "LP013 cannot be submitted", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a3@)"},
		{"document of an unlisted owner", "LP014 unlisted owner", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycOwner + "'app2',2,@o2@,~o1~,1,true,NULL,false);" + kycBind + "'app2',2,'u2',@b2@)"},
		{"document of another application's owner", "LP014 unlisted owner", kycAttachment + "@a9@,'u1','ownerId',@o1@,'image/png',1,#a9#,'kyc/a9',~a9~,1);" + kycClean + "@a9@;" + kycBind + "'app1',1,'u1',@a9@)"},
		{"binding removed", "LP003", "DELETE FROM kyc_application_attachments"},
		{"submitted document deleted", "LP013 must be kept", "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a1@"},
		{"recovery document deleted", "LP013 must be kept", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u1','LOST_TOTP',@a3@,1); UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a3@"},
		{"recovery with another user's document", "23503 wallet_recovery_document", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u2','LOST_TOTP',@a3@,1)"},
		{"recovery on an unchecked document", "LP013 is not checked", "UPDATE kyc_attachments SET detached_at=now() WHERE attachment_id=@a3@;" + kycAttachment + "@a9@,'u1','recoveryIdentity',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1),('issuer',@a9@,'u2','recoveryIdentity',NULL,'image/png',1,#a9#,'kyc/b9',~a9~,1);" +
			kycClean + "@a9@ AND uid='u2'; INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u1','LOST_TOTP',@a9@,1);" +
			"UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen',review_request='q1',review_application='app1',review_version=1,review_approvals=1 WHERE recovery_id='r9'; UPDATE wallet_recoveries SET status='APPROVED',decided_by='second',decided_at=now(),reason='seen' WHERE recovery_id='r9'"},
		{"recovery compared with nothing", "23514 wallet_recovery_compared", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u1','LOST_TOTP',@a3@,1); UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen',review_request='q1' WHERE recovery_id='r9'"},
		{"recovery compared with another customer", "23503 wallet_recovery_version", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u1','LOST_TOTP',@a3@,1); UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen',review_request='q1',review_application='app2',review_version=1,review_approvals=1 WHERE recovery_id='r9'"},
		{"deleted document restored", "LP013 was already decided", "UPDATE kyc_attachments SET deleted_at=NULL WHERE attachment_id=@a2@"},
		{"replaced document submitted", "LP013 cannot be submitted", "UPDATE kyc_attachments SET detached_at=now() WHERE attachment_id=@a1@;" + again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"replaced document taken up again", "LP013 was already decided", "UPDATE kyc_attachments SET detached_at=now() WHERE attachment_id=@a2@"},
		{"second passport beside the first", "23505 kyc_one_current_document", kycAttachment + "@a9@,'u1','passport',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1)"},
		{"second document of one owner", "23505 kyc_one_current_document", kycAttachment + "@b9@,'u2','ownerId',@o1@,'image/png',1,#b9#,'kyc/b9',~b9~,1)"},
		{"owner's document without an owner", "23514 kyc_attachment_owner", kycAttachment + "@a9@,'u1','ownerId',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1)"},
		{"applicant's document with an owner", "23514 kyc_attachment_owner", kycAttachment + "@a9@,'u1','wealthProof',@o1@,'image/png',1,#a9#,'kyc/a9',~a9~,1)"},
		{"document numbered like a passport", "23514 kyc_attachments_attachment_id_check", kycAttachment + "'X12345678','u1','wealthProof',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1)"},
		{"owner numbered like a passport", "23514 kyc_beneficial_owners_owner_id_check", kycOwner + "'app2',1,'X12345678',~o2~,1,false,30,false)"},
		{"document deleted while in use", "23514 kyc_attachment_gone", "UPDATE kyc_attachments SET deleted_at=now() WHERE attachment_id=@raw1@"},
		{"object purged while kept", "23514 kyc_attachment_gone", "UPDATE kyc_attachments SET detached_at=now(),purged_at=now() WHERE attachment_id=@raw1@"},
		{"object purged twice", "LP013 was already decided", "UPDATE kyc_attachments SET purged_at=now() WHERE attachment_id=@a2@; UPDATE kyc_attachments SET purged_at=now() WHERE attachment_id=@a2@"},
		{"scan without its engine", "23514 kyc_attachment_scanned", "UPDATE kyc_attachments SET scan_status='REJECTED',scanned_at=now() WHERE attachment_id=@raw1@"},
		{"scan report rewritten", "LP013 was already decided", "UPDATE kyc_attachments SET scan_report='other 1' WHERE attachment_id=@a1@"},
		{"view of a document under another user", "LP013 cannot be opened", kycSeen + "'u2',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1)"},
		{"view of a document before its scan", "LP013 cannot be opened", kycSeen + "'u1',@raw1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1)"},
		{"view of a document that is gone", "LP013 cannot be opened", "UPDATE kyc_attachments SET purged_at=now() WHERE attachment_id=@a2@;" + kycSeen + "'u1',@a2@,'app1',1,NULL,'worker-1','KYC_SUBMIT','v5',NULL,NULL)"},
		{"view of a page that was drawn before", "LP013 cannot be opened", strings.Replace(kycSeen, "page)", "page,pages,shown_at)", 1) + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1,1,now())"},
		{"view of a document of another version", "23503 kyc_view_version", kycSeen + "'u1',@a3@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1)"},
		{"view without its version", "23514 kyc_view_of", kycSeen + "'u1',@a1@,'app1',NULL,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1)"},
		{"view of nothing", "23514 kyc_view_of", kycSeen + "'u1',@a1@,NULL,NULL,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',1)"},
		{"view for a recovery that names none", "23514 kyc_view_of", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','RECOVERY_REVIEW','v5','CASE-1',1)"},
		{"view for another purpose", "23514 kyc_attachment_views_purpose_check", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','REVIEW','v5','CASE-1',1)"},
		{"view for the recovery of somebody else", "LP014 not part of the recovery", kycSeen + "'u2',@b1@,'app2',1,'r1','ops-1','RECOVERY_REVIEW','v5','CASE-1',1)"},
		{"view for a recovery without its version", "LP014 not part of the recovery", kycSeen + "'u4',@u4doc@,NULL,NULL,'r1','ops-1','RECOVERY_REVIEW','v5','CASE-1',1)"},
		{"view for a recovery that is over", "LP014 not part of the recovery", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='ops-1',decided_at=now(),reason='no';" + kycSeen + "'u4',@r1@,NULL,NULL,'r1','ops-1','RECOVERY_REVIEW','v5','CASE-1',1)"},
		{"view without a case", "23514 kyc_view_person", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5',NULL,1)"},
		{"view without a page", "23514 kyc_view_person", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',NULL)"},
		{"view by a worker with a case", "23514 kyc_view_person", kycSeen + "'u1',@a1@,'app1',1,NULL,'worker-1','KYC_SUBMIT','v5','CASE-1',1)"},
		{"view without a command", "23503 kyc_view_command", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v9','CASE-1',1)"},
		{"two views by one command", "23505 kyc_view_once", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v1','CASE-1',2)"},
		{"view of a page beyond the last", "23514 kyc_view_shown", kycSeen + "'u1',@a1@,'app1',1,NULL,'ops-1','INITIAL_REVIEW','v5','CASE-1',3); UPDATE kyc_attachment_views SET pages=2,shown_at=now() WHERE request_id='v5'"},
		{"page drawn without a count", "23514 kyc_view_shown", "UPDATE kyc_attachment_views SET shown_at=now() WHERE request_id='v2'"},
		{"page drawn twice", "LP013 was already decided", "UPDATE kyc_attachment_views SET pages=1 WHERE request_id='v1'"},
		{"view moved to another page", "LP003", "UPDATE kyc_attachment_views SET page=2 WHERE request_id='v1'"},
		{"answers of an unknown version", "23503", kycRead + "'app1',9,NULL,'NAME','ops-1','INITIAL_REVIEW','v5','CASE-1')"},
		{"answers of another owner", "23503 kyc_field_view_owner", kycRead + "'app1',1,@o1@,'OWNER','ops-1','INITIAL_REVIEW','v5','CASE-1')"},
		{"answers without a command", "23503 kyc_field_view_command", kycRead + "'app1',1,NULL,'NAME','ops-1','INITIAL_REVIEW','v9','CASE-1')"},
		{"answers twice by one command", "23505 kyc_field_view_once", kycRead + "'app1',1,NULL,'NAME','ops-1','INITIAL_REVIEW','v4','CASE-1')"},
		{"answers for a recovery", "23514 kyc_field_views_purpose_check", kycRead + "'app1',1,NULL,'NAME','ops-1','RECOVERY_REVIEW','v5','CASE-1')"},
		{"look at the answers erased", "LP003", "DELETE FROM kyc_field_views"},
		{"look at the answers changed", "LP003", "UPDATE kyc_field_views SET section='NAME'"},
		{"approval that nobody looked for", "23514 kyc_review_viewed", strings.Replace(kycMove("app1", 1, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL"), "'TEST'", "'ATTACHMENTS_NOT_VIEWED'", 1)},
		{"document replaced", "LP003", "UPDATE kyc_attachments SET content_sha256=#other# WHERE attachment_id=@raw1@"},
		{"document cleared twice", "LP013 cannot move", "UPDATE kyc_attachments SET scan_status='REJECTED' WHERE attachment_id=@a1@"},
		{"document arrives clean", "LP013 cannot start", strings.Replace(kycAttachment, "key_version)", "key_version,scan_status,scan_report,scanned_at)", 1) + "@a9@,'u1','wealthProof',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1,'CLEAN','x',now())"},
		{"document clean without a scan", "23514 kyc_attachment_scanned", "UPDATE kyc_attachments SET scan_status='CLEAN' WHERE attachment_id=@raw1@"},
		{"document too large", "23514 kyc_attachments_size_bytes_check", kycAttachment + "@a9@,'u1','wealthProof',NULL,'image/png',5242881,#a9#,'kyc/a9',~a9~,1)"},
		{"document of another kind", "23514 kyc_attachments_media_type_check", kycAttachment + "@a9@,'u1','wealthProof',NULL,'image/svg+xml',1,#a9#,'kyc/a9',~a9~,1)"},
		{"document outside its folder", "23514 kyc_attachments_object_key_check", kycAttachment + "@a9@,'u1','wealthProof',NULL,'image/png',1,#a9#,'kyc/../a9',~a9~,1)"},
		{"object shared by documents", "23505 kyc_one_object", kycAttachment + "@a9@,'u1','wealthProof',NULL,'image/png',1,#a9#,'kyc/a1',~a9~,1)"},
		{"owner changed", "LP003", "UPDATE kyc_beneficial_owners SET controls=false"},
		{"owner below the threshold", "23514 kyc_beneficial_owners_ownership_percent_check", kycOwner + "'app2',1,@o2@,~o2~,1,false,24.99,false)"},
		{"owner share too precise", "23514 kyc_beneficial_owners_ownership_percent_check", kycOwner + "'app2',1,@o2@,~o2~,1,false,25.001,false)"},
		{"owner without a reason", "23514 kyc_owner_reason", kycOwner + "'app2',1,@o2@,~o2~,1,false,NULL,false)"},
		{"rejection without a reason", "23514 kyc_rejection_reason", strings.Replace(kycRefuse("app1", 1), "The document is unreadable.", " ", 1)},
		{"note without its key", "23514 kyc_note_key", strings.Replace(kycReview, "reference)", "reference,note_cipher)", 1) + "'app1',1,'ops-1','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','x',2,'TEST','r1','case-1',~n~)"},
		{"approval without a list", "23514 kyc_review_checklist", kycReview + "'app1',1,'ops-1','OPERATOR','PENDING_INTERNAL','APPROVED_INTERNAL','',2,'','r1','case-1')"},
		{"approval of nothing", "23514 kyc_review_checklist", strings.Replace(kycReview, "reference)", "reference,checklist_version)", 1) + "'app1',1,'ops-1','OPERATOR','PENDING_INTERNAL','APPROVED_INTERNAL','',2,'','r1','case-1',1)"},
		{"refusal with a list", "23514 kyc_review_checklist", strings.Replace(kycReview, "reference)", "reference,checklist_version,checklist_items)", 1) + "'app1',1,'ops-1','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','x',2,'TEST','r1','case-1',1,'a')"},
		{"approval by an odd list", "23514 kyc_review_events_checklist_items_check", strings.Replace(kycMove("app1", 1, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL"), "nameMatches'", "Name matches'", 1)},
		{"approval by list 0", "23514 kyc_review_events_checklist_version_check", strings.Replace(kycMove("app1", 1, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL"), ",1,'documentValid", ",0,'documentValid", 1)},
		{"review erased", "LP003", "DELETE FROM kyc_review_events"},
		{"view erased", "LP003", "DELETE FROM kyc_attachment_views"},
		{"second account", "23505 wallet_one_account", "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w9','u1','party1')"},
		{"account named unmatched", "23514 wallet_account_reserved", strings.ReplaceAll(walletAuthUser, "UID", "u3") + "; INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','unmatched','u3','party1')"},
		{"account opens active", "LP013 cannot start", strings.ReplaceAll(walletAuthUser, "UID", "u3") + "; INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id,status) VALUES('issuer','w9','u3','party1','ACTIVE')"},
		{"account moved", "LP003", "UPDATE wallet_accounts SET legal_party_id='other' WHERE wallet_account_id='w1'"},
		{"account returns to opening", "LP013 cannot move", "UPDATE wallet_accounts SET status='PROVISIONING' WHERE wallet_account_id='w2'"},
		{"unknown step sent again", "LP013 cannot move from UNKNOWN to PENDING", "UPDATE wallet_provisioning_steps SET status='PENDING' WHERE step='VA_OPEN'"},
		{"unknown step claimed", "LP013", "UPDATE wallet_provisioning_steps SET status='SENDING',attempts=2,lease_owner='w2',lease_until={600} WHERE step='VA_OPEN'"},
		{"expired step passed on", "LP013 another worker", "UPDATE wallet_provisioning_steps SET attempts=2,lease_owner='w2',lease_until={600} WHERE step='ADDRESS:ERC20'"},
		{"step with a new number", "LP003", "UPDATE wallet_provisioning_steps SET request_id='q9' WHERE step='VA_OPEN'"},
		{"two steps with one number", "23505 wallet_step_request", kycStep + "'app4',1,'ADDRESS:TRC20','q3')"},
		{"step done without a result", "23514 wallet_step_result", "UPDATE wallet_provisioning_steps SET status='DONE',due_at=NULL WHERE step='VA_OPEN'"},
		{"step done and still due", "23514 wallet_step_due", "UPDATE wallet_provisioning_steps SET status='DONE',external_reference='x9' WHERE step='VA_OPEN'"},
		{"step result replaced", "LP013 was already decided", "UPDATE wallet_provisioning_steps SET external_reference='case2' WHERE step='KYC_SUBMIT'"},
		{"step claimed without a lease", "23514 wallet_step_lease", "UPDATE wallet_provisioning_steps SET status='FAILED',error_code='REFUSED' WHERE step='ADDRESS:ERC20'"},
		{"step without an address chain", "23514 wallet_provisioning_steps_step_check", kycStep + "'app1',1,'ADDRESS:BTC','q9')"},
	})
	d.rekey(t, "kyc_drafts", "kyc_applications", "kyc_beneficial_owners", "kyc_attachments", "kyc_paired_reviews", "kyc_review_events")
	t.Run("malformed", func(t *testing.T) { d.malformed(t, "draft_revision", tables...) })
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, "00039_wallet_kyc", tables...) })

	// The permitted path, up to a second version and a retried step.
	d.run(t,
		// A refusal is final knowledge, also for an address.
		"UPDATE wallet_provisioning_steps SET status='FAILED',error_code='REFUSED',lease_owner=NULL,lease_until=NULL WHERE step='ADDRESS:ERC20'",
		"UPDATE wallet_provisioning_steps SET status='PENDING',error_code='' WHERE step='ADDRESS:ERC20'",
		kycSent("app4", 1, "ADDRESS:ERC20"),
		"UPDATE kyc_drafts SET revision=2 WHERE application_id='app2'",
		kycSubmit+"'app2',2,'u2','BUSINESS','sub2',1,#c#,2,~p~,1,2,2,3);"+kycOwner+"'app2',2,@o1@,~o1~,1,true,NULL,false),('issuer','app2',2,@o3@,~o3~,1,false,NULL,true);"+kycBind+"'app2',2,'u2',@b1@),('issuer','app2',2,'u2',@b2@)"+kycFirst("app2", 2, "u2"),
		// Its owners do not count for another application, nor a document in use for
		// another document.
		again+"2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);"+kycBind+"'app1',2,'u1',@a1@)"+kycFirst("app1", 2, "u1"),
		// Another customer may choose the same number. The next passport replaces the
		// one that the submitted version keeps.
		kycAttachment+"@a1@,'u2','passport',NULL,'image/png',1,#a1#,'kyc/other',~a1~,1)",
		"UPDATE kyc_attachments SET detached_at=now() WHERE uid='u1' AND attachment_id=@a1@;"+kycAttachment+"@a9@,'u1','passport',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1)",
		"UPDATE kyc_attachments SET purged_at=now() WHERE attachment_id=@a2@",
		"UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE uid='u2' AND attachment_id=@a1@",
		"INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r9','u1','LOST_TOTP',@a3@,1); UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@raw1@",
	)
	d.run(t, kycPath("app2", 2, "ACTIVE")...)
	d.run(t, kycMove("app2", 2, "OPERATOR", "ACTIVE", "SUSPENDED"), kycMove("app2", 2, "OPERATOR", "SUSPENDED", "ACTIVE"),
		kycMove("app4", 1, "SYSTEM", "ALLOCATING_ADDRESSES", "PROVISIONING_REVIEW"))
}

func TestWalletKYCRaces(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	d.applicants(t)
	// Deleting a document and submitting it meet on the document.
	d.run(t, kycRefuse("app1", 1), kycAttachment+"@a4@,'u1','wealthProof',NULL,'image/png',1,#a4#,'kyc/a4',~a4~,1)", kycClean+"@a4@")
	submit := kycSubmit + "'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a4@)" + kycFirst("app1", 2, "u1")
	d.onlyOne(t, submit, "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a4@", "LP013 must be kept")
	d.run(t, kycAttachment+"@a5@,'u1','chinaIdFront',NULL,'image/png',1,#a5#,'kyc/a5',~a5~,1)", kycClean+"@a5@", kycRefuse("app1", 2))
	d.onlyOne(t, "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a5@", strings.NewReplacer("'app1',2,", "'app1',3,", "sub2", "sub3", "@a4@", "@a5@").Replace(submit), "LP013 cannot be submitted")
	// Two submissions of one draft: one version wins.
	third := strings.NewReplacer("'app1',2,", "'app1',3,", "sub2", "sub3").Replace(submit)
	d.onlyOne(t, third, strings.Replace(third, "sub3", "sub4", 1), "LP013 must continue")
	d.onlyOne(t, "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1 WHERE uid='u2'", kycSubmit+"'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);"+kycOwner+"'app2',2,@o1@,~o1~,1,true,NULL,false);"+kycBind+"'app2',2,'u2',@b1@)"+kycFirst("app2", 2, "u2"), "LP013 stopped")
	save := "UPDATE kyc_drafts SET revision=3 WHERE application_id='app1'"
	d.onlyOne(t, save, save+" AND revision=2", "")
	step := "UPDATE wallet_provisioning_steps SET status='SENDING',attempts=1,level=(SELECT 'L1' WHERE step LIKE 'KYC%'),provider='sim',environment='sandbox',lease_owner='W',lease_until={600} WHERE step='KYC_SUBMIT'"
	d.run(t, kycPath("app1", 3, "APPROVED_INTERNAL")...)
	d.run(t, kycMove("app1", 3, "SYSTEM", "APPROVED_INTERNAL", "PENDING_KYC_VENDOR"))
	d.onlyOne(t, strings.Replace(step, "'W'", "'w1'", 1), strings.Replace(step, "'W'", "'w2'", 1), "LP013 another worker")
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_applications WHERE uid='u1' AND version=3) AND (SELECT lease_owner='w1' FROM wallet_provisioning_steps)")
}
