//go:build !simulation

package bootstrap

import (
	"bytes"
	"errors"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// A release has no book to take away.
func withoutBook(*testing.T) {}

func TestReleaseHasNothingSimulated(t *testing.T) {
	if syntheticMode() || syntheticName() != "" || syntheticStock() != [2]string{} || market.SyntheticOrigin != "" {
		t.Fatal("a release knows a simulated venue")
	}
	if b := localBook(3, 9, time.Unix(1000, 0)); !reflect.DeepEqual(b, market.Snapshot{}) {
		t.Fatal("a price is compiled into the program", b)
	}
	for _, s := range balances() {
		if s.Available.Sign() != 0 {
			t.Fatal("a balance is compiled into the program", s)
		}
	}
	if reflect.TypeFor[simulatedSites]().NumField()+reflect.TypeFor[simulatedInput]().NumField() != 0 {
		t.Fatal("the sites keep room for a simulated venue")
	}
	if name := venueName("binance"); name != "公开盘口（无账户）" {
		t.Fatal(name)
	}
}

// The seed neither prepares a recipient nor imports a payment.
func TestReleaseSeedHasNoRehearsal(t *testing.T) {
	x := localExample(t)
	before := slices.Clone(x.directory)
	if err := x.prepareRehearsal(); err != nil || len(x.directory) != len(before) {
		t.Fatal("prepared a rehearsal", err, len(x.directory))
	}
	s := &seedTrace{t: t}
	if err := x.rehearse(t.Context(), s, time.Now()); err != nil || len(s.order) != 0 {
		t.Fatal("imported a payment nobody made", err, s.order)
	}
	for _, p := range x.directory {
		if p.Action() == "RECIPIENT_MANAGE" {
			t.Fatal("a recipient is compiled into the program")
		}
	}
}

// Every way to a simulated venue ends before a listener, a file or a database.
func TestReleaseRefusesSimulation(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	if err := Run(t.Context(), Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081", LocalDemo: true}); err != errSimulation || out.Len() != 0 {
		t.Fatal("a release started the demo", err, out.String())
	}
	r := runtimeFixture(t)
	d := &runtimeTrial{}
	r.Market = synthetic
	for _, action := range []string{"worker", "serve"} {
		if r.Action = action; r.start(t.Context(), d.dependencies(), nil) != errSimulation || r.valid(nil) {
			t.Fatal("a release accepted the synthetic market", action)
		}
	}
	// Even a worker assembled for it stops at its first job, with no price given.
	trace := &seedTrace{t: t}
	db := &persistentDB{revision: 19, btc: "1.5", usdt: "100000"}
	s := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}}
	s.trading = postgres.New(db)
	cfg := persistentExample(t)
	cfg.Action, cfg.Market = "serve", synthetic
	err := s.start(t.Context(), cfg, func(string, string) (net.Listener, error) { t.Error("bound"); return nil, errStep })
	if !errors.Is(err, errSimulation) || len(trace.books) != 0 || len(trace.stocks) != 0 {
		t.Fatal("a simulated worker ran", err, trace.order)
	}
}
