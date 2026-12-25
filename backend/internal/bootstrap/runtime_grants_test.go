package bootstrap

import (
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
	sqlTarget  = regexp.MustCompile(`(?i)\b(?:UPDATE(?: ONLY)?|INSERT INTO)\s+(?:public\.)?(\w+)(?:\s+(?:AS\s+)?\w+)?\s*(\bSET\b|\()`)
	sqlUpdate  = regexp.MustCompile(`(?i)\bDO UPDATE\s+SET\b`)
	sqlColumns = regexp.MustCompile(`^\s*(?:(\w+)|\(([\w\s,]+)\))\s*=`)
	sqlNext    = regexp.MustCompile(`(?i)^(?:FROM|WHERE|RETURNING)\b`)
	grantLine  = regexp.MustCompile(`GRANT UPDATE\(([^)]*)\) ON (\w+) TO lpmm_app`)
	walletName = regexp.MustCompile(`^(?:wallet|kyc|channel|withdraw)_`)
)

// assigned lists the columns before the equals signs of what follows SET.
func assigned(sql string) (columns []string) {
	depth, start := 0, 0
	take := func(end int) {
		if m := sqlColumns.FindStringSubmatch(sql[start:end]); m != nil {
			for name := range strings.SplitSeq(m[1]+m[2], ",") {
				columns = append(columns, strings.TrimSpace(name))
			}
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
			return columns
		}
	}
	take(len(sql))
	return columns
}

// updates finds the columns that a file of queries changes, by table.
func updates(sql string) map[string][]string {
	sql = sqlText.ReplaceAllString(sqlNote.ReplaceAllString(sql, ""), "''")
	found := map[string][]string{}
	for statement := range strings.SplitSeq(sql, ";") {
		targets := sqlTarget.FindAllStringSubmatchIndex(statement, -1)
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
			found[table] = append(found[table], assigned(statement[from:])...)
		}
	}
	return found
}

func TestUpdatedColumns(t *testing.T) {
	for sql, want := range map[string]string{
		"UPDATE wallet_a SET one = 1, two = coalesce(x, 'a, b = c'), three = (SELECT y FROM z WHERE q = 1) WHERE four = 4":               "one two three",
		"-- UPDATE wallet_a SET no = 1\nUPDATE wallet_a AS a SET one = $1\nFROM b WHERE a.x = b.x":                                       "one",
		"WITH u AS (UPDATE wallet_a a SET one = 1, two = 2) SELECT three = 3":                                                            "one two",
		"INSERT INTO wallet_a (x, y) VALUES (1, 2) ON CONFLICT (x) DO UPDATE SET one = excluded.y, (two, three) = (1, 2) RETURNING four": "one two three",
		"INSERT INTO wallet_a (x) VALUES (1); INSERT INTO wallet_a AS o (y) SELECT 1 ON CONFLICT DO NOTHING":                             "",
		"SELECT 1 FROM wallet_a FOR UPDATE": "",
	} {
		if got := strings.Join(updates(sql)["wallet_a"], " "); got != want {
			t.Errorf("%s: %q", sql, got)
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
		for table, names := range updates(string(sql)) {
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
