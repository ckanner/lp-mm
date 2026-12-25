//go:build integration

package integration

import (
	"fmt"
	"strings"
	"testing"
)

// What the tables themselves say about the way of an application, whatever the
// program does. Every customer waits at another place: u1 for us, u2 for the
// provider, u3 has an account, u4 a final refusal, u5 is approved here only and
// u6 has a request that nobody knows the end of.
func TestWalletReviewRules(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	for i := 1; i <= 6; i++ {
		d.run(t, kycApplies(fmt.Sprintf("app%d", i), fmt.Sprintf("u%d", i))...)
	}
	const asked = "UPDATE wallet_provisioning_steps SET "
	claim := func(app string, attempt int) string {
		return fmt.Sprintf("%sstatus='SENDING',attempts=%d,level=(SELECT 'L1' WHERE step LIKE 'KYC%%'),provider='sim',environment='sandbox',error_code='',lease_owner='w1',lease_until={600} WHERE step='KYC_SUBMIT' AND application_id='%s'", asked, attempt, app)
	}
	ended := func(app, set string) string {
		return asked + "lease_owner=NULL,lease_until=NULL," + set + " WHERE step='KYC_SUBMIT' AND application_id='" + app + "'"
	}
	moved := func(app, source, from, to string) string { return kycMove(app, 1, source, from, to) }
	final := strings.Replace(moved("app4", "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET refusal_final=true,revision", 1)
	released := strings.Replace(moved("app4", "OPERATOR", "REJECTED_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET released_by='ops-1',release_reference='case-1',released_at='2001-01-01',revision", 1)
	d.run(t, kycPath("app2", 1, "APPROVED_INTERNAL")...)
	d.run(t, moved("app2", "SYSTEM", "APPROVED_INTERNAL", "PENDING_KYC_VENDOR"))
	d.run(t, kycPath("app3", 1, "ACTIVE")...)
	d.run(t, kycPath("app4", 1, "PENDING_KYC_VENDOR")...)
	d.run(t, final)
	d.run(t, kycPath("app5", 1, "APPROVED_INTERNAL")...)
	d.run(t, kycPath("app6", 1, "APPROVED_INTERNAL")...)
	d.run(t, moved("app6", "SYSTEM", "APPROVED_INTERNAL", "PENDING_KYC_VENDOR"), claim("app6", 1), ended("app6", "status='UNKNOWN',error_code='TIMEOUT'"))

	event := func(app string, revision int, source, from, to, basis string) string {
		insert, listed := kycListed(kycReview, to)
		return fmt.Sprintf("%s'%s',1,'ops-1','%s','%s','%s','x',%d,%s%s)", insert, app, source, from, to, revision, basis, listed)
	}
	const person, nobody = "'TEST','r1','case-1'", "'',NULL,NULL"
	again := func(app, uid, purpose string, version int) string {
		return fmt.Sprintf("%s'%s',%d,'%s','INDIVIDUAL','sub%d',1,#c#,1,~p~,1,0,1,3,'%s');%s'%s',%[3]d,'%[4]s',@%[4]sdoc@)", strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1),
			app, version, uid, version, purpose, kycBind, app) + kycFirst(app, version, uid)
	}
	search := asked + "searches=searches+1,lease_owner='w1',lease_until={600} WHERE step='KYC_SUBMIT' AND application_id='app6'"
	d.refuse(t, []refusal{
		{"change without a revision", "LP013 changed by someone else", strings.Replace(moved("app1", "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL"), "revision=revision+1", "revision=revision", 1)},
		{"change without its event", "LP016 needs its event", "UPDATE kyc_applications SET status='REJECTED_INTERNAL',revision=2 WHERE application_id='app1'"},
		{"change with the event of another status", "LP016 needs its event", "UPDATE kyc_applications SET status='REJECTED_INTERNAL',revision=2 WHERE application_id='app1';" + event("app1", 2, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", person)},
		{"submission without its event", "LP016 needs its event", strings.TrimSuffix(kycRefuse("app1", 1)+";"+again("app1", "u1", "OPENING", 2), kycFirst("app1", 2, "u1"))},
		{"event without a change", "LP016 needs its change", event("app1", 2, "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL", person)},
		{"event that does not continue", "LP013 does not continue", event("app1", 2, "OPERATOR", "ACTIVE", "SUSPENDED", person)},
		{"event with a number too far on", "LP013 must continue", event("app1", 3, "CUSTOMER", "UNSUBMITTED", "PENDING_INTERNAL", nobody)},
		{"submitted twice", "LP013 does not continue", event("app1", 2, "CUSTOMER", "UNSUBMITTED", "PENDING_INTERNAL", nobody)},
		{"first event from somewhere else", "LP013 does not continue", strings.TrimSuffix(kycRefuse("app1", 1)+";"+again("app1", "u1", "OPENING", 2), kycFirst("app1", 2, "u1")) + ";" +
			strings.Replace(event("app1", 1, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", person), "'app1',1,", "'app1',2,", 1)},
		{"provider who does our review", "23514 kyc_review_move", event("app1", 2, "KYC_VENDOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", nobody)},
		{"staff who decide for the provider", "23514 kyc_review_move", event("app2", 4, "OPERATOR", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR", person)},
		{"program that decides for the provider", "23514 kyc_review_move", event("app2", 4, "SYSTEM", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR", nobody)},
		{"program that suspends", "23514 kyc_review_move", event("app3", 9, "SYSTEM", "ACTIVE", "SUSPENDED", nobody)},
		{"decision without a number and a case", "23514 kyc_review_basis", event("app1", 2, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", nobody)},
		{"decision without a case", "23514 kyc_review_basis", event("app1", 2, "OPERATOR", "PENDING_INTERNAL", "APPROVED_INTERNAL", "'','r1',NULL")},
		{"refusal without a word", "23514 kyc_review_basis", event("app1", 2, "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL", "'','r1','case-1'")},
		{"provider with a case", "23514 kyc_review_basis", event("app2", 4, "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR", person)},
		{"one number for two decisions", "23505 kyc_review_request", strings.Replace(kycRefuse("app1", 1), "application_id||':'||version||':'||revision", "'app5:1:2'", 1)},

		{"approved without a request", "LP016 ahead of its request", kycPath("app1", 1, "APPROVED_INTERNAL")[0][:strings.Index(kycPath("app1", 1, "APPROVED_INTERNAL")[0], ";"+kycStep)]},
		{"judged before it was sent", "LP016 ahead of its request", moved("app2", "KYC_VENDOR", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR")},
		{"judged before the answer is known", "LP016 ahead of its request", moved("app6", "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR")},
		{"closed while a request is unknown", "LP013 still open", moved("app6", "OPERATOR", "PENDING_KYC_VENDOR", "CLOSED")},
		{"closed while a request is under way", "LP013 still open", claim("app2", 1) + ";" + moved("app2", "OPERATOR", "PENDING_KYC_VENDOR", "CLOSED")},
		{"open account closed", "LP013 cannot move", moved("app3", "OPERATOR", "ACTIVE", "CLOSED")},
		{"open account set up again", "LP013 cannot move", moved("app3", "OPERATOR", "ACTIVE", "PROVISIONING_REVIEW")},

		{"final without a refusal", "23514 kyc_final_refusal", strings.Replace(kycRefuse("app1", 1), "SET ", "SET refusal_final=true,", 1)},
		{"final afterwards", "LP013 was already decided", strings.Replace(moved("app4", "OPERATOR", "REJECTED_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET refusal_final=false,revision", 1)},
		{"release without a name", "23514 kyc_release", strings.Replace(released, "released_by='ops-1',", "", 1)},
		{"release without a case", "23514 kyc_release", strings.Replace(released, "release_reference='case-1',", "", 1)},
		{"release of what is not final", "23514 kyc_release", strings.Replace(kycRefuse("app1", 1), "SET ", "SET released_by='ops-1',release_reference='case-1',released_at=now(),", 1)},
		{"released twice", "LP013 was already decided", released + ";UPDATE kyc_applications SET released_by='ops-3',release_reference='case-3',released_at=now(),revision=revision+1 WHERE application_id='app4'"},
		{"release by another person", "LP016 needs its event", strings.Replace(released, "released_by='ops-1'", "released_by='ops-2'", 1)},
		{"release for another case", "LP016 needs its event", strings.Replace(released, "release_reference='case-1'", "release_reference='case-2'", 1)},
		{"release that only the event tells of", "LP016 needs its event", moved("app4", "OPERATOR", "REJECTED_KYC_VENDOR", "REJECTED_KYC_VENDOR")},
		{"released together with the refusal", "LP016 needs its event", strings.Join(kycPath("app1", 1, "PENDING_KYC_VENDOR"), ";") + ";" + strings.Replace(strings.ReplaceAll(final, "app4", "app1"), "SET refusal_final", "SET released_by='ops-1',release_reference='case-1',released_at=now(),refusal_final", 1)},
		{"next version after a final refusal", "23505 kyc_one_in_flight", again("app4", "u4", "OPENING", 2)},

		{"renewal without an account", "LP013 only an open account", again("app4", "u4", "RENEWAL", 2)},
		{"renewal that asks the bank", "23514 kyc_purpose_path", again("app3", "u3", "RENEWAL", 2) + ";" + strings.Join(kycPath("app3", 2, "PENDING_VA_PROVIDER"), ";")},
		{"application that ends as a renewal", "23514 kyc_purpose_path", strings.Join(kycPath("app1", 1, "APPROVED_KYC_VENDOR"), ";") + ";" + kycMove("app1", 1, "SYSTEM", "APPROVED_KYC_VENDOR", "RENEWED")},
		{"second renewal under way", "23505 kyc_one_in_flight", again("app3", "u3", "RENEWAL", 2) + ";" + again("app3", "u3", "RENEWAL", 3)},
		{"second application beside the account", "23505 kyc_one_in_flight", again("app3", "u3", "OPENING", 2)},

		{"request before its turn", "LP013 does not wait", claim("app5", 1)},
		{"bank asked before its turn", "LP013 does not wait", kycStep + "'app2',1,'VA_OPEN','q1');" + strings.Replace(claim("app2", 1), "KYC_SUBMIT", "VA_OPEN", 1)},
		{"request to nobody", "23514 wallet_step_sent", strings.Replace(claim("app2", 1), "provider='sim',environment='sandbox',", "", 1)},
		{"request to an unnamed place", "23514 wallet_step_sent", strings.Replace(claim("app2", 1), "environment='sandbox',", "", 1)},
		{"request to another provider", "LP013 was already decided", ended("app6", "provider='other'")},
		{"request to another place", "LP013 was already decided", ended("app6", "environment='production'")},
		{"request for no level", "23514 wallet_step_level", strings.Replace(claim("app2", 1), "level=(SELECT 'L1' WHERE step LIKE 'KYC%'),", "", 1)},
		{"request for a level of any size", "23514 wallet_provisioning_steps_level_check", strings.Replace(claim("app2", 1), "'L1'", "repeat('x',513)", 1)},
		{"request for a level of two lines", "23514 wallet_provisioning_steps_level_check", strings.Replace(claim("app2", 1), "'L1'", "E'a\\nb'", 1)},
		{"request moved to another level", "LP013 was already decided", ended("app6", "level='L2'")},
		{"request without its level afterwards", "LP013 was already decided", ended("app6", "level=NULL")},
		{"bank asked for a level", "23514 wallet_step_level", kycStep + "'app2',1,'VA_OPEN','q1');UPDATE wallet_provisioning_steps SET level='L1' WHERE step='VA_OPEN'"},
		{"more forgiven than tried", "23514 wallet_step_sent", ended("app6", "forgiven=2")},
		{"open request that nobody looks at", "23514 wallet_step_due", ended("app6", "due_at=NULL")},
		{"failure without a reason", "23514 wallet_step_failure", ended("app6", "status='FAILED',error_code=''")},
		{"missing before it can have arrived", "LP013 may still arrive", ended("app6", "status='FAILED',error_code='NOT_FOUND'")},
		{"search without a claim", "LP013 somebody else", ended("app6", "searches=1")},
		{"search counted twice", "LP013 somebody else", strings.Replace(search, "searches+1", "searches+2", 1)},
		{"search that somebody else has", "LP013 somebody else", search + ";" + search},
		{"search taken over without counting it", "LP013 every search", strings.Replace(search, "searches=searches+1,", "", 1)},
		{"search after a send, not counted", "LP013 every search", claim("app2", 1) + ";" + strings.Replace(strings.Replace(search, "searches=searches+1,", "status='UNKNOWN',", 1), "app6", "app2", 1)},
		{"search kept without an end", "23514 wallet_step_lease", strings.Replace(search, "lease_until={600}", "lease_until=NULL", 1)},
		{"search at no time", "23514 wallet_step_searched", strings.Replace(kycStep, "request_id)", "request_id,searches)", 1) + "'app2',1,'VA_OPEN','q1',1)"},
		{"lost without ever having a number", "LP013 may still arrive", asked + "status='UNKNOWN' WHERE false;" + ended("app6", "status='FAILED',error_code='REFERENCE_LOST'")},
	})
	waiting := strings.Join([]string{ended("app6", "status='FAILED',error_code='NOT_SENT'"), ended("app6", "status='PENDING',error_code='',due_at=now()")}, ";")
	disputed := waiting + ";" + ended("app6", "error_code='DIVERGENT',due_at=NULL")
	d.refuse(t, []refusal{
		{"sent again although the provider speaks of it", "LP013 it is looked up", waiting + ";" + ended("app6", "heard_at=now()") + ";" + claim("app6", 2)},
		{"looked up instead of sent, without a reason", "LP013 it is looked up", waiting + ";" + strings.Replace(search, "SET ", "SET status='UNKNOWN',", 1)},
	})
	// Later than any signature lives.
	d.past(t, asked+"sent_at=sent_at-interval '4 minutes' WHERE application_id='app6'")
	d.refuse(t, []refusal{
		{"lost without a number", "LP013 may still arrive", ended("app6", "status='FAILED',error_code='REFERENCE_LOST'")},
		{"missing with a number", "LP013 may still arrive", ended("app6", "status='FAILED',error_code='NOT_FOUND',external_reference='x1'")},
		{"other reason for a failure", "LP013 may not go again", ended("app6", "status='FAILED',error_code='REFUSED'") + ";" + ended("app6", "error_code='NOT_FOUND'")},
		{"lost request goes again", "LP013 may not go again", ended("app6", "status='FAILED',error_code='REFERENCE_LOST',external_reference='x1'") + ";" + ended("app6", "status='PENDING',error_code=''")},
		{"contradiction forgotten", "LP013 not settled", ended("app6", "error_code='DIVERGENT'") + ";" + ended("app6", "status='DONE',due_at=NULL,error_code='',external_reference='x1'")},
		{"contradiction sent again", "LP013 not settled", ended("app6", "status='FAILED',error_code='DIVERGENT'") + ";" + ended("app6", "status='PENDING',error_code=''")},
		{"contradiction found after a failure sent again", "LP013 not settled", ended("app6", "status='FAILED',error_code='REFUSED'") + ";" + ended("app6", "error_code='DIVERGENT'") + ";" + ended("app6", "status='PENDING',error_code='',due_at=now()")},
		{"contradiction found before it is sent", "LP013 not settled", disputed + ";" + strings.Replace(claim("app6", 2), "error_code=''", "error_code='DIVERGENT'", 1)},
		{"contradiction that waits to be sent", "23514 wallet_step_due", disputed + ";" + ended("app6", "due_at=now()")},
	})
	// Before a person has looked, nothing goes on, however far it has come.
	for _, far := range []struct{ source, from, to string }{{"KYC_VENDOR", "PENDING_KYC_VENDOR", "APPROVED_KYC_VENDOR"}, {"KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"}, {"SYSTEM", "APPROVED_KYC_VENDOR", "PENDING_VA_PROVIDER"},
		{"SYSTEM", "VA_OPENED", "ALLOCATING_ADDRESSES"}, {"SYSTEM", "ALLOCATING_ADDRESSES", "ACTIVE"}} {
		d.refuse(t, []refusal{{"goes on to " + far.to, "LP013 contradict each other", strings.Join(append(kycPath("app1", 1, far.from), ended("app1", "error_code='DIVERGENT'"), moved("app1", far.source, far.from, far.to)), ";")}})
	}
	d.refuse(t, []refusal{{"renewal that ends all the same", "LP013 contradict each other", again("app3", "u3", "RENEWAL", 2) + ";" + strings.Join(append(kycPath("app3", 2, "APPROVED_KYC_VENDOR"), ended("app3", "error_code='DIVERGENT'"),
		kycMove("app3", 2, "SYSTEM", "APPROVED_KYC_VENDOR", "RENEWED")), ";")}})

	// Money may follow an address or a bank account, so nothing about them goes
	// again because a search found nothing.
	bank := strings.Join([]string{kycPath("app1", 1, "APPROVED_KYC_VENDOR")[0], kycPath("app1", 1, "APPROVED_KYC_VENDOR")[1], kycPath("app1", 1, "APPROVED_KYC_VENDOR")[2], kycPath("app1", 1, "PENDING_VA_PROVIDER")[3]}, ";")
	d.run(t, bank, strings.NewReplacer("KYC_SUBMIT", "VA_OPEN").Replace(claim("app1", 1)), strings.Replace(ended("app1", "status='UNKNOWN'"), "KYC_SUBMIT", "VA_OPEN", 1))
	d.past(t, asked+"sent_at=sent_at-interval '4 minutes' WHERE application_id='app1'")
	for _, code := range []string{"NOT_FOUND", "NOT_SUBMITTED"} {
		d.refuse(t, []refusal{{"bank asked again after " + code, "LP013 may not go again",
			strings.ReplaceAll(ended("app1", "status='FAILED',error_code='"+code+"'")+";"+ended("app1", "status='PENDING',error_code=''"), "KYC_SUBMIT", "VA_OPEN")}})
	}

	// A review may go again, and what became of it is known when it is closed.
	d.run(t, ended("app6", "status='FAILED',error_code='NOT_FOUND'"), ended("app6", "status='PENDING',error_code='',forgiven=1"),
		moved("app6", "OPERATOR", "PENDING_KYC_VENDOR", "PENDING_KYC_VENDOR"), claim("app6", 2), ended("app6", "status='DONE',due_at=NULL,external_reference='x1'"), ended("app6", "error_code='DIVERGENT'"),
		moved("app6", "OPERATOR", "PENDING_KYC_VENDOR", "CLOSED"), again("app6", "u6", "OPENING", 2),
		moved("app5", "OPERATOR", "APPROVED_INTERNAL", "CLOSED"), again("app5", "u5", "OPENING", 2),
		released, again("app4", "u4", "OPENING", 2),
		again("app3", "u3", "RENEWAL", 2))
	d.run(t, kycPath("app3", 2, "APPROVED_KYC_VENDOR")...)
	d.run(t, kycMove("app3", 2, "SYSTEM", "APPROVED_KYC_VENDOR", "RENEWED"), again("app3", "u3", "RENEWAL", 3))
	expect(t, d.b, "(SELECT error_code='DIVERGENT' FROM wallet_provisioning_steps WHERE application_id='app6') AND (SELECT released_at>submitted_at FROM kyc_applications WHERE application_id='app4' AND version=1)"+
		" AND (SELECT status='ACTIVE' FROM kyc_applications WHERE application_id='app3' AND version=1)")

	d.onlyOne(t, moved("app2", "OPERATOR", "PENDING_KYC_VENDOR", "CLOSED"), claim("app2", 1), "LP013 does not wait")
	// One process marks the contradiction while another goes on.
	d.run(t, again("app2", "u2", "OPENING", 2))
	d.run(t, kycPath("app2", 2, "APPROVED_KYC_VENDOR")...)
	d.onlyOne(t, asked+"error_code='DIVERGENT' WHERE application_id='app2' AND version=2", kycMove("app2", 2, "SYSTEM", "APPROVED_KYC_VENDOR", "PENDING_VA_PROVIDER")+";"+kycStep+"'app2',2,'VA_OPEN','app2:2:VA_OPEN')", "LP013 contradict each other")

	// Whoever closes and whoever sends meet on the application.
	d.run(t, kycPath("app4", 2, "APPROVED_INTERNAL")[0], kycMove("app4", 2, "SYSTEM", "APPROVED_INTERNAL", "PENDING_KYC_VENDOR"))
	send := strings.Replace(claim("app4", 1), "application_id='app4'", "application_id='app4' AND version=2", 1)
	d.onlyOne(t, send, kycMove("app4", 2, "OPERATOR", "PENDING_KYC_VENDOR", "CLOSED"), "LP013 still open")
}

// Only what the provider has answered to our own question decides.
func TestWalletReviewProof(t *testing.T) {
	d := openTables(t, "00040_wallet_channels")
	for i := 1; i <= 3; i++ {
		d.run(t, kycApplies(fmt.Sprintf("app%d", i), fmt.Sprintf("u%d", i))...)
		d.run(t, kycPath(fmt.Sprintf("app%d", i), 1, "PENDING_KYC_VENDOR")...)
	}
	decided := func(app, to string, final bool) string {
		_, move, _ := strings.Cut(kycMove(app, 1, "KYC_VENDOR", "PENDING_KYC_VENDOR", to), "$a$;")
		if final {
			move = strings.Replace(move, "SET ", "SET refusal_final=true,", 1)
		}
		return move
	}
	const approved, rejected = "APPROVED_KYC_VENDOR", "REJECTED_KYC_VENDOR"
	const nothing = "LP013 has not answered"
	d.refuse(t, []refusal{
		{"approved without an answer", nothing, decided("app1", approved, false)},
		{"refused without an answer", nothing, decided("app1", rejected, false)},
		{"answer to the request itself", nothing, kycAnswer("app1", 1, "RESPONSE", "APPROVED") + ";" + decided("app1", approved, false)},
		{"answer without a decision", nothing, strings.Replace(kycAnswer("app1", 1, "QUERY", "APPROVED"), "'FINAL'", "'OPEN'", 1) + ";" + decided("app1", approved, false)},
		{"approved after a refusal", nothing, kycAnswer("app1", 1, "QUERY", "REJECTED") + ";" + decided("app1", approved, false)},
		{"refused after an approval", nothing, kycAnswer("app1", 1, "QUERY", "APPROVED") + ";" + decided("app1", rejected, false)},
		{"final without the word of the provider", nothing, kycAnswer("app1", 1, "QUERY", "REJECTED") + ";" + decided("app1", rejected, true)},
		{"final and not told so", nothing, kycAnswer("app1", 1, "QUERY", "REJECTED_FINAL") + ";" + decided("app1", rejected, false)},
		{"answer about another customer", nothing, kycAnswer("app2", 1, "QUERY", "APPROVED") + ";" + decided("app1", approved, false)},
		{"answer about another version", nothing, strings.Replace(kycAnswer("app1", 1, "QUERY", "APPROVED"), ":app1:1'", ":app1:2'", 1) + ";" + decided("app1", approved, false)},
		{"answer of another provider", nothing, strings.Replace(kycAnswer("app1", 1, "QUERY", "APPROVED"), "'kyc:'||provider||", "'kyc:other'||", 1) + ";" + decided("app1", approved, false)},
	})
	d.run(t, kycAnswer("app1", 1, "QUERY", "APPROVED"), decided("app1", approved, false),
		kycAnswer("app2", 1, "QUERY", "REJECTED"), decided("app2", rejected, false),
		kycAnswer("app3", 1, "QUERY", "REJECTED_FINAL"), decided("app3", rejected, true))
}

// Two people lift a suspension or release a final refusal, whatever the program
// does. app3 is suspended and app4 has a final refusal.
func TestWalletPairedReviews(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	for i := 3; i <= 4; i++ {
		d.run(t, kycApplies(fmt.Sprintf("app%d", i), fmt.Sprintf("u%d", i))...)
	}
	d.run(t, kycPath("app3", 1, "ACTIVE")...)
	d.run(t, kycMove("app3", 1, "OPERATOR", "ACTIVE", "SUSPENDED"))
	d.run(t, kycPath("app4", 1, "PENDING_KYC_VENDOR")...)
	d.run(t, strings.Replace(kycMove("app4", 1, "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET refusal_final=true,revision", 1))
	resume := kycMove("app3", 1, "OPERATOR", "SUSPENDED", "ACTIVE")
	release := strings.Replace(kycMove("app4", 1, "OPERATOR", "REJECTED_KYC_VENDOR", "REJECTED_KYC_VENDOR"), "SET revision", "SET released_by='ops-1',release_reference='case-1',released_at=now(),revision", 1)
	pair, agree := kycPair("app3", 1, "RESUME"), kycAgree("app3", 1, "RESUME")
	without := func(whole, part string) string {
		if !strings.Contains(whole, part) {
			t.Fatal("no such part", part)
		}
		return strings.Replace(whole, part, "", 1)
	}
	swap := func(whole, part, other string) string {
		without(whole, part)
		return strings.Replace(whole, part, other, 1)
	}
	alone := func(whole, name string) string {
		return strings.NewReplacer("reference,paired_review)", "reference)", ",'"+name+":'||application_id||':'||version||':'||revision-1", "").Replace(whole)
	}
	refuse := swap(agree, "status='APPROVED'", "status='REJECTED'")
	expire := "UPDATE kyc_paired_reviews SET status='REJECTED',decided_by='system:expiry',decided_at=now()"
	d.refuse(t, []refusal{
		{"resumed by one alone", "23514 kyc_review_paired", without(without(alone(resume, "RESUME"), pair+";"), agree+";")},
		{"released by one alone", "23514 kyc_review_paired", without(without(alone(release, "RELEASE"), kycPair("app4", 1, "RELEASE")+";"), kycAgree("app4", 1, "RELEASE")+";")},
		{"resumed after the first one", "LP013 two people have not agreed", without(resume, agree+";")},
		{"released after the first one", "LP013 two people have not agreed", without(release, kycAgree("app4", 1, "RELEASE")+";")},
		{"resumed although one refuses", "LP013 two people have not agreed", swap(resume, "status='APPROVED'", "status='REJECTED'")},
		{"resumed by one person twice", "23514 kyc_pair_two_people", swap(resume, "'ops-2'", "'ops-1'")},
		{"resumed by a third one", "LP013 two people have not agreed", swap(resume, "decided_by='ops-1'", "decided_by='ops-3'")},
		{"resumed by another request", "LP013 two people have not agreed", swap(resume, "decision_request=application_id", "decision_request='x'||application_id")},
		{"resumed for another word", "LP013 two people have not agreed", swap(resume, "decision_code='TEST'", "decision_code='OTHER'")},
		{"resumed for another case", "LP013 two people have not agreed", swap(resume, "decision_reference='case-1'", "decision_reference='case-2'")},
		{"suspended with an agreement", "LP013 two people have not agreed", resume + ";" + swap(swap(kycMove("app3", 1, "OPERATOR", "ACTIVE", "SUSPENDED"), "reference)", "reference,paired_review)"), "'case-1'", "'case-1','RESUME:app3:1:9'")},
		{"agreed and not carried out", "LP016 an agreement needs its event", pair + ";" + agree},
		{"agreement about nothing", "LP013 nothing to agree on", resume + ";" + swap(pair, "'RESUME:'", "'again:'")},
		{"agreement about something else", "LP013 nothing to agree on", kycPair("app3", 1, "RELEASE")},
		{"agreement about what was released", "LP013 nothing to agree on", release + ";" + swap(kycPair("app4", 1, "RELEASE"), "'RELEASE:'", "'again:'")},
		{"agreement about what one saw before", "LP013 nothing to agree on", swap(pair, "'RESUME',revision", "'RESUME',revision-1")},
		{"two at a time", "23505 kyc_pair_pending", pair + ";" + swap(pair, "'RESUME:'", "'again:'")},
		{"opened as agreed", "LP013 cannot start", swap(swap(pair, "kind,revision", "status,kind,revision"), "version,'RESUME'", "version,'APPROVED','RESUME'")},
		{"opened by the system", "23514 kyc_paired_reviews_proposed_by_check", swap(pair, "'ops-2'", "'system:x'")},
		{"opened in another spelling", "23514 kyc_paired_reviews_proposed_by_check", swap(pair, "'ops-2'", "'Ops-2'")},
		{"decided in another spelling", "23514 kyc_paired_reviews_decided_by_check", pair + ";" + swap(refuse, "'ops-1'", "'Ops-1'")},
		{"opened with an empty reason", "23514 kyc_paired_reviews_reason_cipher_check", swap(pair, "~why~", "decode(repeat('00',28),'hex')")},
		{"decided without a reason", "23514 kyc_pair_decision", pair + ";" + swap(refuse, "decision_cipher=~yes~,decision_key_version=1,", "")},
		{"decided by nobody", "23514 kyc_pair_decision", pair + ";" + swap(refuse, "decided_by='ops-1',", "")},
		{"decided and still open", "23514 kyc_pair_decision", pair + ";" + swap(refuse, "status='REJECTED',", "")},
		{"agreed by the system", "23514 kyc_pair_decision", pair + ";" + swap(expire, "REJECTED", "APPROVED")},
		{"ended by the system too early", "23514 kyc_pair_in_time", pair + ";" + expire},
		{"agreed after a week", "23514 kyc_pair_in_time", pair + ";" + kycWeek + ";" + without(resume, pair+";")},
		{"decided twice", "LP013 was already decided", pair + ";" + refuse + ";UPDATE kyc_paired_reviews SET decision_code='OTHER'"},
		{"reason of the second one replaced", "LP013 was already decided", pair + ";" + refuse + ";UPDATE kyc_paired_reviews SET decision_cipher=~other~"},
		{"reason of the first one replaced", "LP003", pair + ";UPDATE kyc_paired_reviews SET reason_cipher=~other~"},
		{"first person replaced", "LP003", pair + ";UPDATE kyc_paired_reviews SET proposed_by='ops-3'"},
		{"opened again", "LP013", pair + ";" + refuse + ";UPDATE kyc_paired_reviews SET status='PENDING',decided_by=NULL,decision_request=NULL,decision_code=NULL,decision_reference=NULL,decision_cipher=NULL,decision_key_version=NULL,decided_at=NULL"},
		{"erased", "LP003", pair + ";DELETE FROM kyc_paired_reviews"},
	})
	// Refused, by the first one as well, and ended by the system. Then it is opened anew.
	d.run(t, pair, strings.NewReplacer("'ops-1'", "'ops-2'", "decision_request=", "decision_request='no:'||").Replace(refuse), swap(pair, "'RESUME:'", "'second:'"))
	d.run(t, kycWeek+";"+expire+" WHERE review_id LIKE 'second:%'")
	d.run(t, strings.ReplaceAll(resume, "'RESUME:'", "'third:'"), release)
	expect(t, d.b, "(SELECT string_agg(split_part(review_id,':',1)||' '||status||' '||decided_by,',' ORDER BY review_id COLLATE \"C\")='RELEASE APPROVED ops-1,RESUME REJECTED ops-2,second REJECTED system:expiry,third APPROVED ops-1' FROM kyc_paired_reviews)"+
		" AND (SELECT status='ACTIVE' FROM kyc_applications WHERE application_id='app3') AND (SELECT released_by='ops-1' FROM kyc_applications WHERE application_id='app4')")
}
