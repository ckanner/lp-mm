package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	sqlNote    = regexp.MustCompile(`--[^\n]*`)
	sqlText    = regexp.MustCompile(`'[^']*'`)
	sqlTarget  = regexp.MustCompile(`(?i)\b(?:UPDATE(?: ONLY)?|INSERT INTO)\s+(?:public\.)?(\w+)(?:\s+(?:AS\s+)?\w+)??\s*(\bSET\b|\()`)
	sqlSet     = regexp.MustCompile(`(?i)\bSET\b`)
	sqlUpdate  = regexp.MustCompile(`(?i)\bDO UPDATE\s+SET\b`)
	sqlColumns = regexp.MustCompile(`^\s*(?:(\w+)|\(([\w\s,]+)\))\s*=`)
	sqlNext    = regexp.MustCompile(`(?i)^(?:FROM|WHERE|RETURNING)\b`)
	grantLine  = regexp.MustCompile(`GRANT UPDATE\(([^)]*)\) ON (\w+) TO lpmm_app`)
	ownerLine  = regexp.MustCompile(`REVOKE INSERT(?:,UPDATE)? ON (\w+) FROM lpmm_app`)
	walletName = regexp.MustCompile(`^(?:wallet|kyc|channel|withdraw)_`)
)

// assigned lists the columns before the equals signs of what follows SET. What it
// cannot read is an error: nobody would check the rights to that column.
func assigned(sql string) (columns []string, err error) {
	depth, start := 0, 0
	take := func(end int) {
		m := sqlColumns.FindStringSubmatch(sql[start:end])
		if m == nil {
			err = errors.Join(err, fmt.Errorf("unknown assignment %q", sql[start:end]))
			return
		}
		for name := range strings.SplitSeq(m[1]+m[2], ",") {
			columns = append(columns, strings.TrimSpace(name))
		}
		start = end + 1
	}
	for i, c := range sql {
		switch {
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			take(i)
		}
		if depth < 0 || c == ';' || depth == 0 && i > 0 && strings.ContainsRune(" \n)", rune(sql[i-1])) && sqlNext.MatchString(sql[i:]) {
			take(i)
			return columns, err
		}
	}
	take(len(sql))
	return columns, err
}

// updates finds the columns that a file of queries changes, by table. Every SET has
// to belong to a table that it knows.
func updates(sql string) (map[string][]string, error) {
	sql = sqlText.ReplaceAllString(sqlNote.ReplaceAllString(sql, ""), "''")
	found := map[string][]string{}
	var failed error
	for statement := range strings.SplitSeq(sql, ";") {
		targets := sqlTarget.FindAllStringSubmatchIndex(statement, -1)
		left := len(sqlSet.FindAllString(statement, -1))
		for i, at := range targets {
			table, end := statement[at[2]:at[3]], len(statement)
			if i+1 < len(targets) {
				end = targets[i+1][0]
			}
			from := at[5]
			if statement[at[4]:at[5]] == "(" { // An insertion changes a row only after a conflict.
				again := sqlUpdate.FindStringIndex(statement[from:end])
				if again == nil {
					continue
				}
				from += again[1]
			}
			columns, err := assigned(statement[from:])
			found[table], failed = append(found[table], columns...), errors.Join(failed, err)
			left--
		}
		if left != 0 {
			failed = errors.Join(failed, fmt.Errorf("%d SET without a table in %q", left, statement))
		}
	}
	return found, failed
}

func TestUpdatedColumns(t *testing.T) {
	for sql, want := range map[string]string{
		"UPDATE wallet_a SET one = 1, two = coalesce(x, 'a, b = c'), three = (SELECT y FROM z WHERE q = 1) WHERE four = 4":               "one two three",
		"-- UPDATE wallet_a SET no = 1\nUPDATE wallet_a AS a SET one = $1\nFROM b WHERE a.x = b.x":                                       "one",
		"WITH u AS (UPDATE wallet_a a SET one = 1, two = 2) SELECT three = 3":                                                            "one two",
		"INSERT INTO wallet_a (x, y) VALUES (1, 2) ON CONFLICT (x) DO UPDATE SET one = excluded.y, (two, three) = (1, 2) RETURNING four": "one two three",
		"UPDATE ONLY wallet_a SET (one,two) = (SELECT 1, 2), three = 3 RETURNING four":                                                   "one two three",
		"INSERT INTO wallet_a (x) VALUES (1); INSERT INTO wallet_a AS o (y) SELECT 1 ON CONFLICT DO NOTHING":                             "",
		"SELECT 1 FROM wallet_a FOR UPDATE": "",
	} {
		found, err := updates(sql)
		if got := strings.Join(found["wallet_a"], " "); got != want || err != nil {
			t.Errorf("%s: %q %v", sql, got, err)
		}
	}
	// Each of these would change a column, and nobody would have said so.
	for _, sql := range []string{
		`UPDATE wallet_a SET "one" = 1`,
		"UPDATE wallet_a SET one = 1, two[1] = 2 WHERE three = 3",
		"UPDATE wallet_a SET a.one = 1",
		`UPDATE wallet_a SET ("one", two) = (1, 2)`,
		"INSERT INTO wallet_a (x) VALUES (1) ON CONFLICT (x) DO UPDATE SET (one, two[1]) = (1, 2)",
		`UPDATE "wallet_a" SET one = 1`,
		"UPDATE wallet_a * SET one = 1",
		"MERGE INTO wallet_a USING b ON true WHEN MATCHED THEN UPDATE SET one = 1",
	} {
		if found, err := updates(sql); err == nil {
			t.Errorf("%s: not read and not said %v", sql, found)
		}
	}
}

// What the service role may not even append to is the owner's alone, and a right to
// one column of it is enough to refuse the start.
func TestOwnerTables(t *testing.T) {
	tables := ownerLine.FindAllStringSubmatch(walletGrant, -1)
	if len(tables) != 3 {
		t.Fatal("tables of the owner", tables)
	}
	for _, m := range tables {
		if !strings.Contains(walletPrivileges, "NOT has_any_column_privilege('lpmm_app','public."+m[1]+"','INSERT,UPDATE')") {
			t.Error("a right to one column would go unnoticed:", m[1])
		}
	}
}

// Every column that a query changes is one that the service role may change. A
// database says so as well, but only where the statement is run under that role.
func TestServiceMayUpdate(t *testing.T) {
	granted := map[string][]string{}
	for _, m := range grantLine.FindAllStringSubmatch(walletGrant, -1) {
		for name := range strings.SplitSeq(m[1], ",") {
			granted[m[2]] = append(granted[m[2]], strings.TrimSpace(name))
		}
	}
	files, err := filepath.Glob("../../db/queries/*.sql")
	if err != nil || len(files) < 20 || len(granted) < 25 {
		t.Fatal(len(files), len(granted), err)
	}
	tables, columns := map[string]bool{}, 0
	for _, file := range files {
		sql, err := os.ReadFile(file) //nolint:gosec // The queries of this repository.
		if err != nil {
			t.Fatal(err)
		}
		found, err := updates(string(sql))
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(file), err)
		}
		for table, names := range found {
			// The register of keys belongs to the owner alone.
			if !walletName.MatchString(table) || table == "wallet_key_versions" {
				continue
			}
			tables[table] = true
			for _, name := range names {
				if columns++; !slices.Contains(granted[table], name) {
					t.Errorf("%s changes %s.%s, which the service role may not", filepath.Base(file), table, name)
				}
			}
		}
	}
	if len(tables) < 20 || columns < 200 {
		t.Error("some statements were not read", len(tables), columns)
	}
}
