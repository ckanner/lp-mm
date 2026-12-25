//go:build integration

package integration

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The digests of these tables move to the next key in whatever state their rows
// are, and nothing else moves with them. Every row leaves an entry.
func (d *walletTables) rekey(t *testing.T, tables ...string) {
	t.Helper()
	ctx := t.Context()
	for _, table := range tables {
		rows, err := d.a.Query(ctx, "SELECT attname FROM pg_attribute WHERE attrelid=$1::regclass AND attnum>0 AND attname ~ '_(hmac|cipher)$' ORDER BY attname DESC", table)
		requireOK(t, err)
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		requireOK(t, err)
		rows, err = d.a.Query(ctx, "SELECT attname FROM pg_attribute WHERE attrelid=$1::regclass AND attnum>0 AND attname ~ '_(hmac|cipher)$' AND NOT attnotnull", table)
		requireOK(t, err)
		optional, err := pgx.CollectRows(rows, pgx.RowTo[string])
		requireOK(t, err)
		// With another value and version, and what stays the same.
		change, keys, rest, digest, sealed, lead := []string{}, []string{}, "to_jsonb(r)", "", "", ""
		moves := map[string]string{}
		for _, c := range columns {
			key, next := c+"_key_version", c+"=sha256("+c+")"
			if short, ok := strings.CutSuffix(c, "_cipher"); ok {
				key, next = short+"_key_version", c+"="+c+"||'\\x01'"
				if sealed == "" {
					sealed = c
				}
			} else {
				digest = c
			}
			// The last one that every row has speaks for it: a digest, wherever there is one.
			if lead == "" || !slices.Contains(optional, c) {
				lead = key
			}
			moves[c] = "," + next + "," + key + "=" + key + "+1"
			change, keys = append(change, next, key+"="+key+"+1"), append(keys, key)
			rest += "-'" + c + "'-'" + key + "'"
		}
		// Without a digest it is one that every row has, if there is one.
		for _, c := range columns {
			if digest == "" && !slices.Contains(optional, c) {
				lead = strings.TrimSuffix(c, "_cipher") + "_key_version"
			}
		}
		set, clock := strings.Join(change, ","), ""
		requireOK(t, d.a.QueryRow(ctx, "SELECT min(attname) FROM pg_attribute WHERE attrelid=$1::regclass AND atttypid='timestamptz'::regtype AND attnotnull", table).Scan(&clock))
		read := func() (out string) {
			t.Helper()
			requireOK(t, d.b.QueryRow(ctx, "SELECT jsonb_agg("+rest+" ORDER BY "+rest+")::text FROM "+table+" r").Scan(&out))
			return out
		}
		// Without an open entry of the owner for just this column the service could
		// give the row another content and call it a new key.
		move := "UPDATE " + table + " SET " + set
		register := "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) "
		each := register + "SELECT DISTINCT '" + table + "',k,(to_jsonb(r)->>k)::int+1,'owner','case-1' FROM " + table + " r,jsonb_object_keys(to_jsonb(r)) k WHERE k LIKE '%\\_key\\_version' AND to_jsonb(r)->k<>'null' AND k=ANY('{" + strings.Join(keys, ",") + "}')"
		unregistered := map[string]string{
			"key that nobody registered": "",
			"key of another table":       strings.Replace(each, "'"+table+"'", "'wallet_other'", 1) + ";",
			"key of another column":      strings.Replace(each, ",k,", ",'other_key_version',", 1) + ";",
			"key after the next":         strings.Replace(each, "+1,", "+2,", 1) + ";",
			"key that was closed":        each + ";UPDATE wallet_key_versions SET closed_at=now() WHERE closed_at IS NULL;",
		}
		if len(keys) > 1 {
			unregistered["one key of two"] = each + " AND k<>'" + keys[0] + "';"
		}
		for name, first := range unregistered {
			if err := d.try(ctx, d.a, first+move); !refusedBy(err, "LP013 not registered") {
				t.Errorf("%s: %s was not refused: %v", table, name, err)
			}
		}
		d.run(t, each)
		before, all := read(), d.facts(t)
		whole := lead + " IS NOT NULL"
		if sealed != "" {
			whole += " AND " + sealed + " IS NOT NULL"
		}
		one := " WHERE ctid=(SELECT min(ctid) FROM " + table + " WHERE " + whole + ")"
		bad := map[string]string{
			"version alone":            lead + "=" + lead + "+1",
			"version repeated":         strings.Replace(set, lead+"+1", lead, 1),
			"version goes back":        strings.Replace(set, lead+"+1", lead+"-1", 1),
			"another customer with it": set + ",entity_id='other'",
			"another time with it":     set + "," + clock + "=" + clock + "-interval '1 hour'",
		}
		if digest != "" {
			bad["digest without its version"] = digest + "=sha256(" + digest + ")"
		}
		if table == "channel_webhook_events" {
			bad["another customer with it"] = set + ",provider='other'"
		}
		if table == "wallet_users" {
			bad["another state with it"] = set + ",locale='zh-CN'"
		}
		if sealed != "" {
			bad["sealed value under the old key"] = strings.Replace(set, strings.TrimSuffix(sealed, "_cipher")+"_key_version+1", strings.TrimSuffix(sealed, "_cipher")+"_key_version", 1)
		}
		// Where the row has no digest, this is the change of its key.
		if sealed != "" && digest != "" {
			key := strings.TrimSuffix(sealed, "_cipher") + "_key_version"
			bad["sealed value alone"] = sealed + "=" + sealed + "||'\\x01'," + key + "=" + key + "+1"
		}
		for name, sql := range bad {
			bad[name] = sql + one
		}
		// What a row does not have cannot get another key, and none loses what it has.
		for _, c := range optional {
			key := strings.TrimSuffix(c, "_cipher") + "_key_version"
			rest := strings.TrimPrefix(strings.Replace(","+set, moves[c], "", 1), ",")
			added := c + "=decode(repeat('00',60),'hex')," + key + "=(SELECT max(" + key + ")+1 FROM " + table + ")"
			empty, full := " WHERE ctid=(SELECT min(ctid) FROM "+table+" WHERE "+c+" IS NULL)", " WHERE ctid=(SELECT min(ctid) FROM "+table+" WHERE "+c+" IS NOT NULL)"
			if table == "channel_cases" { // Until its end another rule refuses it.
				empty = strings.Replace(empty, " IS NULL)", " IS NULL AND status='CLOSED')", 1)
			}
			bad["new "+c], bad["lost "+c] = added+empty, c+"=NULL,"+key+"=NULL"+full
			// The payer may be reported later.
			if table == "channel_transfers" {
				delete(bad, "new "+c)
			}
			if rest != "" {
				bad["new "+c+" with another key"], bad["lost "+c+" with another key"] = rest+","+added+empty, rest+","+c+"=NULL,"+key+"=NULL"+full
			}
		}
		for name, sql := range bad {
			err := d.try(ctx, d.a, "UPDATE "+table+" SET "+sql)
			var e *pgconn.PgError
			if !errors.As(err, &e) || e.Code != "LP003" && e.Code != "LP013" && e.ConstraintName != "kyc_pair_decision" {
				t.Errorf("%s: %s was not refused: %v", table, name, err)
			}
		}
		if d.facts(t) != all {
			t.Fatal("a refused key left something behind")
		}
		tag, err := d.a.Exec(ctx, "UPDATE "+table+" SET "+set)
		requireOK(t, err)
		if tag.RowsAffected() == 0 || read() != before {
			t.Fatal("no row, or more than the key of it, changed in", table)
		}
		expect(t, d.b, "(SELECT count(*)=(SELECT count("+lead+") FROM "+table+") AND bool_and((old_versions->>'"+lead+"')::int+1=(new_versions->>'"+lead+"')::int AND recorded_at>now()-interval '10 minutes') FROM wallet_rekeys WHERE table_name='"+table+"')"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k WHERE table_name='"+table+"' AND NOT EXISTS (SELECT FROM "+table+" r WHERE to_jsonb(r)@>k.row_key AND to_jsonb(r)@>k.new_versions))"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k,jsonb_object_keys(old_versions||new_versions) c WHERE c NOT LIKE '%_key_version')"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k WHERE table_name='"+table+"' AND (SELECT count(*) FROM jsonb_object_keys(row_key))<>(SELECT indnkeyatts FROM pg_index WHERE indrelid='"+table+"'::regclass AND indisprimary))")
	}
	if len(tables) == 0 {
		t.Fatal("nothing to change")
	}
}
