package db

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestMigrations(t *testing.T) {
	scripts, err := Migrations()
	if err != nil || len(scripts) < 44 || scripts[43].Name != "00044_hedge_endings.sql" || scripts[42].Name != "00043_wallet_recon.sql" || scripts[41].Name != "00042_wallet_convert.sql" || scripts[40].Name != "00041_wallet_cashflows.sql" || scripts[36].Name != "00037_wallet_ledger.sql" || scripts[35].Name != "00036_position_lots.sql" || scripts[34].Name != "00035_venue_windows.sql" {
		t.Fatal("embedded history incomplete", err)
	}
	for _, s := range scripts {
		if strings.Contains(s.Up, "-- +goose Down") || len(s.Digest) != 64 {
			t.Fatal(s.Name)
		}
	}
	base := "migrations/00001_first.sql"
	ok := []byte("-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 2;")
	for _, bad := range []fstest.MapFS{
		{},
		{"migrations/00002_next.sql": {Data: ok}},
		{base + "/nested": {Data: ok}},
		{base: {Data: []byte("-- +goose Down\n-- +goose Up")}},
		{base: {Data: []byte("-- +goose Up\n-- +goose Down")}},
	} {
		if _, err = read(bad); err == nil {
			t.Fatalf("bad migration accepted %v", bad)
		}
	}
}
