//go:build integration

package integration

import (
	"strings"
	"testing"
)

const (
	kycDraft      = "INSERT INTO kyc_drafts(entity_id,application_id,uid,applicant_type,payload_cipher,payload_key_version,schema_version) VALUES('issuer',"
	kycSubmit     = "INSERT INTO kyc_applications(entity_id,application_id,version,uid,applicant_type,client_submission_id,content_hmac_key_version,content_hmac,draft_revision,payload_cipher,payload_key_version,owner_count,attachment_count,schema_version) VALUES('issuer',"
	kycOwner      = "INSERT INTO kyc_beneficial_owners(entity_id,application_id,version,owner_id,details_cipher,details_key_version,principal,ownership_percent,controls) VALUES('issuer',"
	kycAttachment = "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,owner_id,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version) VALUES('issuer',"
	kycBind       = "INSERT INTO kyc_application_attachments(entity_id,application_id,version,uid,attachment_id) VALUES('issuer',"
	kycReview     = "INSERT INTO kyc_review_events(entity_id,application_id,version,actor,source,from_status,to_status,customer_reason) VALUES('issuer',"
	kycStep       = "INSERT INTO wallet_provisioning_steps(entity_id,application_id,version,step,request_id) VALUES('issuer',"
	kycClean      = "UPDATE kyc_attachments SET scan_status='CLEAN',scan_report='clamav 1.4.3/27500',scanned_at='2001-01-01' WHERE attachment_id="
)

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
		kycSubmit+"'app1',1,'u1','INDIVIDUAL','sub1',1,#c1#,2,~p1~,1,0,1,3);"+kycBind+"'app1',1,'u1',@a1@)",
		kycSubmit+"'app2',1,'u2','BUSINESS','sub1',1,#c2#,1,~p2~,1,1,2,3);"+kycOwner+"'app2',1,@o1@,~o1~,1,true,25.5,true);"+kycBind+"'app2',1,'u2',@b1@),('issuer','app2',1,'u2',@b2@)",
		"UPDATE kyc_applications SET status='REJECTED_INTERNAL' WHERE application_id='app2';"+kycReview+"'app2',1,'compliance','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','The document is unreadable.')",
	)
}

func TestWalletKYCTables(t *testing.T) {
	d := openTables(t, "00038_wallet_auth")
	d.reversible(t, "00039_wallet_kyc")
	tables := []string{"kyc_drafts", "kyc_applications", "kyc_beneficial_owners", "kyc_attachments", "kyc_application_attachments", "kyc_review_events",
		"kyc_attachment_views", "wallet_accounts", "wallet_provisioning_steps"}
	d.names = append(d.names, tables...)
	d.applicants(t)
	d.run(t,
		strings.Replace(kycReview, "customer_reason)", "customer_reason,note_cipher,note_key_version)", 1)+"'app1',1,'compliance','OPERATOR','PENDING_INTERNAL','PENDING_INTERNAL','',~note~,1)",
		"INSERT INTO kyc_attachment_views(entity_id,uid,attachment_id,viewer,purpose,request_id) VALUES('issuer','u1',@a1@,'compliance','REVIEW','r1')",
		"INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1'),('issuer','w2','u2','party2')",
		"UPDATE wallet_accounts SET status='ACTIVE' WHERE wallet_account_id='w2'",
		kycStep+"'app1',1,'KYC_SUBMIT','q1'),('issuer','app1',1,'VA_OPEN','q2'),('issuer','app1',1,'ADDRESS:ERC20','q3'),('issuer','app1',1,'ADDRESS:SOL','q4')",
		"UPDATE wallet_provisioning_steps SET status='SENDING',attempts=1,lease_owner='w1',lease_until={600} WHERE step IN ('KYC_SUBMIT','VA_OPEN')",
		"UPDATE wallet_provisioning_steps SET status='SENDING',attempts=1,lease_owner='w1',lease_until=clock_timestamp()+interval '500 milliseconds' WHERE step='ADDRESS:ERC20'",
		"UPDATE wallet_provisioning_steps SET status='DONE',lease_owner=NULL,lease_until=NULL,external_reference='case1' WHERE step='KYC_SUBMIT'",
		"UPDATE wallet_provisioning_steps SET status='UNKNOWN',lease_owner=NULL,lease_until=NULL WHERE step='VA_OPEN'",
		"SELECT pg_sleep(0.55)",
	)
	expect(t, d.b, "(SELECT bool_and(scanned_at>=created_at) AND bool_and(deleted_at IS NULL OR deleted_at>=scanned_at) FROM kyc_attachments)")
	expect(t, d.b, "(SELECT updated_at>created_at FROM kyc_drafts WHERE application_id='app1') AND (SELECT status_at>submitted_at FROM kyc_applications WHERE application_id='app2')")
	expect(t, d.b, "(SELECT status_at>created_at FROM wallet_accounts WHERE wallet_account_id='w2') AND (SELECT status_at>created_at FROM wallet_provisioning_steps WHERE step='VA_OPEN')")

	again := "UPDATE kyc_applications SET status='REJECTED_INTERNAL' WHERE application_id='app1';" + kycSubmit + "'app1',"
	d.refuse(t, []refusal{
		{"draft saved over a newer one", "LP013 changed by someone else", "UPDATE kyc_drafts SET revision=2,payload_cipher=~old~ WHERE application_id='app1'"},
		{"second draft", "23505 kyc_one_draft", kycDraft + "'app9','u1','INDIVIDUAL',~d~,1,3)"},
		{"draft moved to another user", "LP003", "UPDATE kyc_drafts SET uid='u2',revision=3 WHERE application_id='app1'"},
		{"submission changed", "LP003", "UPDATE kyc_applications SET payload_cipher=~evil~ WHERE application_id='app1'"},
		{"submission of an old draft", "LP013 draft has changed", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,1,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission of another application's draft", "LP013 draft has changed", kycSubmit + "'app2',2,'u2','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission of another type", "LP013 draft has changed", again + "2,'u1','BUSINESS','sub2',1,#c#,2,~p~,1,1,1,3)"},
		{"submission under another schema", "LP013 draft has changed", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,2);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission by a stopped user", "LP013 stopped", "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1 WHERE uid='u1';" + again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission before verification", "LP013 not verified", strings.ReplaceAll(walletAuthUser, "UID", "u3") + ";" + kycDraft + "'app3','u3','INDIVIDUAL',~d~,1,3);" + kycSubmit + "'app3',1,'u3','INDIVIDUAL','sub1',1,#c#,1,~p~,1,0,1,3)"},
		{"submission of another user's draft", "23503", "UPDATE kyc_applications SET status='REJECTED_INTERNAL' WHERE application_id='app1';" + kycSubmit + "'app1',2,'u2','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission skips a version", "LP013 must continue", again + "3,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"second application under way", "23505 kyc_one_in_flight", kycSubmit + "'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission repeated", "23505 kyc_one_submission", again + "2,'u1','INDIVIDUAL','sub1',1,#c#,2,~p~,1,0,1,3)"},
		{"business without owners", "23514 kyc_owners_for_business", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,0,1,3)"},
		{"approval skips the vendor", "LP013 cannot move", "UPDATE kyc_applications SET status='ACTIVE' WHERE application_id='app1'"},
		{"late answer to an old version", "LP013 cannot move from REJECTED_INTERNAL", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycOwner + "'app2',2,@o1@,~o1~,1,true,NULL,false);" + kycBind + "'app2',2,'u2',@b1@); UPDATE kyc_applications SET status='APPROVED_INTERNAL' WHERE application_id='app2' AND version=1"},
		{"submission starts approved", "LP013 cannot start", strings.Replace(kycSubmit, "schema_version)", "schema_version,status)", 1) + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3,'APPROVED_INTERNAL')"},
		{"submission without its documents", "LP016 incomplete", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,2,3);" + kycBind + "'app1',2,'u1',@a1@)"},
		{"submission without any document", "LP016 incomplete", again + "2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3)"},
		{"submission without its owners", "LP016 incomplete", kycSubmit + "'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);" + kycBind + "'app2',2,'u2',@b1@)"},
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
		{"recovery document deleted", "LP013 must be kept", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','u1','LOST_TOTP',@a3@,1); UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a3@"},
		{"recovery with another user's document", "23503 wallet_recovery_document", "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','u2','LOST_TOTP',@a3@,1)"},
		{"recovery on an unchecked document", "LP013 is not checked", "UPDATE kyc_attachments SET detached_at=now() WHERE attachment_id=@a3@;" + kycAttachment + "@a9@,'u1','recoveryIdentity',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1),('issuer',@a9@,'u2','recoveryIdentity',NULL,'image/png',1,#a9#,'kyc/b9',~a9~,1);" +
			kycClean + "@a9@ AND uid='u2'; INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','u1','LOST_TOTP',@a9@,1);" +
			"UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen'; UPDATE wallet_recoveries SET status='APPROVED',decided_by='second',decided_at=now(),reason='seen'"},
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
		{"view of a document under another user", "23503", "INSERT INTO kyc_attachment_views(entity_id,uid,attachment_id,viewer,purpose,request_id) VALUES('issuer','u2',@a1@,'compliance','REVIEW','r2')"},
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
		{"rejection without a reason", "23514 kyc_rejection_reason", kycReview + "'app1',1,'compliance','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','')"},
		{"note without its key", "23514 kyc_note_key", strings.Replace(kycReview, "customer_reason)", "customer_reason,note_cipher)", 1) + "'app1',1,'compliance','OPERATOR','PENDING_INTERNAL','APPROVED_INTERNAL','',~n~)"},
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
		{"two steps with one number", "23505 wallet_step_request", kycStep + "'app1',1,'ADDRESS:TRC20','q1')"},
		{"step done without a result", "23514 wallet_step_result", "UPDATE wallet_provisioning_steps SET status='DONE' WHERE step='VA_OPEN'"},
		{"step result replaced", "LP013 was already decided", "UPDATE wallet_provisioning_steps SET external_reference='case2' WHERE step='KYC_SUBMIT'"},
		{"step claimed without a lease", "23514 wallet_step_lease", "UPDATE wallet_provisioning_steps SET status='FAILED' WHERE step='ADDRESS:ERC20'"},
		{"step without an address chain", "23514 wallet_provisioning_steps_step_check", kycStep + "'app1',1,'ADDRESS:BTC','q9')"},
	})
	d.rekey(t, "kyc_drafts", "kyc_applications", "kyc_beneficial_owners", "kyc_attachments", "kyc_review_events")
	t.Run("malformed", func(t *testing.T) { d.malformed(t, "draft_revision", tables...) })
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, "00039_wallet_kyc", tables...) })

	// The permitted path, up to a second version and a retried step.
	d.run(t,
		"UPDATE wallet_provisioning_steps SET status='FAILED',error_code='REFUSED' WHERE step='VA_OPEN'",
		"UPDATE wallet_provisioning_steps SET status='PENDING' WHERE step='VA_OPEN'",
		"UPDATE wallet_provisioning_steps SET status='SENDING',attempts=2,lease_owner='w2',lease_until={600} WHERE step='VA_OPEN'",
		"UPDATE wallet_provisioning_steps SET status='DONE',lease_owner=NULL,lease_until=NULL,external_reference='va1' WHERE step='VA_OPEN'",
		"UPDATE kyc_drafts SET revision=2 WHERE application_id='app2'",
		kycSubmit+"'app2',2,'u2','BUSINESS','sub2',1,#c#,2,~p~,1,2,2,3);"+kycOwner+"'app2',2,@o1@,~o1~,1,true,NULL,false),('issuer','app2',2,@o3@,~o3~,1,false,NULL,true);"+kycBind+"'app2',2,'u2',@b1@),('issuer','app2',2,'u2',@b2@)",
		// Its owners do not count for another application, nor a document in use for
		// another document.
		again+"2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);"+kycBind+"'app1',2,'u1',@a1@)",
		// Another customer may choose the same number. The next passport replaces the
		// one that the submitted version keeps.
		kycAttachment+"@a1@,'u2','passport',NULL,'image/png',1,#a1#,'kyc/other',~a1~,1)",
		"UPDATE kyc_attachments SET detached_at=now() WHERE uid='u1' AND attachment_id=@a1@;"+kycAttachment+"@a9@,'u1','passport',NULL,'image/png',1,#a9#,'kyc/a9',~a9~,1)",
		"UPDATE kyc_attachments SET purged_at=now() WHERE attachment_id=@a2@",
		"UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE uid='u2' AND attachment_id=@a1@",
		"INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','u1','LOST_TOTP',@a3@,1); UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@raw1@",
	)
	for _, next := range strings.Fields("APPROVED_INTERNAL PENDING_KYC_VENDOR APPROVED_KYC_VENDOR PENDING_VA_PROVIDER VA_OPENED ALLOCATING_ADDRESSES PROVISIONING_REVIEW ALLOCATING_ADDRESSES ACTIVE SUSPENDED ACTIVE") {
		d.run(t, "UPDATE kyc_applications SET status='"+next+"' WHERE application_id='app2' AND version=2")
	}
}

func TestWalletKYCRaces(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	d.applicants(t)
	// Deleting a document and submitting it meet on the document.
	d.run(t, "UPDATE kyc_applications SET status='REJECTED_INTERNAL' WHERE application_id='app1'", kycAttachment+"@a4@,'u1','wealthProof',NULL,'image/png',1,#a4#,'kyc/a4',~a4~,1)", kycClean+"@a4@")
	submit := kycSubmit + "'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a4@)"
	d.onlyOne(t, submit, "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a4@", "LP013 must be kept")
	d.run(t, kycAttachment+"@a5@,'u1','chinaIdFront',NULL,'image/png',1,#a5#,'kyc/a5',~a5~,1)", kycClean+"@a5@", "UPDATE kyc_applications SET status='REJECTED_INTERNAL' WHERE application_id='app1' AND version=2")
	d.onlyOne(t, "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now() WHERE attachment_id=@a5@", strings.NewReplacer("'app1',2,", "'app1',3,", "sub2", "sub3", "@a4@", "@a5@").Replace(submit), "LP013 cannot be submitted")
	// Two submissions of one draft: one version wins.
	third := strings.NewReplacer("'app1',2,", "'app1',3,", "sub2", "sub3").Replace(submit)
	d.onlyOne(t, third, strings.Replace(third, "sub3", "sub4", 1), "LP013 must continue")
	d.onlyOne(t, "UPDATE wallet_users SET status='DISABLED',identity_revision=identity_revision+1 WHERE uid='u2'", kycSubmit+"'app2',2,'u2','BUSINESS','sub2',1,#c#,1,~p~,1,1,1,3);"+kycOwner+"'app2',2,@o1@,~o1~,1,true,NULL,false);"+kycBind+"'app2',2,'u2',@b1@)", "LP013 stopped")
	save := "UPDATE kyc_drafts SET revision=3 WHERE application_id='app1'"
	d.onlyOne(t, save, save+" AND revision=2", "")
	step := "UPDATE wallet_provisioning_steps SET status='SENDING',attempts=1,lease_owner='W',lease_until={600} WHERE step='VA_OPEN'"
	d.run(t, kycStep+"'app1',3,'VA_OPEN','q1')")
	d.onlyOne(t, strings.Replace(step, "'W'", "'w1'", 1), strings.Replace(step, "'W'", "'w2'", 1), "LP013 another worker")
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_applications WHERE uid='u1' AND version=3) AND (SELECT lease_owner='w1' FROM wallet_provisioning_steps)")
}
