//go:build integration && connected

package integration

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Use a private, one-use root, and pin the leaf separately in Chromium.
// Never modify the machine's trust store or suppress certificate checks.
func connectedCertificate(t *testing.T, dir string) tls.Certificate {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireOK(t, e)
	now := time.Now()
	root := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	root.Subject.CommonName = "LP-MM temporary integration root"
	ca, e := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	requireOK(t, e)
	leaf, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireOK(t, e)
	profile := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: root.NotBefore, NotAfter: root.NotAfter, DNSNames: []string{"platform.localhost", "ops.localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, profile, root, &leaf.PublicKey, key)
	requireOK(t, e)
	encoded, e := x509.MarshalPKCS8PrivateKey(leaf)
	requireOK(t, e)
	for file, block := range map[string]pem.Block{"ca": {Type: "CERTIFICATE", Bytes: ca}, "crt": {Type: "CERTIFICATE", Bytes: der}, "key": {Type: "PRIVATE KEY", Bytes: encoded}} {
		requireOK(t, os.WriteFile(filepath.Join(dir, file), pem.EncodeToMemory(&block), 0600))
	}
	cert, e := tls.LoadX509KeyPair(filepath.Join(dir, "crt"), filepath.Join(dir, "key"))
	requireOK(t, e)
	return cert
}

func connectedUsers(t *testing.T, d *database, dir string, other ...id.Account) *password.Vault {
	t.Helper()
	return connectedUsersWithOperator(t, d, dir, nil, other...)
}

// A limited operator replaces the default finance profile before enrollment.
// Do not grant the ordinary console permissions to a scoped approval journey.
func connectedUsersWithOperator(t *testing.T, d *database, dir string, operator *id.Profile, other ...id.Account) *password.Vault {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	vault, e := password.New(key, 4)
	requireOK(t, e)
	client := id.Account{ID: "client", Name: "示例客户"}
	profiles := []id.Profile{
		{Organization: "issuer", Principal: "buyer", Account: "client", Role: id.Customer, Accounts: []id.Account{client}},
		{Organization: "issuer", Principal: "viewer", Account: "client", Role: id.CustomerReader, Accounts: []id.Account{client}},
		{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: []id.Account{client, {ID: "internal", Name: "内部账户", Internal: true}}, Grants: []string{"RISK_READ"}},
		consoleAdmin(),
		{Organization: "issuer", Principal: "observer", Role: id.OpsReader, Grants: []string{"CONFIG_READ", "RISK_READ", "CASH_READ", "RECON_READ", "EXTERNAL_READ", "SETTLEMENT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}},
		{Organization: "issuer", Principal: "candidate", Account: "client", Role: id.CustomerReader, Accounts: []id.Account{client}},
	}
	for _, a := range other {
		profiles = append(profiles, id.Profile{Organization: "issuer", Principal: "buyer-" + a.ID, Account: a.ID, Role: id.Customer, Accounts: []id.Account{a}})
	}
	users := map[string]any{}
	for _, p := range profiles {
		if p.Role == id.Operator && operator != nil {
			p = *operator
		} else if p.Surface() == id.Operations {
			p.Grants = append(p.Grants, "OPS_CONTEXT", "STAFF_READ", "AUDIT_READ", "HEALTH_READ", "REGISTRY_READ", "BENEFICIARY_READ", "CHECKS_READ", "BALANCE_READ", "JOURNAL_READ")
			if p.Role == id.Operator {
				p.Grants = append(p.Grants, "STAFF_ADMIN", "RULE_MANAGE", "HALT", "RESUME_RISK", "RESUME_SENDING", ops.ResourceID("issuer", "SHORT_BAND", "", "", "BTC/USDT"), ops.ResourceID("issuer", "SCHEDULE", "", "", "BTC/USDT@alpha@demo"), "HEALTH_DETAIL", "ACCOUNT_MANAGE", "DICTIONARY_MANAGE", "EXTERNAL_MANAGE", "BANK_REVEAL", "RECIPIENT_MANAGE", "BALANCE_EXPORT", "RECON_BANK", "RECON_VERIFY")
			}
		}
		f := authFixture{database: d, request: id.Request{Surface: id.Operations, Organization: "issuer", RequestID: rand.Text(), Address: "127.0.0.1"}}
		pass, seed := rand.Text(), make([]byte, 32)
		rand.Read(seed)
		credential, e := vault.Enroll(p.Organization, p.Principal, pass, seed)
		requireOK(t, e)
		enabled := p.Principal != "candidate"
		requireOK(t, f.update(t, postgres.IdentityChange{Profile: p, Enabled: enabled, Credential: credential}))
		if enabled {
			slot := string(p.Role)
			if p.Role == id.Customer && p.Account != client.ID {
				slot = p.Account
			}
			if _, exists := users[slot]; exists {
				t.Fatal("duplicate browser identity")
			}
			users[slot] = map[string]any{"username": p.Principal, "password": pass, "secret": seed}
		}
	}
	consoleSubject(t, d, id.Profile{Organization: "issuer", Principal: "assistant1", Role: id.OpsReader}, false)
	raw, e := json.Marshal(map[string]any{"users": users, "party": "client", "internalAccount": "internal", "pair": "BTC/USDT", "quantity": "0.05"})
	requireOK(t, e)
	requireOK(t, os.WriteFile(filepath.Join(dir, "users"), raw, 0600))
	return vault
}

func connectedInputs(t *testing.T, d *database, second bool) desk.Inputs {
	t.Helper()
	s, p := configureOrders(t, d)
	opsCashAccounts(t, d)
	houseLimit := "100000"
	if second {
		// At the same ask, the other customer pays 20 bps and the house
		// pays 5 bps. Neither can use the first customer's 10 bps line.
		p.GlobalBPS = "20"
		connectedSubject(t, d, s, p, "second", "other", "50000")
		p.GlobalBPS = "5"
		// 0.05 BTC fits this limit, but the customer's 0.1 and 0.2 tiers do not.
		houseLimit = "5000"
	}
	connectedSubject(t, d, s, p, "internal", "house", houseLimit)
	return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
}

func connectedSubject(t *testing.T, d *database, s orders.Scope, p orders.Policy, party, ledger, limit string) {
	t.Helper()
	ctx := t.Context()
	s.Institution, s.Subject, p.ClientAccount = party, party, ledger
	for _, currency := range []string{"BTC", "USDT"} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: ledger + "-suspense", Category: "CLIENT", Owner: party, Subaccount: "UNALLOCATED", Currency: currency})).check(t, nil, false)
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: ledger, Category: "CLIENT", Owner: party, Subaccount: "trade", Currency: currency})).check(t, nil, false)
	}
	apply(ctx, d.a, limitsFor(party, 0, credit(limit))).check(t, nil, false)
	apply(ctx, d.a, limitsFor(party, 0, grant("BTC"))).check(t, nil, false)
	k := catalog.Key{Entity: "issuer", Institution: party, Pair: "BTC/USDT"}
	product := catalog.Product{Enabled: true, PrecisionSet: true, Spot: k.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true}, Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	apply(ctx, d.a, instrumentWrite(k, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, tradingRule(s, k.Pair, p, 0)).check(t, nil, false)
}

func connectedStore(t *testing.T, d *database) *postgres.Store {
	return connectedProtected(t, d, nil)
}
func connectedBoard(t *testing.T, d *database) *boardBench {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	k, e := registry.NewProtector("fixture", key)
	clear(key)
	requireOK(t, e)
	return enrollBoard(t, d, orders.Scope{}, k, "")
}

func connectedDirectory(t *testing.T, d *database) *postgres.Store {
	t.Helper()
	b := connectedBoard(t, d)
	for _, v := range [][3]string{{"CHANNEL", "BITCOIN", "CHAIN"}, {"CHANNEL", "ETHEREUM", "CHAIN"}, {"CURRENCY", "EUR", ""}} {
		b.save(t, registry.DictionaryChange{Edit: regEdit("code-" + v[1]), Kind: v[0], Code: v[1], Name: v[1], ChannelType: v[2]})
	}
	b.save(t, regBank())
	requireOK(t, b.importPolicy(t, b.approval))
	connectedMovements(t, b)
	return connectedProtected(t, d, b.key)
}
func connectedMovements(t *testing.T, b *boardBench) {
	t.Helper()
	ctx := t.Context()
	d := paymentBench{registryBench: b.registryBench}
	d.op.Grants = append(d.op.Grants, "CASH_READ", "CASH_REGISTER", "CASH_REVERSE", "JOURNAL_READ")
	target := registry.RecipientChange{Edit: regEdit("add-chain-wallet"), ID: "wallet", OwnerKind: "CUSTOMER", Party: "client", Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN", Address: "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"}
	d.save(t, target)
	fingerprint, e := registry.TargetProof("issuer", nil, target)
	requireOK(t, e)
	for _, spec := range [][6]string{
		{"RECEIPT", "in", "payment", "USDT", "ETHEREUM", "3503.5"},
		{"DELIVERY", "out", "delivery", "BTC", "BITCOIN", "-0.05"},
	} {
		kind, side, proof, currency, chain, qty := spec[0], spec[1], spec[2], spec[3], spec[4], spec[5]
		var account string
		requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='alpha-demo' AND currency=$1", currency).Scan(&account))
		leg := mv.Leg{LegID: side, Proof: proof, ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: account, Channel: chain, Network: chain, Currency: currency, Amount: qty}
		var receiver string
		if side == "in" {
			leg.Source = "user-credit"
			leg.Reference = strings.Repeat("a", 64)
		} else {
			leg.RecipientID, leg.RecipientVersion, receiver = target.ID, "1", fingerprint
			leg.Reference = strings.Repeat("b", 64)
		}
		v := mv.Verification{Entity: "issuer", Kind: kind, Party: "client", Verifier: "auditor", Legs: []mv.Evidence{{Leg: leg, Counter: "suspense", TargetRef: receiver, OccurredAt: d.paymentAt(t)}}}
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	}
	// Exercise an independent reversal, never an instruction to transfer funds.
	accounts, e := regBank().Accounts("issuer")
	requireOK(t, e)
	d.bank = accounts[0].LedgerKey
	deposit, v := d.inbound(t, "DEPOSIT", "prior-security", "1")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	original := d.submit(t, d.confirmed(t, deposit), "")
	apply(ctx, d.a, paymentApproval(original.Journal.ID, "confirm-correction")).check(t, nil, false)
}

func connectedProtected(t *testing.T, d *database, k *registry.Protector) *postgres.Store {
	t.Helper()
	cfg, e := pgxpool.ParseConfig(os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, e)
	cfg.ConnConfig = d.cfg.Copy()
	cfg.MaxConns = 5
	pool, e := pgxpool.NewWithConfig(t.Context(), cfg)
	requireOK(t, e)
	t.Cleanup(pool.Close)
	requireOK(t, pool.Ping(t.Context()))
	return postgres.NewProtected(pool, k)
}

// OB13: the only venue endpoint is a disposable, read-only loopback probe.
// Drop the second connection before sending headers. The monitor must observe
// the resulting EOF, not a scripted HTTP error or a synthetic console reply.
func connectedHealth(t *testing.T, store *postgres.Store) func() {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	requireOK(t, err)
	var probes atomic.Int32
	venue := &http.Server{ReadHeaderTimeout: 2 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if probes.Add(1) == 2 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	done := make(chan error, 1)
	go func() { done <- venue.Serve(ln) }()
	t.Cleanup(func() {
		if err := venue.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		if probes.Load() != 3 {
			t.Error("expected exactly three venue probes")
		}
	})
	client := &http.Client{
		Timeout:       2 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true}, // no proxy or retry on a reused connection
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil)
	requireOK(t, err)
	sample := func() {
		if probes.Load() >= 3 {
			return
		}
		resp, err := client.Do(req.Clone(t.Context()))
		state := "ONLINE"
		switch {
		case errors.Is(err, io.EOF):
			state = "DISCONNECTED"
		case err != nil:
			t.Error(err)
			return
		default:
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Error("unexpected venue probe status")
				return
			}
		}
		at := time.Now().UTC()
		if !store.ObserveSystem("issuer", "binance-trade", ops.Signal{State: state, At: at, Until: at.Add(3 * time.Minute)}) {
			t.Error("health observation rejected")
		}
	}
	sample()
	return sample
}

type connectedApplication interface {
	Run(context.Context, id.Request, id.Rules, authn.Ticket, desk.Input) (desk.Output, error)
}

func connectedServer(t *testing.T, site id.Surface, cert tls.Certificate, vault *password.Vault, store *postgres.Store, app connectedApplication, afterHealth ...func()) string {
	t.Helper()
	ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})
	requireOK(t, e)
	t.Cleanup(func() { _ = ln.Close() })
	makeServer, origin := httpapi.Platform, "https://platform.localhost:5173"
	if site == id.Operations {
		makeServer, origin = httpapi.Operations, "https://ops.localhost:5174"
	}
	h := makeServer(ln)
	rules := id.Rules{Failures: 3, LoginPerMinute: 100, UserPerSecond: 100, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}
	auth := authn.Service{Repository: store, Verifier: vault, Rules: rules}
	b := httpapi.Browser{Site: site, Origin: origin, Organization: "issuer", Rules: rules}
	requireOK(t, (httpapi.Sessions{Browser: b, Login: auth.Login, Lookup: store.Session}).Bind(h))
	if site == id.Platform {
		requireOK(t, (httpapi.Trading{Browser: b, Run: app.Run}).Bind(h))
	} else {
		run := func(ctx context.Context, r id.Request, rules id.Rules, ticket authn.Ticket, in ops.Request) (any, error) {
			out, err := store.RunOperations(ctx, r, rules, ticket, in)
			// Advance only after an authorized read has committed. The browser
			// receives the untouched snapshot while the next signal is ready.
			if err == nil && in.Query.Resource == "health" {
				for _, sample := range afterHealth {
					sample()
				}
			}
			return out, err
		}
		requireOK(t, (httpapi.OpsConsole{Browser: b, Run: run}).Bind(h))
	}
	done := make(chan error, 1)
	go func() { done <- h.Run() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Error(err)
			_ = ln.Close()
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("listener did not stop")
		}
	})
	return "https://" + ln.Addr().String()
}

func connectedSender(t *testing.T, store *postgres.Store) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	gate := hedge.NewGate("issuer", "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, store))
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		defer gate.Revoke()
		for {
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-tick.C:
				if err := gate.Sync(ctx, store); err != nil {
					if ctx.Err() != nil {
						err = nil
					}
					done <- err
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// The isolated venue has a book and external snapshots but no order outlet.
// Keep publishing real observations through the same adapters as the desk.
// A slow browser must not depend on extending the production freshness limit.
func connectedFeed(t *testing.T, store *postgres.Store, inputs desk.Inputs) {
	t.Helper()
	src := market.Source{Venue: "alpha", Pair: "BTC/USDT"}
	book := market.Snapshot{Origin: market.SyntheticOrigin, Peg: evenPeg(t, time.Now()), Source: src, Session: inputs.Live[src], Version: 1,
		Bids: []market.Level{{Price: units(t, "69990"), Quantity: units(t, "1000000")}},
		Asks: []market.Level{
			{Price: units(t, "70000"), Quantity: units(t, "0.05")},
			{Price: units(t, "70039.96"), Quantity: units(t, "0.05")},
			{Price: units(t, "70079.96"), Quantity: units(t, "1")},
		}}
	var balances []postgres.Stock
	for _, asset := range []string{"BTC", "ETH", "USDT"} {
		qty := "2"
		if asset == "USDT" {
			qty = "200000"
		}
		balances = append(balances, postgres.Stock{Entity: "issuer", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: asset, Available: units(t, qty)})
	}
	ctx, cancel := context.WithCancel(t.Context())
	refresh := func() error {
		book.At = time.Now().UTC().Truncate(time.Microsecond)
		err := store.WithinFacts(ctx, func(f *postgres.Facts) error {
			for _, s := range balances {
				s.Observed, s.Expires = book.At, book.At.Add(time.Minute)
				if _, err := f.ObserveStock(ctx, s, book.Version); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		book.Version++
		return store.PublishBook(ctx, book)
	}
	if err := refresh(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-tick.C:
				if err := refresh(); err != nil {
					if ctx.Err() != nil {
						err = nil
					}
					done <- err
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func connectedDatabase(t *testing.T) *database {
	t.Helper()
	if os.Getenv("DEBUG") != "" || os.Getenv("PWDEBUG") != "" {
		t.Fatal("turn off debug logging for private fixtures")
	}
	d := openDatabase(t)
	// Exercise the exact combined migration set, not a subset per feature.
	paths, e := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, e)
	if len(paths) < 44 || filepath.Base(paths[0]) != "00001_facts.sql" ||
		filepath.Base(paths[34]) != "00035_venue_windows.sql" || filepath.Base(paths[35]) != "00036_position_lots.sql" ||
		filepath.Base(paths[36]) != "00037_wallet_ledger.sql" || filepath.Base(paths[40]) != "00041_wallet_cashflows.sql" ||
		filepath.Base(paths[41]) != "00042_wallet_convert.sql" || filepath.Base(paths[42]) != "00043_wallet_recon.sql" ||
		filepath.Base(paths[43]) != "00044_hedge_endings.sql" {
		t.Fatal("migration set incomplete")
	}
	for _, p := range paths[1:] {
		extendSchema(t, d, strings.TrimSuffix(filepath.Base(p), ".sql"))
	}
	return d
}

func TestConnectedDesk(t *testing.T) {
	d := connectedDatabase(t)
	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	vault := connectedUsers(t, d, dir)
	inputs := connectedInputs(t, d, false)
	boardCapture(t, d, "connected-cut")
	trading, control, ops := connectedStore(t, d), connectedStore(t, d), connectedDirectory(t, d)
	app := postgres.Desk{Trading: trading, Control: control, Snapshot: func(entity string) desk.Inputs {
		if entity != "issuer" {
			return desk.Inputs{}
		}
		return inputs
	}}
	connectedSender(t, connectedStore(t, d))
	connectedFeed(t, connectedStore(t, d), inputs)
	hlog.SetOutput(io.Discard)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	platformURL := connectedServer(t, id.Platform, cert, vault, trading, app)
	opsURL := connectedServer(t, id.Operations, cert, vault, ops, postgres.Desk{}, connectedHealth(t, ops))
	connectedJourney(t, dir, platformURL, opsURL, "journey.spec.ts", "", 5)
	expect(t, d.a, `(SELECT count(*) FROM customer_trades)=1
 AND (SELECT count(*) FROM order_receipts)=1
 AND (SELECT used FROM capacity_usage WHERE institution_id='client')=0
 AND (SELECT sum(balance) FROM ledger_accounts)=0
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY currency HAVING sum(balance)<>0)
 AND (SELECT count(*) FROM registry_reveals)=1
 AND (SELECT count(*) FROM ops_movements)=3
 AND (SELECT count(*) FROM ops_movement_reversals)=1
 AND (SELECT count(*) FROM ops_commands WHERE action='CASH_REGISTER' AND actor='finance')=2
 AND (SELECT count(*) FROM ops_commands WHERE action='CASH_REVERSE' AND actor='finance')=1
 AND EXISTS(SELECT FROM registry_recipients WHERE id='sample-self' AND owner_kind='OWN' AND active)
 AND EXISTS(SELECT FROM ledger_accounts WHERE entity_id='issuer' AND category='FEE' AND subaccount='maker' AND currency='USD')
 AND NOT EXISTS(SELECT FROM venue_orders)
 AND (SELECT count(*)=4 AND count(DISTINCT request_id)=4
       AND count(*) FILTER (WHERE principal='finance')=3
       AND count(*) FILTER (WHERE principal='observer')=1
       AND bool_and(valid AND outcomes=ARRAY['ADMITTED','OK']::text[])
      FROM (SELECT request_id,principal,bool_and(site='ops' AND entity_id='issuer' AND request_id<>'') AS valid,
                   array_agg(outcome ORDER BY id) AS outcomes
            FROM access_events WHERE resource='health' GROUP BY request_id,principal) visits)
 AND (SELECT count(*) FROM execution_controls WHERE halted)=1
 AND (SELECT enabled AND revision=2 FROM access_users WHERE principal='assistant1')
 AND (SELECT count(*)=1 FROM ops_commands WHERE action='STAFF_ADMIN')
 AND (SELECT count(*)=3 FROM ops_commands WHERE action='RULE_MANAGE')
 AND (SELECT count(*)=2 FROM ops_receipts WHERE receipt ? '_ruleHistory' AND receipt ? '_ruleDigest')
 AND EXISTS(SELECT FROM ops_receipts WHERE receipt#>>'{_ruleHistory,current,value}'='normal'
   AND receipt#>>'{_ruleHistory,selected,value}'='pause' AND receipt#>>'{_ruleHistory,boardBefore}'='3'
   AND receipt#>>'{_ruleHistory,boardAfter}'='4' AND jsonb_array_length(receipt#>'{_ruleHistory,selected,pauses}')=1)
 AND EXISTS(SELECT FROM ops_receipts WHERE receipt#>>'{_ruleHistory,current,value}'='pause'
   AND receipt#>>'{_ruleHistory,selected,value}'='normal' AND receipt#>>'{_ruleHistory,boardBefore}'='4'
   AND receipt#>>'{_ruleHistory,boardAfter}'='5' AND jsonb_array_length(receipt#>'{_ruleHistory,current,pauses}')=1)
 AND EXISTS(SELECT FROM ops_policy_versions WHERE revision=5 AND profile#>>'{Sources,0,Schedule}'='normal')
 AND (SELECT count(*)=1 FROM ops_commands WHERE action='BALANCE_EXPORT')
 AND (SELECT count(*)=1 FROM ops_book_exports WHERE row_count>0 AND filters->>'tab'='balances')
 AND EXISTS(SELECT FROM ops_policy_versions WHERE revision=3 AND profile#>>'{Limits,0,ShortBand}'='0.1')
 AND (SELECT count(*) FROM execution_acks WHERE node_id='spot-1')=1`)
}

func connectedJourney(t *testing.T, dir, platformURL, opsURL, spec, external string, count int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "--config", "playwright.connected.ts", spec)
	cmd.Dir = "../../../web"
	// Explicit allowlist. No DSN, application configuration or inherited proxy.
	env := []string{"LPMM_PLATFORM_API=" + platformURL, "LPMM_OPS_API=" + opsURL, "LPMM_CONNECTED_FIXTURE=" + filepath.Join(dir, "users"),
		"LPMM_LOCAL_CERT=" + filepath.Join(dir, "crt"), "LPMM_LOCAL_KEY=" + filepath.Join(dir, "key"), "LPMM_LOCAL_CA=" + filepath.Join(dir, "ca")}
	for _, key := range []string{"PATH", "HOME", "LANG", "TMPDIR", "LPMM_CHROME", "PLAYWRIGHT_BROWSERS_PATH", "CI", "PNPM_HOME", "XDG_CACHE_HOME"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	if external != "" {
		env = append(env, "LPMM_REVIEW_ID="+external)
	}
	cmd.Env = env
	raw, err := cmd.CombinedOutput()
	// Only the dedicated reporter may print status and static test labels.
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.Contains(line, " · ") && len(line) < 512 {
			t.Log(line)
		}
	}
	if err != nil || bytes.Count(raw, []byte("passed · ")) != count || !bytes.Contains(raw, []byte("联调 passed")) {
		t.Fatalf("connected browser journey failed: %v", err)
	}
}
