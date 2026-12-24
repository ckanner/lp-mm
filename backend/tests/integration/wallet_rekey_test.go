//go:build integration

package integration

import (
	"errors"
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
		// With another value and version, and what stays the same.
		change, rest, digest, sealed := []string{}, "to_jsonb(r)", "", ""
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
			change = append(change, next, key+"="+key+"+1")
			rest += "-'" + c + "'-'" + key + "'"
		}
		set, clock := strings.Join(change, ","), ""
		requireOK(t, d.a.QueryRow(ctx, "SELECT min(attname) FROM pg_attribute WHERE attrelid=$1::regclass AND atttypid='timestamptz'::regtype AND attnotnull", table).Scan(&clock))
		read := func() (out string) {
			t.Helper()
			requireOK(t, d.b.QueryRow(ctx, "SELECT jsonb_agg("+rest+" ORDER BY "+rest+")::text FROM "+table+" r").Scan(&out))
			return out
		}
		before, all := read(), d.facts(t)
		one := " WHERE ctid=(SELECT min(ctid) FROM " + table + ")"
		bad := map[string]string{
			"digest without its version": digest + "=sha256(" + digest + ")",
			"version without its digest": digest + "_key_version=" + digest + "_key_version+1",
			"version repeated":           strings.Replace(set, digest+"_key_version+1", digest+"_key_version", 1),
			"version goes back":          strings.Replace(set, digest+"_key_version+1", digest+"_key_version-1", 1),
			"another customer with it":   set + ",entity_id='other'",
			"another time with it":       set + "," + clock + "=" + clock + "-interval '1 hour'",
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
		if sealed != "" && table != "wallet_users" {
			key := strings.TrimSuffix(sealed, "_cipher") + "_key_version"
			bad["sealed value alone"] = sealed + "=" + sealed + "||'\\x01'," + key + "=" + key + "+1"
		}
		for name, sql := range bad {
			err := d.try(ctx, d.a, "UPDATE "+table+" SET "+sql+one)
			var e *pgconn.PgError
			if !errors.As(err, &e) || e.Code != "LP003" && e.Code != "LP013" {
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
		expect(t, d.b, "(SELECT count(*)=(SELECT count(*) FROM "+table+") AND bool_and((old_versions->>'"+digest+"_key_version')::int+1=(new_versions->>'"+digest+"_key_version')::int AND recorded_at>now()-interval '10 minutes') FROM wallet_rekeys WHERE table_name='"+table+"')"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k WHERE table_name='"+table+"' AND NOT EXISTS (SELECT FROM "+table+" r WHERE to_jsonb(r)@>k.row_key AND to_jsonb(r)@>k.new_versions))"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k,jsonb_object_keys(old_versions||new_versions) c WHERE c NOT LIKE '%_key_version')"+
			" AND NOT EXISTS (SELECT FROM wallet_rekeys k WHERE table_name='"+table+"' AND (SELECT count(*) FROM jsonb_object_keys(row_key))<>(SELECT indnkeyatts FROM pg_index WHERE indrelid='"+table+"'::regclass AND indisprimary))")
	}
	if len(tables) == 0 {
		t.Fatal("nothing to change")
	}
}
