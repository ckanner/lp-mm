//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Synthetic values only. #name# is a digest, ~name~ is a sealed value and
// {name} is a deadline that many seconds away. @name@ is a number that a customer
// has chosen for a document or an owner.
var walletMacro = regexp.MustCompile(`#[a-zA-Z0-9@.-]+#|@[a-z0-9]+@|~[a-zA-Z0-9-]+~|\{[0-9]+\}`)

func walletSQL(sql string) string {
	return walletMacro.ReplaceAllStringFunc(sql, func(mark string) string {
		value := mark[1 : len(mark)-1]
		switch mark[0] {
		case '#':
			return "sha256('" + value + "'::bytea)"
		case '@':
			return "'" + numbered(value) + "'"
		case '~':
			return "decode(repeat(md5('" + value + "'),4),'hex')"
		default:
			return "(clock_timestamp()+interval '" + value + " seconds')"
		}
	})
}

// numbered is what @name@ stands for.
func numbered(name string) string {
	h := md5.Sum([]byte(name))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:])
}

type walletTables struct {
	*database
	names []string
}

// Apply every migration up to the named one, then the ledger accounts.
func openTables(t *testing.T, until string) *walletTables {
	t.Helper()
	d := &walletTables{database: openDatabase(t)}
	laterMigrations(t, d.database, "00001_facts", until)
	rows, err := d.a.Query(t.Context(), `SELECT relname FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'
 AND (relname ~ '^(wallet|kyc|channel|withdraw)_' OR relname IN ('ledger_accounts','journals','entries','audit_events')) ORDER BY 1`)
	requireOK(t, err)
	d.names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	requireOK(t, err)
	return d
}

// Run statements as one transaction, so deferred checks also decide.
func (d *walletTables) try(ctx context.Context, c *pgx.Conn, sql string) error {
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, walletSQL(sql))
		return err
	})
}

func (d *walletTables) run(t *testing.T, statements ...string) {
	t.Helper()
	for _, sql := range statements {
		if err := d.try(t.Context(), d.a, sql); err != nil {
			t.Fatal(sql, err)
		}
	}
}

func (d *walletTables) facts(t *testing.T) string {
	t.Helper()
	fields := make([]string, len(d.names))
	for i, name := range d.names {
		fields[i] = "jsonb_build_object('" + name + "',(SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)) FROM " + name + " r))"
	}
	var out string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT ("+strings.Join(fields, "||")+")::text").Scan(&out))
	return out
}

// want is an error code, followed by the constraint that must be responsible.
type refusal struct{ name, want, sql string }

func refusedBy(err error, want string) bool {
	code, rule, _ := strings.Cut(want, " ")
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == code && (rule == "" || rule == e.ConstraintName || strings.Contains(e.Message, rule))
}

// A refused write changes nothing at all, in any table.
func (d *walletTables) refuse(t *testing.T, cases []refusal) {
	t.Helper()
	before := d.facts(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := d.try(t.Context(), d.a, c.sql); !refusedBy(err, c.want) {
				t.Errorf("want %s, got %v", c.want, err)
			}
			if d.facts(t) != before {
				t.Fatal("a refused write left something behind")
			}
		})
	}
}

// Give one row of every table one bad value at a time. Triggers are off, so the
// column's own rule must refuse it. Columns named in free have no such rule.
func (d *walletTables) malformed(t *testing.T, free string, tables ...string) {
	t.Helper()
	before := d.facts(t)
	rows, err := d.a.Query(t.Context(), `SELECT c.relname,a.attname,format_type(a.atttypid,NULL) FROM pg_class c JOIN pg_attribute a ON a.attrelid=c.oid
 WHERE c.relnamespace=current_schema()::regnamespace AND c.relname=ANY($1) AND a.attnum>0 AND a.attidentity='' AND format_type(a.atttypid,NULL) IN ('text','bytea','integer','bigint','numeric')
 AND NOT EXISTS (SELECT FROM pg_constraint f WHERE f.conrelid=c.oid AND f.contype='f' AND a.attnum=ANY(f.conkey)) ORDER BY 1,2`, tables)
	requireOK(t, err)
	columns, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (out [3]string, err error) { return out, r.Scan(&out[0], &out[1], &out[2]) })
	requireOK(t, err)
	d.clocks(t, func(table, column string) {
		if slices.Contains(tables, table) {
			expect(t, d.b, "(SELECT bool_and("+column+">now()-interval '10 minutes') FROM "+table+")")
		}
	})
	exempt := strings.Fields(free)
	// Rules over several columns could refuse the value first and hide a missing
	// one. They are named after the record, not the table.
	drops := map[string]string{}
	for _, table := range tables {
		var drop string
		requireOK(t, d.a.QueryRow(t.Context(), `SELECT coalesce(string_agg(format('ALTER TABLE %I DROP CONSTRAINT %I;',c.relname,k.conname),''),'')
 FROM pg_constraint k JOIN pg_class c ON c.oid=k.conrelid WHERE c.oid=$1::regclass AND k.contype='c' AND k.conname::text NOT LIKE c.relname::text||'%'`, table).Scan(&drop))
		drops[table] = drop
	}
	for _, c := range columns {
		table, column := c[0], c[1]
		drop := drops[table]
		if slices.Contains(exempt, column) || slices.Contains(exempt, table+"."+column) {
			continue
		}
		bad := map[string]string{"text": "repeat(' x',50000)", "bytea": "'clear'::bytea"}[c[2]]
		if bad == "" {
			bad = "-1"
		}
		err := pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
			tag, err := tx.Exec(t.Context(), "SET LOCAL session_replication_role=replica;"+drop+"UPDATE "+table+" SET "+column+"="+bad+" WHERE ctid=(SELECT ctid FROM "+table+" ORDER BY "+column+" IS NULL,ctid LIMIT 1)")
			if err == nil && tag.RowsAffected() != 1 {
				err = errors.New("no row to test")
			}
			return errors.Join(err, errBadValueAccepted)
		})
		var e *pgconn.PgError
		if !errors.As(err, &e) || e.Code != "23514" || !strings.Contains(e.ConstraintName, "_"+column+"_") {
			t.Errorf("want %s.%s to refuse %s, got %v", table, column, bad, err)
		}
	}
	if d.facts(t) != before {
		t.Fatal("a refused value left something behind")
	}
}

var errBadValueAccepted = errors.New("the bad value was accepted")

// The second statement starts while the first is not committed, and has to wait
// for it.
func (d *walletTables) queue(t *testing.T, first, second string) (int64, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	type answer struct {
		tag pgconn.CommandTag
		err error
	}
	waiter, done := int32(d.b.PgConn().PID()), make(chan answer, 1)
	err := pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, walletSQL(first))
		if err != nil || tag.RowsAffected() != 1 {
			return errors.Join(err, errors.New("the first claim did not win"))
		}
		go func() {
			tag, err := d.b.Exec(ctx, walletSQL(second))
			done <- answer{tag, err}
		}()
		for blocked := false; !blocked; {
			select {
			case early := <-done:
				done <- early
				return nil
			default:
			}
			if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", waiter).Scan(&blocked); err != nil {
				return err
			}
		}
		return nil
	})
	requireOK(t, err)
	got := <-done
	return got.tag.RowsAffected(), got.err
}

// Both statements ask for the same single right. The second waits for the first
// to commit, then fails or changes nothing.
func (d *walletTables) onlyOne(t *testing.T, first, second, want string) {
	t.Helper()
	if n, err := d.queue(t, first, second); want == "" && (err != nil || n != 0) || want != "" && !refusedBy(err, want) {
		t.Fatalf("want one winner (%s), got %v %v", want, n, err)
	}
}

// Up, Down and Up again define the same objects. Every table alone, holding any
// row at all, refuses the older schema and keeps its rows.
func (d *walletTables) reversible(t *testing.T, name string) {
	t.Helper()
	read := func() (out string) {
		t.Helper()
		requireOK(t, d.b.QueryRow(t.Context(), walletCatalog).Scan(&out))
		return out
	}
	before := read()
	up, down := extendSchema(t, d.database, name)
	after := read()
	if before == after {
		t.Fatal("the comparison ignores the migration")
	}
	t.Run("reversible", func(t *testing.T) {
		requireOK(t, d.migrate(t.Context(), down))
		if read() != before {
			t.Fatal("the downgrade is not an exact restore")
		}
		requireOK(t, d.migrate(t.Context(), up))
		if read() != after {
			t.Fatal("the second upgrade differs")
		}
	})
	// From here every row that names no time claims to be old.
	d.clocks(t, func(table, column string) {
		_, err := d.a.Exec(t.Context(), "ALTER TABLE "+table+" ALTER "+column+" SET DEFAULT '2001-01-01'")
		requireOK(t, err)
	})
}

// Every column of the wallet tables that the database fills with its own time.
// Only a mail may be scheduled by its sender.
func (d *walletTables) clocks(t *testing.T, visit func(table, column string)) {
	t.Helper()
	rows, err := d.a.Query(t.Context(), `SELECT table_name,column_name FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name ~ '^(wallet|kyc|channel|withdraw)_' AND data_type='timestamp with time zone' AND column_default ~ 'clock_timestamp|2001' AND column_name<>'due_at'`)
	requireOK(t, err)
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (x [2]string, err error) { return x, row.Scan(&x[0], &x[1]) })
	requireOK(t, err)
	if len(found) == 0 {
		t.Fatal("no clock to test")
	}
	for _, x := range found {
		visit(x[0], x[1])
	}
}

func (d *walletTables) downOf(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../db/migrations/" + name + ".sql")
	requireOK(t, err)
	_, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("malformed migration", name)
	}
	return down
}

func (d *walletTables) keeps(t *testing.T, name string, tables ...string) {
	t.Helper()
	facts := d.facts(t)
	err := d.migrate(t.Context(), d.downOf(t, name))
	if !refusedBy(err, "LP007") || d.facts(t) != facts {
		t.Fatal("want LP007 and every row kept, got", err)
	}
	// The one row that is left names the table that refuses.
	for _, table := range tables {
		err := pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), "SET LOCAL session_replication_role=replica")
			for _, other := range tables {
				if err == nil && other != table {
					_, err = tx.Exec(t.Context(), "DELETE FROM "+other)
				}
			}
			if err != nil {
				return err
			}
			_, err = tx.Exec(t.Context(), d.downOf(t, name))
			return err
		})
		if !refusedBy(err, "LP007 in "+table) {
			t.Error("want LP007 for", table, "got", err)
		}
	}
	if d.facts(t) != facts {
		t.Fatal("a refused downgrade lost data")
	}
}

const walletAuthUser = `INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision)
  VALUES('issuer','UID',~UID~,1,1,#UID@mail#,'x***@mail.test','en-US',1);
 INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
  VALUES('issuer','UID',1,'ARGON2ID',19456,2,1,#salt#,#login1#)`

const walletToken = `INSERT INTO wallet_email_tokens(token_hash,entity_id,uid,purpose,subject_id,target_email_hmac_key_version,target_email_hmac,identity_revision,expires_at) VALUES`

// The link went to the address that the user has now, and it was used. MARK
// keeps the links of one user apart.
const walletVerified = `INSERT INTO wallet_email_tokens(token_hash,entity_id,uid,purpose,target_email_hmac,target_email_hmac_key_version,identity_revision,expires_at)
  SELECT #MARK@link#,entity_id,uid,'VERIFY_EMAIL',email_hmac,email_hmac_key_version,identity_revision,{600} FROM wallet_users WHERE uid='UID';
 UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#MARK@link#;
 UPDATE wallet_users SET email_verified_at=now() WHERE uid='UID'`

func verifiedUser(uid, mark string) string {
	return strings.NewReplacer("UID", uid, "MARK", mark).Replace(walletVerified)
}

// changeLink is the used link that one address of an open change needs.
func changeLink(uid, change, address, revision string) string {
	mark := "#" + change + "-" + address + "@link#"
	return walletToken + "(" + mark + ",'issuer','" + uid + "','CHANGE_EMAIL','" + change + "',1,#" + address + "@mail#," + revision + ",{600}); UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=" + mark
}

func (d *walletTables) users(t *testing.T) {
	t.Helper()
	d.run(t, strings.ReplaceAll(walletAuthUser, "UID", "u1"), strings.ReplaceAll(walletAuthUser, "UID", "u2"),
		verifiedUser("u1", "u1"), verifiedUser("u2", "u2"))
}

func TestWalletAuthTables(t *testing.T) {
	d := openTables(t, "00037_wallet_ledger")
	d.reversible(t, "00038_wallet_auth")
	d.names = append(d.names, "wallet_key_versions", "wallet_rekeys", "wallet_users", "wallet_login_credentials", "wallet_fund_passwords", "wallet_totp_factors", "wallet_email_tokens", "wallet_email_changes",
		"wallet_sessions", "wallet_devices", "wallet_security_cooldowns", "wallet_security_events", "wallet_login_guards", "wallet_recoveries", "wallet_recovery_lapses", "wallet_mail_outbox")
	d.users(t)
	fund := `INSERT INTO wallet_fund_passwords(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash) VALUES('issuer',`
	d.run(t,
		fund+"'u1',1,'ARGON2ID',19456,2,1,#salt#,#fund1#)", fund+"'u1',2,'ARGON2ID',19456,2,1,#salt#,#fund2#)",
		"UPDATE wallet_users SET fund_revision=1 WHERE uid='u1'",
		"UPDATE wallet_users SET fund_revision=2,identity_revision=2 WHERE uid='u1'",
		"INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version) VALUES('issuer','f1','u1',~seed1~,1)",
		"UPDATE wallet_totp_factors SET status='ACTIVE',last_step=100 WHERE factor_id='f1'",
		"INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version) VALUES('issuer','f2','u1',~seed2~,1)",
		"INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version) VALUES('issuer','f0','u2',~seed0~,1)",
		"UPDATE wallet_totp_factors SET status='RETIRED' WHERE factor_id='f0'",
		// One link in each state. u1 is at identity revision 2, u2 at 1.
		walletToken+"(#open#,'issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,2,{600}),(#stale#,'issuer','u2','VERIFY_EMAIL',NULL,1,#u2@mail#,1,{600})",
		walletToken+"(#used#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u1@mail#,2,{600}),(#void#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u1@mail#,2,{600})",
		walletToken+"(#late#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u1@mail#,2,clock_timestamp()+interval '500 milliseconds')",
		"UPDATE wallet_email_tokens SET consumed_at='2001-01-01' WHERE token_hash=#used#",
		"UPDATE wallet_email_tokens SET voided_at=now() WHERE token_hash=#void#",
		"INSERT INTO wallet_sessions(session_hash,entity_id,uid,csrf_hash,scope,identity_revision,expires_at) VALUES(#s1#,'issuer','u1',#c1#,'FULL',2,{600}),(#s2#,'issuer','u1',#c2#,'RECOVERY',2,{600})",
		"UPDATE wallet_sessions SET revoked_at='2001-01-01' WHERE session_hash=#s2#",
		"INSERT INTO wallet_devices(device_hash,entity_id,uid,identity_revision,created_at,expires_at) VALUES(#d1#,'issuer','u1',2,'2001-01-01',now()+interval '90 days')",
		"INSERT INTO wallet_email_changes(entity_id,change_id,uid,old_email_hmac_key_version,new_email_hmac_key_version,old_email_hmac,new_email_cipher,new_email_key_version,new_email_hmac,new_email_masked,old_required,identity_revision,expires_at) VALUES('issuer','e1','u1',1,1,#u1@mail#,~next~,1,#next@mail#,'x***@mail.test',true,2,{600})",
		changeLink("u1", "e1", "u1", "2"), changeLink("u1", "e1", "next", "2"),
		"UPDATE wallet_email_changes SET old_confirmed_at=now() WHERE change_id='e1'",
		"INSERT INTO wallet_email_changes(entity_id,change_id,uid,old_email_hmac_key_version,new_email_hmac_key_version,old_email_hmac,new_email_cipher,new_email_key_version,new_email_hmac,new_email_masked,old_required,identity_revision,expires_at) VALUES('issuer','e2','u2',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,1,{600})",
		"UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e2'",
		"INSERT INTO wallet_email_changes(entity_id,change_id,uid,old_email_hmac_key_version,new_email_hmac_key_version,old_email_hmac,new_email_cipher,new_email_key_version,new_email_hmac,new_email_masked,old_required,identity_revision,expires_at) VALUES('issuer','e3','u2',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,1,clock_timestamp()+interval '500 milliseconds')",
		"INSERT INTO wallet_security_cooldowns(entity_id,cooldown_id,uid,reason,hours) VALUES('issuer','c1','u1','EMAIL_CHANGED',24)",
		"INSERT INTO wallet_security_events(entity_id,uid,kind,succeeded,reason_code,request_id,created_at) VALUES('issuer','u1','SIGN_IN',false,'BAD_PASSWORD','r1','2001-01-01'),('issuer',NULL,'SIGN_IN',false,'NO_USER','r2','2001-01-01')",
		"INSERT INTO wallet_login_guards(entity_id,kind,subject_hmac_key_version,subject_hmac,failures,locked_until) VALUES('issuer','EMAIL',1,#u1@mail#,5,{600}),('issuer','EMAIL',1,#u2@mail#,5,clock_timestamp()+interval '500 milliseconds')",
		"INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,fund_revision,identity_revision) VALUES('issuer','r1','u1','LOST_FUND_PASSWORD',2,2)",
		"UPDATE wallet_recoveries SET reviewed_by='third',reviewed_at=now(),review_reason='seen',review_request='q0' WHERE recovery_id='r1'",
		"UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen',review_request='q1' WHERE recovery_id='r1'",
		"INSERT INTO wallet_mail_outbox(entity_id,mail_id,uid,idempotency_key,template,payload_hmac_key_version,payload_hmac,payload_cipher,payload_key_version,max_attempts) VALUES('issuer','m1','u1','k1','mail.verifyEmail',1,#m1#,~m1~,1,2),('issuer','m2','u1','k2','mail.verifyEmail',1,#m2#,~m2~,1,1),('issuer','m3','u1','k3','mail.verifyEmail',1,#m3#,~m3~,1,2),('issuer','m4','u1','k4','mail.verifyEmail',1,#m4#,~m4~,1,2)",
		"UPDATE wallet_mail_outbox SET status='SENDING',attempts=1,lease_owner='w1',lease_until=clock_timestamp()+interval '500 milliseconds' WHERE mail_id='m4'",
		"UPDATE wallet_mail_outbox SET status='SENDING',attempts=1,lease_owner='w1',lease_until={600} WHERE mail_id='m1'",
		"UPDATE wallet_mail_outbox SET status='SENDING',attempts=1,lease_owner='w1',lease_until={600} WHERE mail_id IN ('m2','m3')",
		"UPDATE wallet_mail_outbox SET status='PENDING',lease_owner=NULL,lease_until=NULL WHERE mail_id='m2'",
		"UPDATE wallet_mail_outbox SET status='SENT',lease_owner=NULL,lease_until=NULL WHERE mail_id='m3'",
		// The same worker may extend its own lease.
		"UPDATE wallet_mail_outbox SET lease_until={900} WHERE mail_id='m1'",
		"SELECT pg_sleep(0.55)",
	)
	// The caller's idea of the time is ignored.
	d.run(t, "INSERT INTO wallet_security_cooldowns(entity_id,cooldown_id,uid,reason,hours,created_at) VALUES('issuer','c2','u1','RECOVERY',48,'2001-01-01')")
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(created_at BETWEEN now()-interval '1 minute' AND now()) FROM wallet_security_cooldowns)")
	expect(t, d.b, "(SELECT bool_and(consumed_at>=created_at AND consumed_at<=clock_timestamp()) FROM wallet_email_tokens WHERE consumed_at IS NOT NULL)")

	expect(t, d.b, "(SELECT revoked_at BETWEEN created_at AND clock_timestamp() FROM wallet_sessions WHERE revoked_at IS NOT NULL)")
	expect(t, d.b, "(SELECT bool_and(created_at>now()-interval '1 minute') FROM wallet_security_events) AND (SELECT status_at>created_at FROM wallet_mail_outbox WHERE mail_id='m3')")
	expect(t, d.b, "(SELECT status_at>created_at FROM wallet_totp_factors WHERE factor_id='f1')")

	change := "INSERT INTO wallet_email_changes(entity_id,change_id,uid,old_email_hmac_key_version,new_email_hmac_key_version,old_email_hmac,new_email_cipher,new_email_key_version,new_email_hmac,new_email_masked,old_required,identity_revision,expires_at) VALUES('issuer','e9',"
	session := "INSERT INTO wallet_sessions(session_hash,entity_id,uid,csrf_hash,scope,identity_revision,expires_at) VALUES"
	recovery := "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,fund_revision,identity_revision) VALUES('issuer','r9',"
	mail := "INSERT INTO wallet_mail_outbox(entity_id,mail_id,idempotency_key,template,payload_hmac_key_version,payload_hmac,payload_cipher,payload_key_version,max_attempts) VALUES('issuer',"
	login := "INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash) VALUES('issuer','u1',"
	third := strings.ReplaceAll(walletAuthUser, "UID", "u3")
	disabled := "UPDATE wallet_users SET status='DISABLED',identity_revision=2 WHERE uid='u2';"
	renewed := "UPDATE wallet_email_changes SET status='EXPIRED' WHERE change_id='e3';" + change + "'u2',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,1,{600});"
	d.refuse(t, []refusal{
		{"user without an entity", "23514 wallet_users_entity_id_check", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision,identity_revision) VALUES(' ','u3',~x~,1,1,#x@mail#,'x***@mail.test','en-US',1,1)"},
		{"user without a number", "23514 wallet_users_uid_check", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision,identity_revision) VALUES('issuer',' ',~x~,1,1,#x@mail#,'x***@mail.test','en-US',1,1)"},
		{"user without a revision", "23514 wallet_users_identity_revision_check", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision,identity_revision) VALUES('issuer','u3',~x~,1,1,#x@mail#,'x***@mail.test','en-US',1,0)"},
		{"user email twice", "23505 wallet_users_email", strings.ReplaceAll(strings.Replace(walletAuthUser, "#UID@mail#", "#u1@mail#", 1), "UID", "u3")},
		{"user without credential", "23503 wallet_users_login", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision) VALUES('issuer','u3',~u3~,1,1,#u3@mail#,'x***@mail.test','en-US',1)"},
		{"user email in clear", "23514 wallet_users_email_cipher_check", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision) VALUES('issuer','u3','someone@example.test',1,1,#u3@mail#,'x***@mail.test','en-US',1)"},
		{"user digest length", "23514 wallet_users_email_hmac_check", "INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision) VALUES('issuer','u3',~u3~,1,1,'short','x***@mail.test','en-US',1)"},
		{"user locale", "23514 wallet_users_locale_check", "UPDATE wallet_users SET locale='fr-FR' WHERE uid='u1'"},
		{"user renamed", "LP003", "UPDATE wallet_users SET uid='u9' WHERE uid='u2'"},
		{"user registered earlier", "LP003", "UPDATE wallet_users SET registered_at='2001-01-01' WHERE uid='u2'"},
		{"user deleted", "LP003", "DELETE FROM wallet_users WHERE uid='u2'"},
		{"user verified again", "LP013 was already decided", "UPDATE wallet_users SET email_verified_at=NULL WHERE uid='u2'"},
		{"identity moves back", "LP013", "UPDATE wallet_users SET identity_revision=1 WHERE uid='u1'"},
		{"fund password moves back", "LP013", "UPDATE wallet_users SET fund_revision=1,identity_revision=3 WHERE uid='u1'"},
		{"fund password removed", "LP013", "UPDATE wallet_users SET fund_revision=NULL,identity_revision=3 WHERE uid='u1'"},
		{"new password keeps sessions", "LP013 must end older sessions", login + "2,'ARGON2ID',19456,2,1,#salt#,#login2#); UPDATE wallet_users SET login_revision=2 WHERE uid='u1'"},
		{"new fund password keeps sessions", "LP013 must end older sessions", fund + "'u1',3,'ARGON2ID',19456,2,1,#salt#,#fund3#); UPDATE wallet_users SET fund_revision=3 WHERE uid='u1'"},
		{"email without confirmation", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_hmac=#next@mail#,email_cipher=~next~,identity_revision=3 WHERE uid='u1'"},
		{"email confirmed for an earlier identity", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET identity_revision=3 WHERE uid='u1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_cipher=~next~,identity_revision=4 WHERE uid='u1'"},
		{"email stored as another address", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_cipher=~evil~,identity_revision=3 WHERE uid='u1'"},
		{"email sealed again without a change", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_cipher=~evil~ WHERE uid='u1'"},
		{"email shown as another one", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_masked='y***@mail.test',identity_revision=3 WHERE uid='u1'"},
		{"email shown as the one before", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_cipher=~next~,email_masked='y***@mail.test',identity_revision=3 WHERE uid='u1'"},
		{"email shown in full", "23514 wallet_users_email_masked_check", strings.ReplaceAll(strings.Replace(walletAuthUser, "x***@mail.test", "someone@mail.test", 1), "UID", "u3")},
		{"email shown with two letters", "23514 wallet_users_email_masked_check", strings.ReplaceAll(strings.Replace(walletAuthUser, "x***@mail.test", "xy***@mail.test", 1), "UID", "u3")},
		{"email shown by its length", "23514 wallet_users_email_masked_check", strings.ReplaceAll(strings.Replace(walletAuthUser, "x***@mail.test", "x*****@mail.test", 1), "UID", "u3")},
		{"new address shown in full", "23514 wallet_email_changes_new_email_masked_check", strings.Replace(renewed, "x***@mail.test", "someone@mail.test", 1)},
		{"new address shown differently", "LP003", "UPDATE wallet_email_changes SET new_email_masked='y***@mail.test' WHERE change_id='e1'"},
		{"email digest alone", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_hmac=#evil@mail#,identity_revision=3 WHERE uid='u1'"},
		{"email key alone", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_key_version=2 WHERE uid='u1'"},
		{"email sealed under another key", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_cipher=~next~,email_key_version=2,identity_revision=3 WHERE uid='u1'"},
		{"email under another digest key", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_hmac_key_version=2,email_cipher=~next~,identity_revision=3 WHERE uid='u1'"},
		{"email changed under the key before", "LP013 the new address is not confirmed", "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('wallet_users','email_hmac_key_version',2,'owner','case-1'); UPDATE wallet_users SET email_hmac=#u1@key2#,email_hmac_key_version=2 WHERE uid='u1'; UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#next@mail#,email_hmac_key_version=1,email_cipher=~next~,identity_revision=3 WHERE uid='u1'"},
		{"email with the digest of another address", "LP013 the new address is not confirmed", "UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET email_hmac=#evil@mail#,email_cipher=~next~,identity_revision=3 WHERE uid='u1'"},
		{"digest key relabelled", "LP013 the new address is not confirmed", "UPDATE wallet_users SET email_hmac_key_version=2,identity_revision=3 WHERE uid='u1'"},
		{"digest key relabelled in silence", "LP013 must end older sessions", "UPDATE wallet_users SET email_hmac_key_version=2 WHERE uid='u1'"},
		{"credential rewritten", "LP003", "UPDATE wallet_login_credentials SET password_hash=#other#"},
		{"credential skips a version", "LP013", login + "3,'ARGON2ID',19456,2,1,#salt#,#login3#)"},
		{"credential too weak", "23514 wallet_login_credentials_memory_kib_check", login + "2,'ARGON2ID',64,2,1,#salt#,#login2#)"},
		{"credential in clear", "23514 wallet_login_credentials_password_hash_check", login + "2,'ARGON2ID',19456,2,1,#salt#,'correct horse')"},
		{"fund credential rewritten", "LP003", "DELETE FROM wallet_fund_passwords"},
		{"fund credential skips a version", "LP013", fund + "'u1',4,'ARGON2ID',19456,2,1,#salt#,#fund4#)"},
		{"second active factor", "23505 wallet_totp_one_active", "UPDATE wallet_totp_factors SET status='ACTIVE',last_step=1 WHERE factor_id='f2'"},
		{"second enrolling factor", "23505 wallet_totp_one_enrolling", "INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version) VALUES('issuer','f3','u1',~seed3~,1)"},
		{"factor starts active", "LP013", "INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version,status,last_step) VALUES('issuer','f3','u2',~seed3~,1,'ACTIVE',1)"},
		{"factor active without a code", "23514 wallet_totp_proved", "UPDATE wallet_totp_factors SET status='RETIRED' WHERE factor_id='f1'; UPDATE wallet_totp_factors SET status='ACTIVE' WHERE factor_id='f2'"},
		{"factor reactivated", "LP013", "UPDATE wallet_totp_factors SET status='ENROLLING' WHERE factor_id='f0'"},
		{"factor seed replaced", "LP003", "UPDATE wallet_totp_factors SET secret_cipher=~seed9~ WHERE factor_id='f1'"},
		{"code reused", "LP013 already used", "UPDATE wallet_totp_factors SET last_step=100 WHERE factor_id='f1'"},
		{"older code", "LP013 already used", "UPDATE wallet_totp_factors SET last_step=99 WHERE factor_id='f1'"},
		{"code on a retired factor", "LP013 already used", "UPDATE wallet_totp_factors SET last_step=200 WHERE factor_id='f0'"},
		{"link used twice", "LP013 was already decided", "UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#used#"},
		{"link reopened", "LP013 was already decided", "UPDATE wallet_email_tokens SET voided_at=NULL WHERE token_hash=#void#"},
		{"link used after expiry", "LP015", "UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#late#"},
		{"link voided after use", "23514 wallet_token_end", "UPDATE wallet_email_tokens SET voided_at=now() WHERE token_hash=#used#"},
		{"link used after voiding", "23514 wallet_token_end", "UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#void#"},
		{"link from before a change", "LP013 identity has changed", "UPDATE wallet_users SET identity_revision=2 WHERE uid='u2'; UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#stale#"},
		{"link issued for an old identity", "LP013 identity has changed", walletToken + "(#x#,'issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,1,{600})"},
		{"link moved to another address", "LP003", "UPDATE wallet_email_tokens SET target_email_hmac=#u2@mail# WHERE token_hash=#open#"},
		{"link lives too long", "23514 wallet_token_life", walletToken + "(#x#,'issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,2,{90000})"},
		{"link born expired", "23514 wallet_token_life", walletToken + "(#x#,'issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,2,now())"},
		{"link to the address of another user", "LP014 another address", walletToken + "(#x#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u2@mail#,2,{600})"},
		{"link under another digest key", "LP014 another address", walletToken + "(#x#,'issuer','u1','RESET_PASSWORD',NULL,2,#u1@mail#,2,{600})"},
		{"link for a disabled user", "LP013 is disabled", disabled + walletToken + "(#x#,'issuer','u2','VERIFY_EMAIL',NULL,1,#u2@mail#,2,{600})"},
		{"session for a disabled user", "LP013 is disabled", disabled + session + "(#s3#,'issuer','u2',#c3#,'FULL',2,{600})"},
		{"user disabled with live sessions", "LP013 must end older sessions", "UPDATE wallet_users SET status='DISABLED' WHERE uid='u2'"},
		{"user enabled in silence", "LP013 must end older sessions", disabled + "UPDATE wallet_users SET status='ACTIVE' WHERE uid='u2'"},
		{"user born with a verified address", "LP013 nobody has verified", strings.Replace(strings.Replace(third, "locale,login_revision)", "locale,login_revision,email_verified_at)", 1), "'en-US',1)", "'en-US',1,now())", 1)},
		{"address verified without a link", "LP013 nobody has verified", third + ";UPDATE wallet_users SET email_verified_at=now() WHERE uid='u3'"},
		{"address verified with a link nobody opened", "LP013 nobody has verified", third + ";" + strings.Replace(verifiedUser("u3", "u3"), "UPDATE wallet_email_tokens SET consumed_at", "UPDATE wallet_email_tokens SET voided_at", 1)},
		{"address verified with a link for something else", "LP013 nobody has verified", third + ";" + strings.Replace(verifiedUser("u3", "u3"), "VERIFY_EMAIL", "RECOVERY", 1)},
		{"address verified with the link of an earlier identity", "LP013 nobody has verified", third + ";" + strings.Replace(verifiedUser("u3", "u3"), "UPDATE wallet_users SET email_verified_at=now()", "UPDATE wallet_users SET identity_revision=2 WHERE uid='u3'; UPDATE wallet_users SET email_verified_at=now()", 1)},
		{"link without its subject", "23514 wallet_token_subject", walletToken + "(#x#,'issuer','u1','VERIFY_BENEFICIARY',NULL,1,#u1@mail#,2,{600})"},
		{"link in clear", "23514 wallet_email_tokens_token_hash_check", walletToken + "('clear-token','issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,2,{600})"},
		{"device in clear", "23514 wallet_devices_device_hash_check", "INSERT INTO wallet_devices(device_hash,entity_id,uid,identity_revision,expires_at) VALUES('clear','issuer','u1',2,{600})"},
		{"device known for ever", "23514 wallet_device_life", "INSERT INTO wallet_devices(device_hash,entity_id,uid,identity_revision,expires_at) VALUES(#d2#,'issuer','u1',2,now()+interval '181 days')"},
		{"device of an old identity", "LP013", "INSERT INTO wallet_devices(device_hash,entity_id,uid,identity_revision,expires_at) VALUES(#d2#,'issuer','u1',1,{600})"},
		{"device kept longer", "LP003", "UPDATE wallet_devices SET expires_at=now()+interval '100 days'"},
		{"device erased", "LP003", "DELETE FROM wallet_devices"},
		{"session revived", "LP013 was already decided", "UPDATE wallet_sessions SET revoked_at=NULL WHERE session_hash=#s2#"},
		{"session extended", "LP003", "UPDATE wallet_sessions SET expires_at={900} WHERE session_hash=#s1#"},
		{"session promoted", "LP003", "UPDATE wallet_sessions SET scope='FULL' WHERE session_hash=#s2#"},
		{"session for an old identity", "LP013 identity has changed", session + "(#s3#,'issuer','u1',#c3#,'FULL',1,{600})"},
		{"session reuses its secret", "23514 wallet_session_secrets", session + "(#s3#,'issuer','u1',#s3#,'FULL',2,{600})"},
		{"session born expired", "23514 wallet_session_life", session + "(#s3#,'issuer','u1',#c3#,'FULL',2,now())"},
		{"session without an end", "23514 wallet_session_life", session + "(#s3#,'issuer','u1',#c3#,'FULL',2,'infinity')"},
		{"session in clear", "23514 wallet_sessions_session_hash_check", session + "('clear','issuer','u1',#c3#,'FULL',2,{600})"},
		{"csrf in clear", "23514 wallet_sessions_csrf_hash_check", session + "(#s3#,'issuer','u1','clear','FULL',2,{600})"},
		{"address change one sided", "23514 wallet_email_change_confirmed", "UPDATE wallet_email_changes SET status='COMPLETED' WHERE change_id='e1'"},
		{"address change without the old owner", "23514 wallet_email_change_confirmed", renewed + changeLink("u2", "e9", "next", "1") + "; UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e9'"},
		{"new address without its link", "LP014 no used link", renewed + "UPDATE wallet_email_changes SET new_confirmed_at=now() WHERE change_id='e9'"},
		{"old address without its link", "LP014 no used link", renewed + "UPDATE wallet_email_changes SET old_confirmed_at=now() WHERE change_id='e9'"},
		{"new address with the link of the old one", "LP014 no used link", renewed + changeLink("u2", "e9", "u2", "1") + "; UPDATE wallet_email_changes SET new_confirmed_at=now() WHERE change_id='e9'"},
		{"old address with the link of the new one", "LP014 no used link", renewed + changeLink("u2", "e9", "next", "1") + "; UPDATE wallet_email_changes SET old_confirmed_at=now() WHERE change_id='e9'"},
		{"new address with a link nobody opened", "LP014 no used link", renewed + walletToken + "(#x#,'issuer','u2','CHANGE_EMAIL','e9',1,#next@mail#,1,{600}); UPDATE wallet_email_changes SET new_confirmed_at=now() WHERE change_id='e9'"},
		{"change link for a third address", "LP014 another address", renewed + walletToken + "(#x#,'issuer','u2','CHANGE_EMAIL','e9',1,#evil@mail#,1,{600})"},
		{"change link under another digest key", "LP014 another address", renewed + walletToken + "(#x#,'issuer','u2','CHANGE_EMAIL','e9',2,#next@mail#,1,{600})"},
		{"change link for a closed change", "LP014 another address", walletToken + "(#x#,'issuer','u2','CHANGE_EMAIL','e2',1,#next@mail#,1,{600})"},
		{"change link for the change of another user", "LP014 another address", walletToken + "(#x#,'issuer','u2','CHANGE_EMAIL','e1',1,#next@mail#,1,{600})"},
		{"address change confirmed again", "LP013 was already decided", "UPDATE wallet_email_changes SET old_confirmed_at=now() WHERE change_id='e1'"},
		{"new address confirmed again", "LP013 was already decided", "UPDATE wallet_email_changes SET new_confirmed_at=now() WHERE change_id='e1'; UPDATE wallet_email_changes SET new_confirmed_at=NULL WHERE change_id='e1'"},
		{"address change for an old identity", "LP013 identity has changed", "UPDATE wallet_email_changes SET status='EXPIRED' WHERE change_id='e3';" + change + "'u2',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,9,{600})"},
		{"address change reopened", "LP013 cannot move", "UPDATE wallet_email_changes SET status='PENDING' WHERE change_id='e2'"},
		{"address change after expiry", "LP015", "UPDATE wallet_email_changes SET new_confirmed_at=now() WHERE change_id='e3'"},
		{"address change born expired", "23514 wallet_email_change_life", "UPDATE wallet_email_changes SET status='EXPIRED' WHERE change_id='e3';" + change + "'u2',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,1,now())"},
		{"address change redirected", "LP003", "UPDATE wallet_email_changes SET new_email_hmac=#evil@mail# WHERE change_id='e1'"},
		{"second address change", "23505 wallet_email_change_pending", change + "'u1',1,1,#u1@mail#,~next~,1,#other@mail#,'x***@mail.test',true,2,{600})"},
		{"address change to the same", "23514 wallet_email_change_differs", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',1,1,#u1@mail#,~next~,1,#u1@mail#,'x***@mail.test',true,2,{600})"},
		{"address change under two digest keys", "23514 wallet_email_change_differs", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',1,2,#u1@mail#,~next~,1,#next@mail#,'x***@mail.test',true,2,{600})"},
		{"address change under a foreign digest key", "LP014 the old address", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',2,2,#u1@mail#,~next~,1,#next@mail#,'x***@mail.test',true,2,{600})"},
		{"address change from another user's address", "LP014 the old address", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',1,1,#u2@mail#,~next~,1,#next@mail#,'x***@mail.test',true,2,{600})"},
		{"address change from another address", "LP014 the old address", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',1,1,#evil@mail#,~next~,1,#next@mail#,'x***@mail.test',true,2,{600})"},
		{"address change skips the old owner", "LP014", "UPDATE wallet_email_changes SET status='CANCELLED' WHERE change_id='e1';" + change + "'u1',1,1,#u1@mail#,~next~,1,#next@mail#,'x***@mail.test',false,2,{600})"},
		{"address change after a new password", "LP013 identity has changed", "UPDATE wallet_users SET identity_revision=3 WHERE uid='u1'; UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'"},
		{"cooldown shortened", "LP003", "UPDATE wallet_security_cooldowns SET hours=24"},
		{"cooldown too short", "23514 wallet_security_cooldowns_hours_check", "INSERT INTO wallet_security_cooldowns(entity_id,cooldown_id,uid,reason,hours) VALUES('issuer','c9','u1','RECOVERY',1)"},
		{"security event erased", "LP003", "DELETE FROM wallet_security_events"},
		{"lock lifted early", "LP013 still running", "UPDATE wallet_login_guards SET failures=0,locked_until=NULL"},
		{"lock shortened", "LP013 still running", "UPDATE wallet_login_guards SET locked_until={5}"},
		{"guard erased", "LP003", "DELETE FROM wallet_login_guards"},
		{"recovery by one person", "23514 wallet_recovery_two_people", "UPDATE wallet_recoveries SET status='APPROVED',decided_by='first',decided_at=now(),reason='seen' WHERE recovery_id='r1'"},
		{"recovery refused without a reason", "23514 wallet_recovery_reason", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now() WHERE recovery_id='r1'"},
		{"recovery approved without a reason", "23514 wallet_recovery_reason", "UPDATE wallet_recoveries SET status='APPROVED',decided_by='second',decided_at=now() WHERE recovery_id='r1'"},
		{"recovery reviewed without a reason", "23514 wallet_recovery_review", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; " + recovery + "'u1','LOST_FUND_PASSWORD',NULL,2,2); UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_request='q1' WHERE recovery_id='r9'"},
		{"recovery reviewer in another spelling", "23514 wallet_recoveries_decided_by_check", "UPDATE wallet_recoveries SET status='APPROVED',decided_by='First',decided_at=now(),reason='seen' WHERE recovery_id='r1'"},
		{"recovery reviewed by the system", "23514 wallet_recoveries_reviewed_by_check", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; " + recovery + "'u1','LOST_FUND_PASSWORD',NULL,2,2); UPDATE wallet_recoveries SET reviewed_by='system:first',reviewed_at=now(),review_reason='seen',review_request='q1' WHERE recovery_id='r9'"},
		{"recovery reason of the reviewer replaced", "LP013 was already decided", "UPDATE wallet_recoveries SET review_reason='other' WHERE recovery_id='r1'"},
		{"recovery approved after a week", "23514 wallet_recovery_in_time", "SET LOCAL session_replication_role=replica; UPDATE wallet_recoveries SET created_at=now()-interval '168 hours',status='APPROVED',decided_by='second',decided_at=now(),reason='seen' WHERE recovery_id='r1'"},
		{"recovery decided by nobody", "23514 wallet_recovery_decision", "UPDATE wallet_recoveries SET status='REJECTED',reason='no' WHERE recovery_id='r1'"},
		{"recovery reviewer replaced", "LP013 was already decided", "UPDATE wallet_recoveries SET reviewed_by='third' WHERE recovery_id='r1'"},
		{"recovery reviewed without a request", "23514 wallet_recovery_review", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; " + recovery + "'u1','LOST_FUND_PASSWORD',NULL,2,2); UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen' WHERE recovery_id='r9'"},
		{"recovery compared without documents", "23514 wallet_recovery_compared", "UPDATE wallet_recoveries SET review_application='app1',review_version=1,review_approvals=1,review_request='q2' WHERE recovery_id='r1'"},
		{"recovery agreement replaced by the decision", "LP013 was already decided", "UPDATE wallet_recoveries SET reviewed_by='third',review_request='q2',status='APPROVED',decided_by='second',decided_at=now(),reason='seen' WHERE recovery_id='r1'"},
		{"recovery agreement replaced afterwards", "LP013 was already decided", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no' WHERE recovery_id='r1'; UPDATE wallet_recoveries SET reviewed_by='third',review_request='q2' WHERE recovery_id='r1'"},
		{"recovery lapse written by hand", "LP003 write its history", "INSERT INTO wallet_recovery_lapses(entity_id,review_request,recovery_id,reviewed_by,reviewed_at,review_reason) VALUES('issuer','q3','r1','first',now(),'seen')"},
		{"recovery lapse rewritten", "LP003", "UPDATE wallet_recovery_lapses SET review_reason='other'"},
		{"recovery agreement with a number used before", "23505 wallet_recovery_lapses_pkey", "UPDATE wallet_recoveries SET reviewed_by='third',review_request='q0' WHERE recovery_id='r1'; UPDATE wallet_recoveries SET reviewed_by='first',review_request='q4' WHERE recovery_id='r1'"},
		{"recovery reviewed without a time", "23514 wallet_recovery_review", fund + "'u2',1,'ARGON2ID',19456,2,1,#salt#,#fund1#);" + recovery + "'u2','LOST_FUND_PASSWORD',NULL,1,1); UPDATE wallet_recoveries SET reviewed_by='first',review_reason='seen',review_request='q1' WHERE recovery_id='r9'"},
		{"recovery moved to another user", "LP003", "UPDATE wallet_recoveries SET uid='u2'"},
		{"recovery starts approved", "LP013 cannot start", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,fund_revision,identity_revision,status,reviewed_by,reviewed_at,decided_by,decided_at) VALUES('issuer','r9','u1','LOST_FUND_PASSWORD',2,2,'APPROVED','first',now(),'second',now())"},
		{"recovery reopened", "LP013 cannot move", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; UPDATE wallet_recoveries SET status='PENDING_REVIEW'"},
		{"recovery decided by someone else", "LP013 was already decided", "UPDATE wallet_recoveries SET status='REJECTED',decided_by='second',decided_at=now(),reason='no'; UPDATE wallet_recoveries SET decided_by='other'"},
		{"recovery after a new password", "LP013 identity has changed", "UPDATE wallet_users SET identity_revision=3 WHERE uid='u1'; UPDATE wallet_recoveries SET status='APPROVED',decided_by='second',decided_at=now(),reason='seen'"},
		{"recovery for an old identity", "LP013 identity has changed", recovery + "'u2','LOST_TOTP','a1',NULL,9)"},
		{"recovery of nobody", "23503 wallet_recoveries_entity_id_uid_fkey", recovery + "'u9','LOST_TOTP','a1',NULL,1)"},
		{"second recovery", "23505 wallet_recovery_pending", recovery + "'u1','LOST_FUND_PASSWORD',NULL,2,2)"},
		{"recovery without its document", "23514 wallet_recovery_evidence", recovery + "'u2','LOST_TOTP',NULL,NULL,1)"},
		{"recovery without its password", "23514 wallet_recovery_evidence", recovery + "'u1','LOST_FUND_PASSWORD',NULL,NULL,2)"},
		{"recovery with a password beside its document", "23514 wallet_recovery_evidence", recovery + "'u1','LOST_TOTP','a1',2,2)"},
		{"recovery with another user's password", "23503", recovery + "'u2','LOST_FUND_PASSWORD',NULL,2,1)"},
		{"mail queued twice", "23505 wallet_mail_once", mail + "'m9','k1','mail.verifyEmail',1,#m1#,~m1~,1,2)"},
		{"mail in clear", "23514 wallet_mail_outbox_payload_cipher_check", mail + "'m9','k9','mail.verifyEmail',1,#m9#,'clear text',1,2)"},
		{"mail for a malformed entity", "23514 wallet_mail_outbox_entity_id_check", strings.Replace(mail, "'issuer'", "' '", 1) + "'m9','k9','mail.verifyEmail',1,#m9#,~m9~,1,2)"},
		{"mail claimed by nobody", "23514 wallet_mail_outbox_lease_owner_check", mail + "'m9','k9','mail.verifyEmail',1,#m9#,~m9~,1,2); UPDATE wallet_mail_outbox SET status='SENDING',attempts=1,lease_owner=' ',lease_until={600} WHERE mail_id='m9'"},
		{"event digest without its key", "23514 wallet_event_digest_keys", "INSERT INTO wallet_security_events(entity_id,kind,succeeded,request_id,email_hmac) VALUES('issuer','SIGN_IN',false,'r3',#x@mail#)"},
		{"event address without its key", "23514 wallet_event_digest_keys", "INSERT INTO wallet_security_events(entity_id,kind,succeeded,request_id,ip_hmac) VALUES('issuer','SIGN_IN',false,'r3',#ip#)"},
		{"event for a malformed entity", "23514 wallet_security_events_entity_id_check", "INSERT INTO wallet_security_events(entity_id,kind,succeeded,request_id) VALUES(' ','SIGN_IN',false,'r3')"},
		{"mail rewritten", "LP003", "UPDATE wallet_mail_outbox SET payload_cipher=~evil~ WHERE mail_id='m1'"},
		{"mail without a limit", "23514 wallet_mail_outbox_max_attempts_check", mail + "'m9','k9','mail.verifyEmail',1,#m9#,~m9~,1,99)"},
		{"mail claimed twice", "LP013 another worker", "UPDATE wallet_mail_outbox SET lease_owner='w2',attempts=2 WHERE mail_id='m1'"},
		{"mail taken over in silence", "LP013 another worker", "UPDATE wallet_mail_outbox SET lease_owner='w2' WHERE mail_id='m1'"},
		{"mail counted again by its worker", "LP013 another worker", "UPDATE wallet_mail_outbox SET attempts=2 WHERE mail_id='m1'"},
		{"mail claimed until yesterday", "LP013 another worker", "UPDATE wallet_mail_outbox SET attempts=2,lease_owner='w2',lease_until=now()-interval '1 day' WHERE mail_id='m4'"},
		{"mail claim uncounted", "LP013 another worker", "UPDATE wallet_mail_outbox SET status='SENDING',lease_owner='w2',lease_until={600} WHERE mail_id='m2'"},
		{"mail attempts reset", "LP013 counts as an attempt", "UPDATE wallet_mail_outbox SET attempts=0 WHERE mail_id='m2'"},
		{"mail tried too often", "23514 wallet_mail_attempts", "UPDATE wallet_mail_outbox SET status='SENDING',attempts=2,lease_owner='w2',lease_until={600} WHERE mail_id='m2'"},
		{"mail claimed without a lease", "23514 wallet_mail_lease", "UPDATE wallet_mail_outbox SET status='FAILED' WHERE mail_id='m1'"},
		{"mail sent again", "LP013 cannot move", "UPDATE wallet_mail_outbox SET status='PENDING' WHERE mail_id='m3'"},
	})
	d.rekey(t, "wallet_users", "wallet_email_tokens", "wallet_email_changes", "wallet_login_guards", "wallet_mail_outbox")
	d.refuse(t, []refusal{
		{"key change written by hand", "LP003 write its history", "INSERT INTO wallet_rekeys(table_name,row_key,old_versions,new_versions) VALUES('wallet_users','{}','{}','{}')"},
		{"key change rewritten", "LP003", "UPDATE wallet_rekeys SET new_versions='{}'"},
		{"registered key rewritten", "LP003", "UPDATE wallet_key_versions SET key_version=9 WHERE table_name='wallet_users' AND key_column='email_hmac_key_version'"},
		{"registered key erased", "LP003", "DELETE FROM wallet_key_versions"},
		{"registered key opened again", "LP013 was already decided", "UPDATE wallet_key_versions SET closed_at=now(); UPDATE wallet_key_versions SET closed_at=NULL"},
	})
	d.run(t, "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference,registered_at) VALUES('wallet_users','email_hmac_key_version',3,'owner','case-2','2001-01-01')",
		"UPDATE wallet_key_versions SET closed_at='2001-01-01' WHERE key_version=2")
	expect(t, d.b, "(SELECT bool_and(registered_at>now()-interval '10 minutes' AND (closed_at IS NULL)=(key_version=3) AND coalesce(closed_at>=registered_at,true)) FROM wallet_key_versions)")
	// Another key takes the place of a key, in every column that it changes.
	for name, c := range map[string][2]string{
		"no key before":        {`{"a_cipher":"x","a_key_version":null}`, `{"a_cipher":"y","a_key_version":2}`},
		"no key at all":        {`{"a_cipher":"x","a_key_version":null,"b_cipher":"x","b_key_version":1}`, `{"a_cipher":"y","a_key_version":null,"b_cipher":"y","b_key_version":2}`},
		"no key after":         {`{"a_hmac":"x","a_hmac_key_version":1}`, `{"a_hmac":"y","a_hmac_key_version":null}`},
		"value from nothing":   {`{"a_cipher":null,"a_key_version":1}`, `{"a_cipher":"y","a_key_version":2}`},
		"nothing from a value": {`{"a_hmac":"x","a_hmac_key_version":1}`, `{"a_hmac":null,"a_hmac_key_version":2}`},
	} {
		var rotates bool
		requireOK(t, d.a.QueryRow(t.Context(), "SELECT wallet_rotates($1,$2)", c[0], c[1]).Scan(&rotates))
		if rotates {
			t.Error("took for another key:", name)
		}
	}
	// Only the digest moves on. The entry names the key that changed.
	d.run(t, "UPDATE wallet_users SET email_hmac=#u2@key3#,email_hmac_key_version=email_hmac_key_version+1 WHERE uid='u2'")
	expect(t, d.b, "(SELECT (old_versions,new_versions)=('{\"email_hmac_key_version\":2}','{\"email_hmac_key_version\":3}') FROM wallet_rekeys ORDER BY rekey_id DESC LIMIT 1)")
	t.Run("malformed", func(t *testing.T) {
		d.malformed(t, "identity_revision attachment_id attempts", d.names[len(d.names)-15:]...)
	})
	t.Run("downgrade", func(t *testing.T) {
		d.keeps(t, "00038_wallet_auth", "wallet_key_versions", "wallet_rekeys", "wallet_users", "wallet_login_credentials", "wallet_fund_passwords", "wallet_totp_factors", "wallet_email_tokens", "wallet_email_changes",
			"wallet_sessions", "wallet_devices", "wallet_security_cooldowns", "wallet_security_events", "wallet_login_guards", "wallet_recoveries", "wallet_recovery_lapses", "wallet_mail_outbox")
	})

	// The permitted path still works after all those refusals, and an address
	// change that was open goes on under the next key.
	d.run(t,
		"UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e1'; UPDATE wallet_users SET (email_hmac,email_hmac_key_version,email_cipher,email_key_version)=(SELECT new_email_hmac,new_email_hmac_key_version,new_email_cipher,new_email_key_version FROM wallet_email_changes WHERE change_id='e1'),email_verified_at=NULL,identity_revision=3 WHERE uid='u1'")
	expect(t, d.b, "(SELECT email_verified_at IS NULL FROM wallet_users WHERE uid='u1')")
	d.run(t, verifiedUser("u1", "u1-next"),
		login+"2,'ARGON2ID',19456,2,1,#salt#,#login2#); UPDATE wallet_users SET login_revision=2,identity_revision=4 WHERE uid='u1'",
		"UPDATE wallet_recoveries SET status='REJECTED',decided_by='first',decided_at=now(),reason='unreadable'",
		recovery+"'u1','LOST_FUND_PASSWORD',NULL,2,4); UPDATE wallet_recoveries SET reviewed_by='first',reviewed_at=now(),review_reason='seen',review_request='q1' WHERE recovery_id='r9'",
		"UPDATE wallet_recoveries SET status='APPROVED',decided_by='second',decided_at=now(),reason='seen' WHERE recovery_id='r9'",
		// Another worker takes over once the lease is over, and a change that can no
		// longer be finished is closed.
		"UPDATE wallet_mail_outbox SET attempts=2,lease_owner='w2',lease_until={600} WHERE mail_id='m4'",
		"UPDATE wallet_users SET identity_revision=2 WHERE uid='u2'; UPDATE wallet_email_changes SET status='EXPIRED' WHERE change_id='e3'",
		"UPDATE wallet_login_guards SET failures=0,locked_until=NULL WHERE locked_until<now()",
		// An address that was never verified does not have to agree.
		strings.ReplaceAll(walletAuthUser, "UID", "u3"),
		change+"'u3',1,1,#u3@mail#,~other~,1,#other@mail#,'x***@mail.test',false,1,{600});"+changeLink("u3", "e9", "other", "1")+"; UPDATE wallet_email_changes SET new_confirmed_at=now(),status='COMPLETED' WHERE change_id='e9'",
	)
	d.refuse(t, []refusal{{"login password moves back", "LP013 older revision", "UPDATE wallet_users SET login_revision=1,identity_revision=5 WHERE uid='u1'"}})
}

func TestWalletEmailCase(t *testing.T) {
	d := openTables(t, "00038_wallet_auth")
	register := func(uid, email string) error {
		digest, err := authn.EmailDigest(bytes.Repeat([]byte{7}, 32), email)
		requireOK(t, err)
		return pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), walletSQL("INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision) VALUES('issuer',$1,~x~,1,1,$2,'x***@mail.test','en-US',1)"), uid, digest); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), walletSQL("INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash) VALUES('issuer',$1,1,'ARGON2ID',19456,2,1,#salt#,#pw#)"), uid)
			return err
		})
	}
	requireOK(t, register("u1", "Person@Example.test"))
	for _, again := range []string{"Person@Example.test", "person@example.test", "PERSON@EXAMPLE.TEST"} {
		if err := register("u2", again); !refusedBy(err, "23505 wallet_users_email") {
			t.Fatal("the same mailbox registered twice", again, err)
		}
	}
	requireOK(t, register("u2", "person2@example.test"))
	expect(t, d.b, "(SELECT count(*)=2 FROM wallet_users) AND (SELECT count(*)=2 FROM wallet_login_credentials)")
}

func TestWalletAuthRaces(t *testing.T) {
	d := openTables(t, "00038_wallet_auth")
	d.users(t)
	d.run(t, walletToken+"(#one#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u1@mail#,1,{600}),(#two#,'issuer','u1','VERIFY_EMAIL',NULL,1,#u1@mail#,1,{600}),(#reset#,'issuer','u1','RESET_PASSWORD',NULL,1,#u1@mail#,1,{600})",
		"INSERT INTO wallet_totp_factors(entity_id,factor_id,uid,secret_cipher,secret_key_version) VALUES('issuer','f1','u1',~seed~,1)",
		"UPDATE wallet_totp_factors SET status='ACTIVE',last_step=100 WHERE factor_id='f1'")
	step := "UPDATE wallet_totp_factors SET last_step=101 WHERE factor_id='f1'"
	d.onlyOne(t, step, step, "LP013 already used")
	d.onlyOne(t, strings.Replace(step, "101", "102", 1), strings.Replace(step, "101", "102", 1)+" AND last_step<102", "")
	use := "UPDATE wallet_email_tokens SET consumed_at=now() WHERE token_hash=#one#"
	d.onlyOne(t, use, use, "LP013 was already decided")
	d.onlyOne(t, strings.Replace(use, "#one#", "#two#", 1), "UPDATE wallet_email_tokens SET voided_at=now() WHERE token_hash=#two#", "23514 wallet_token_end")
	// A password change and an older link meet on the user row.
	d.onlyOne(t, "UPDATE wallet_users SET identity_revision=2 WHERE uid='u1'", strings.Replace(use, "#one#", "#reset#", 1), "LP013 identity has changed")
	expect(t, d.b, "(SELECT count(*)=2 FROM wallet_email_tokens WHERE consumed_at IS NOT NULL AND token_hash IN (sha256('one'),sha256('two'),sha256('reset'))) AND (SELECT last_step=102 FROM wallet_totp_factors)")
}
