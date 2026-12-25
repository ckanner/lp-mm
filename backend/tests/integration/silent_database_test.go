//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// dam stands in the lines to the database. While it is shut nothing passes in either
// direction and nothing is lost, as with a database that has been suspended.
type dam struct {
	mu      sync.Mutex
	moved   *sync.Cond
	shut    bool
	refused bool
	commits int  // It shuts behind this many more of them.
	alone   bool // Only the line that carried the last commit falls silent.
	before  bool // It shuts in front of the last commit, which arrives once it opens.
	lines   []*damLine
}

type damLine struct {
	silent bool // For good, unlike the dam.
	ends   []net.Conn
}

func newDam() *dam {
	d := &dam{}
	d.moved = sync.NewCond(&d.mu)
	return d
}

func (d *dam) set(shut bool, commits int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shut, d.commits, d.refused = shut, commits, false
	d.moved.Broadcast()
}

// silence ends every line there is without a word. New ones are not affected.
func (d *dam) silence() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.lines {
		l.silent = true
	}
}

// refuse takes down every line and lets nobody in.
func (d *dam) refuse(yes bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused = yes; yes {
		for _, l := range d.lines {
			for _, end := range l.ends {
				_ = end.Close()
			}
		}
		d.lines = nil
	}
}

func (d *dam) behind(commits int, alone, before bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.commits, d.alone, d.before = commits, alone, before
}

func (d *dam) pass(l *damLine, sent []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.shut || l.silent {
		d.moved.Wait()
	}
	if d.commits > 0 && bytes.Contains(sent, []byte("commit\x00")) {
		if d.commits--; d.commits == 0 {
			// Nobody comes by to cancel what is held here.
			l.silent, d.shut, d.refused = d.alone, !d.alone, d.before
			for d.before && d.shut {
				d.moved.Wait()
			}
			d.alone, d.before = false, false
		}
	}
}

func (d *dam) carry(l *damLine, to, from net.Conn) {
	buffer := make([]byte, 64<<10)
	for {
		n, err := from.Read(buffer)
		d.pass(l, buffer[:n])
		if n > 0 {
			if _, lost := to.Write(buffer[:n]); lost != nil {
				err = lost
			}
		}
		if err != nil {
			_, _ = to.Close(), from.Close()
			return
		}
	}
}

func (d *dam) pool(t *testing.T, db *database) *pgxpool.Pool {
	t.Helper()
	return d.poolOf(t, db, func(c *pgxpool.Config) *pgxpool.Config { return c })
}

func (d *dam) poolOf(t *testing.T, db *database, own func(*pgxpool.Config) *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	cfg.ConnConfig = db.cfg.Copy()
	cfg.MaxConns = postgres.TradingConnections
	plain := cfg.ConnConfig.DialFunc
	var network, address string
	var once sync.Once
	cfg.ConnConfig.DialFunc = func(ctx context.Context, n, a string) (net.Conn, error) {
		// A cancellation asks for the address of the near end, which is a pipe.
		once.Do(func() { network, address = n, a })
		d.mu.Lock()
		refused := d.refused
		d.mu.Unlock()
		if refused {
			return nil, syscall.ECONNREFUSED
		}
		far, err := plain(ctx, network, address)
		if err != nil {
			return nil, err
		}
		near, inner := net.Pipe()
		l := &damLine{ends: []net.Conn{far, inner}}
		d.mu.Lock()
		d.lines = append(d.lines, l)
		d.mu.Unlock()
		go d.carry(l, far, inner)
		go d.carry(l, inner, far)
		return near, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), own(cfg))
	requireOK(t, err)
	t.Cleanup(pool.Close)
	return pool
}

type damCall struct {
	name, method, path, body, account string
	ticket                            authn.Ticket
}

type damAnswer struct {
	status int
	body   string
	took   time.Duration
}

func (c damCall) send(h *server.Hertz, b httpapi.Browser) damAnswer {
	headers := []ut.Header{{Key: "Host", Value: strings.TrimPrefix(b.Origin, "https://")}, {Key: "Origin", Value: b.Origin}, {Key: "Content-Type", Value: "application/json"},
		{Key: "Cookie", Value: "__Host-lpmm-" + string(b.Site) + "=" + c.ticket.Cookie()}, {Key: "X-CSRF-Token", Value: c.ticket.CSRF()}}
	if c.account != "" {
		headers = append(headers, ut.Header{Key: "X-Account-ID", Value: c.account})
	}
	start := time.Now()
	w := ut.PerformRequest(h.Engine, c.method, c.path, &ut.Body{Body: strings.NewReader(c.body), Len: len(c.body)}, headers...)
	return damAnswer{w.Code, w.Body.String(), time.Since(start)}
}

// Whoever asks a silent database has an answer before the site gives up after 10 seconds:
// at 5 seconds where a connection had to be made first, otherwise at 8.
func (a damAnswer) unknown() bool {
	var problem struct{ Code string }
	return a.status == http.StatusServiceUnavailable && json.Unmarshal([]byte(a.body), &problem) == nil && problem.Code == "RESULT_UNKNOWN" &&
		a.took > 4900*time.Millisecond && a.took < 9500*time.Millisecond
}

// The database falls silent under both sites. Nothing is refused that may be stored,
// nothing happens twice, and both halts take effect once it is back.
func TestSilentDatabaseSites(t *testing.T) {
	board := boardSetup(t)
	requireOK(t, board.importPolicy(t, board.approval))
	d := board.database
	line := newDam()
	defer line.set(false, 0)
	trading, console := postgres.NewTrading(line.pool(t, d)), postgres.NewProtected(line.pool(t, d), board.key)
	control, stopping := postgres.New(line.pool(t, d)), postgres.NewHalts(line.poolOf(t, d, postgres.HaltPool))
	app := postgres.Desk{Trading: trading, Control: control, Snapshot: func(string) desk.Inputs {
		return desk.Inputs{Live: board.scope.Live, Observations: board.scope.Observations, Controls: board.scope.Controls}
	}}
	client := consoleClient()
	client.Role = id.Customer
	buyer := consoleSubject(t, d, client, true)
	dealer := consoleSubject(t, d, id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: client.Accounts, Grants: []string{"RISK_READ"}}, true)
	profile := consoleAdmin()
	for _, g := range board.op.Grants {
		if !slices.Contains(profile.Grants, g) {
			profile.Grants = append(profile.Grants, g)
		}
	}
	lead := consoleSubject(t, d, profile, true)
	mine, his, hers := buyer.login(t), dealer.login(t), lead.login(t)

	site := func(user authFixture, h *server.Hertz, store *postgres.Store) httpapi.Browser {
		b := httpapi.Browser{Site: user.user.Surface(), Origin: "https://" + string(user.user.Surface()) + ".localhost", Organization: "issuer", Rules: user.Rules}
		auth := authn.Service{Repository: store, Verifier: user.Verifier, Rules: user.Rules}
		requireOK(t, (httpapi.Sessions{Browser: b, Login: auth.Login, Lookup: store.Session}).Bind(h))
		return b
	}
	p, o := httpapi.Platform(auditListener{}), httpapi.Operations(auditListener{})
	platform, operations := site(buyer, p, trading), site(lead, o, console)
	requireOK(t, (httpapi.Trading{Browser: platform, Run: stopping.Desk(app.Run)}).Bind(p))
	requireOK(t, (httpapi.OpsConsole{Browser: operations, Run: stopping.Console(console.RunOperations)}).Bind(o))

	call := func(c damCall, status int) string {
		t.Helper()
		a := c.send(p, platform)
		if a.status != status {
			t.Fatal(c.name, a)
		}
		return a.body
	}
	quote := damCall{"quote", "POST", "/v1/quotes", `{"pair":"BTC/USDT","side":"BUY","quantity":"0.02"}`, "client", mine}
	order := func(number string) damCall {
		var q struct {
			QuoteID string
			Levels  []struct{ Price string }
		}
		requireOK(t, json.Unmarshal([]byte(call(quote, 200)), &q))
		return damCall{"order " + number, "POST", "/v1/orders", fmt.Sprintf(`{"clientOrderId":%q,"quoteId":%q,"quantity":"0.02","seenPrice":%q}`, number, q.QuoteID, q.Levels[0].Price), "client", mine}
	}

	// The order is stored, but its answer never arrives. The first commit is that of the session.
	first := order("c1")
	line.set(false, 2)
	thaw := time.AfterFunc(12*time.Second, func() { line.set(false, 0) })
	defer thaw.Stop()
	if a := first.send(p, platform); !a.unknown() {
		t.Error("answer to a stored order", a)
	}
	thaw.Stop()
	line.set(false, 0)
	expect(t, d.b, "(SELECT count(*)=1 FROM order_receipts)")
	receipt := call(first, 200)
	if again := call(damCall{"lookup", "GET", "/v1/orders/by-client-id/c1", "", "client", mine}, 200); again != receipt {
		t.Error("another receipt", again, receipt)
	}
	second := order("c2")
	facts := func() string {
		t.Helper()
		var text string
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT jsonb_build_array((SELECT count(*) FROM order_receipts),(SELECT count(*) FROM customer_trades),(SELECT count(*) FROM order_quotes),
 (SELECT count(*) FROM trading_audit),(SELECT count(*) FROM journals),(SELECT jsonb_agg(c ORDER BY to_jsonb(c)::text) FROM capacity_usage c),(SELECT jsonb_agg(h ORDER BY to_jsonb(h)::text) FROM capacity_holds h),
 (SELECT count(*) FROM ops_commands WHERE action<>'HALT'))::text`).Scan(&text))
		return text
	}
	before := facts()

	type sent struct {
		damCall
		h *server.Hertz
		b httpapi.Browser
	}
	var asked []sent
	for _, c := range []damCall{first, second, quote,
		{"login", "POST", "/v1/session/login", fmt.Sprintf(`{"username":"alice","password":%q,"otp":"000000"}`, buyer.secret), "", mine},
		{"session", "GET", "/v1/session", "", "", mine}, {"renew", "POST", "/v1/session/renew", "{}", "", mine},
		{"lookup", "GET", "/v1/orders/by-client-id/c1", "", "client", mine}, {"pairs", "GET", "/v1/pairs", "", "client", mine},
		{"override", "POST", "/v1/trader/quotes/manual", `{"targetId":"client","quoteId":"Q1","quantity":"0.02","price":"70000","reason":"round"}`, "client", his},
		{"control", "GET", "/v1/trader/control", "", "", his}, {"depth", "GET", "/v1/trader/depth", "", "", his},
	} {
		asked = append(asked, sent{c, p, platform})
	}
	for _, path := range []string{"/ops/v1/session", "/ops/v1/health", "/ops/v1/risk", "/ops/v1/movements"} {
		asked = append(asked, sent{damCall{path, "GET", path, "", "", hers}, o, operations})
	}
	writes, halts := obVectors(t), 0
	for name, v := range writes {
		if v.Path == "/ops/v1/halt" {
			halts++
			continue
		}
		body, _ := v.payload(t)
		asked = append(asked, sent{damCall{name, "POST", v.Path, string(body), "", hers}, o, operations})
	}
	if halts != 1 || len(writes) < 20 {
		t.Fatal("wrong inventory", halts, len(writes))
	}

	line.set(true, 0)
	stops := make(chan damAnswer, 2)
	var all sync.WaitGroup
	all.Go(func() {
		stops <- damCall{"halt", "POST", "/v1/trader/halt", `{"commandId":"desk-stop"}`, "", his}.send(p, platform)
	})
	answers := make([]damAnswer, len(asked))
	for i, c := range asked {
		all.Go(func() { answers[i] = c.send(c.h, c.b) })
	}
	all.Go(func() {
		stops <- damCall{"ops halt", "POST", "/ops/v1/halt", `{"operationId":"ops-stop","reason":"核对数据库停顿"}`, "", hers}.send(o, operations)
	})
	back := make(chan struct{})
	go func() { all.Wait(); close(back) }()
	select {
	case <-back:
	case <-time.After(12 * time.Second):
		t.Error("requests wait for the database")
	}
	if len(stops) != 2 {
		t.Error("a halt has no answer", len(stops))
	}
	line.set(false, 0)
	<-back
	timed := 0
	for i, a := range answers {
		if !a.unknown() {
			t.Error(asked[i].name, a)
		}
		if a.took > 7900*time.Millisecond {
			timed++
		}
	}
	if timed == 0 {
		t.Error("no request met a silent connection")
	}
	for range 2 {
		if a := <-stops; !a.unknown() {
			t.Error("halt", a)
		}
	}
	eventually(t, d, 6*time.Second, "(SELECT count(*)=2 FROM execution_controls WHERE halted)")
	if after := facts(); after != before {
		t.Errorf("silence has changed facts\n%s\n%s", before, after)
	}
	expect(t, d.b, `(SELECT array_agg(command_id ORDER BY command_id)=ARRAY['desk-stop','ops-stop'] FROM execution_controls WHERE halted)
 AND (SELECT count(*)=1 FROM ops_commands WHERE action='HALT')`)
	if again := call(first, 200); again != receipt {
		t.Error("another receipt", again, receipt)
	}
	call(damCall{"lookup", "GET", "/v1/orders/by-client-id/c2", "", "client", mine}, 404)
}
