package books

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"strings"
	"testing"
)

func TestSafeCSV(t *testing.T) {
	x := Balance{OpenOut: text("3"), Kind: "ACCOUNT", LedgerKey: "0000000000000000001234567890123456789", Category: "FEE",
		Used: text("1"), Venue: "\t=1,+2,\"danger\"\r\n@malicious", Party: "+1", Currency: "USD", Amount: "-9007199254740993.123456789012345678"}
	out := CSV("org", "2026-01-01T00:00:00.000Z", "UTC", "balances", []Balance{x})
	digest := sha256.Sum256(out.Data)
	if out.Rows != 1 || out.Filename != "lp-mm-balances.csv" || out.ContentType != "text/csv; charset=utf-8" ||
		!bytes.HasPrefix(out.Data, []byte("\ufeff")) || out.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatal(out)
	}
	records, err := csv.NewReader(bytes.NewReader(out.Data[3:])).ReadAll()
	if err != nil || len(records) != 2 || len(records[1]) != 23 || records[1][5] != "'"+x.LedgerKey ||
		records[1][10] != "'"+x.Amount || records[1][7] != "'"+x.Party || records[1][12] != "" {
		t.Fatal(records, err)
	}
	for _, cell := range records[1] {
		if cell != "" && (!strings.HasPrefix(cell, "'") || strings.ContainsAny(cell, "\t\n\r")) {
			t.Fatal(cell)
		}
	}
}
