//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/halts"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func eventually(t *testing.T, d *database, within time.Duration, sql string, args ...any) {
	t.Helper()
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		var ok bool
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT "+sql, args...).Scan(&ok))
		if ok {
			return
		}
		if time.Now().After(end) {
			t.Fatal("never happened", sql, args)
		}
	}
}

// haltSites are both sites of one process, with all of their pools behind one dam.
type haltSites struct {
	*database
	t                    *testing.T
	line                 *dam
	p, o                 *server.Hertz
	platform, operations httpapi.Browser
	halts                postgres.Halts
	common               []postgres.Beginner
	own                  interface{ Close() }
	dealer, lead         authFixture
}

func openHaltSites(t *testing.T) *haltSites {
	t.Helper()
	board := boardSetup(t)
	d := board.database
	line := newDam()
	t.Cleanup(func() { line.set(false, 0) })
	s := &haltSites{database: d, t: t, line: line, p: httpapi.Platform(auditListener{}), o: httpapi.Operations(auditListener{})}
	trading, control, console, own := line.pool(t, d), line.pool(t, d), line.pool(t, d), line.poolOf(t, d, postgres.HaltPool)
	s.common, s.own, s.halts = []postgres.Beginner{trading, control, console}, own, postgres.NewHalts(own)
	s.dealer = s.trader("dealer")
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "OPS_CONTEXT", "HALT")
	s.lead = consoleSubject(t, d, profile, true)
	s.platform = httpapi.Browser{Site: id.Platform, Origin: "https://platform.localhost", Organization: "issuer", Rules: s.dealer.Rules}
	s.operations = httpapi.Browser{Site: id.Operations, Origin: "https://ops.localhost", Organization: "issuer", Rules: s.lead.Rules}
	app := postgres.Desk{Trading: postgres.NewTrading(trading), Control: postgres.New(control)}
	requireOK(t, (httpapi.Trading{Browser: s.platform, Run: s.halts.Desk(app.Run)}).Bind(s.p))
	requireOK(t, (httpapi.OpsConsole{Browser: s.operations, Run: s.halts.Console(postgres.NewProtected(console, board.key).RunOperations)}).Bind(s.o))
	return s
}

func (s *haltSites) trader(name string) authFixture {
	s.t.Helper()
	return consoleSubject(s.t, s.database, id.Profile{Organization: "issuer", Principal: name, Role: id.Trader, Accounts: consoleClient().Accounts}, true)
}

func (s *haltSites) press(tk authn.Ticket, number string) damAnswer {
	return damCall{"halt", "POST", "/v1/trader/halt", fmt.Sprintf(`{"commandId":%q}`, number), "", tk}.send(s.p, s.platform)
}

func (s *haltSites) order(tk authn.Ticket, number string) damAnswer {
	return damCall{"ops halt", "POST", "/ops/v1/halt", fmt.Sprintf(`{"operationId":%q,"reason":"核对数据库停顿"}`, number), "", tk}.send(s.o, s.operations)
}

const haltedBy = "(SELECT count(*)=1 FROM execution_controls WHERE halted AND command_id=$1)"

// A line may fall silent while others work, and every ordinary connection may be taken.
// Neither keeps a halt, nor the end of the process, for long.
func TestHaltOnSilentLine(t *testing.T) {
	s := openHaltSites(t)
	his, hers := s.dealer.login(t), s.lead.login(t)
	for _, pool := range s.common {
		for range postgres.TradingConnections {
			tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
			requireOK(t, err)
			// The line may be silent by then.
			defer func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
				defer cancel()
				_ = tx.Rollback(ctx)
			}()
		}
	}
	// Nobody waits for silent lines at the end, whatever has gone wrong before.
	defer s.line.refuse(true)
	quick := func(a damAnswer, within time.Duration, number string) {
		t.Helper()
		if a.status != http.StatusOK || a.took > within {
			t.Fatal(number, a)
		}
		expect(t, s.b, haltedBy, number)
	}
	quick(s.press(his, "no-room"), time.Second, "no-room")
	s.line.silence()
	quick(s.press(his, "idle-line"), 3*time.Second, "idle-line")
	s.line.silence()
	quick(s.order(hers, "idle-ops"), 3*time.Second, "idle-ops")
	// It falls silent with a transaction open, whose locks end with it.
	s.line.behind(1, true, false)
	quick(s.press(his, "open-line"), 7*time.Second, "open-line")
	// It falls silent behind the halt itself. What was stored is not stored again.
	s.line.behind(2, true, false)
	quick(s.order(hers, "stored"), 7*time.Second, "stored")
	expect(t, s.b, "(SELECT count(*)=1 FROM ops_commands WHERE operation_id='stored') AND (SELECT count(*)=5 FROM execution_controls WHERE halted)")
	s.line.silence()
	at := time.Now()
	s.own.Close()
	if took := time.Since(at); took > 5*time.Second {
		t.Error("the pool keeps the process", took)
	}
}

// The database ends one of two transactions that wait for each other. The halt goes on, and
// whoever could stop when it arrived still can, unless the session was taken away.
func TestHaltOnDeadlock(t *testing.T) {
	for name, c := range map[string]struct {
		change string
		status int
	}{
		"ran out":    {"UPDATE access_sessions SET (idle_until,deadline)=(SELECT at,at FROM (SELECT floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at)) WHERE principal=$1", http.StatusOK},
		"taken away": {"DELETE FROM access_sessions WHERE principal=$1", http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			s := openHaltSites(t)
			hers := s.lead.login(t)
			answer := make(chan damAnswer, 1)
			requireOK(t, pgx.BeginFunc(t.Context(), s.a, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), "INSERT INTO execution_locks(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING"); err != nil {
					return err
				}
				if _, err := tx.Exec(t.Context(), "SELECT 1 FROM execution_locks FOR UPDATE"); err != nil {
					return err
				}
				go func() { answer <- s.order(hers, "tangled") }()
				var waits bool
				for end := time.Now().Add(time.Second); !waits && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
					if err := tx.QueryRow(t.Context(), "SELECT EXISTS(SELECT FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waits); err != nil {
						return err
					}
				}
				if !waits {
					return errors.New("the halt does not wait")
				}
				// The halt holds the session and has waited longer, so it is the one that ends.
				_, err := tx.Exec(t.Context(), c.change, s.lead.user.Principal)
				return err
			}))
			// Nothing else would have ended its wait as early.
			if a := <-answer; a.status != c.status || a.took > 2500*time.Millisecond {
				t.Fatal(a)
			}
			expect(t, s.b, haltedBy+"=$2", "tangled", c.status == http.StatusOK)
		})
	}
}

// The database refuses everybody, or loses its lines after the page has given up. The halt
// takes effect as soon as it can, and says that it was late.
func TestHaltAfterThePage(t *testing.T) {
	s := openHaltSites(t)
	his, hers := s.dealer.login(t), s.lead.login(t)
	for round, first := range []func(){func() { s.line.refuse(true) }, func() { s.line.set(true, 0) }} {
		number := fmt.Sprint("round-", round)
		at := time.Now()
		first()
		answers := make([]damAnswer, 2)
		var all sync.WaitGroup
		all.Go(func() { answers[0] = s.press(his, number) })
		all.Go(func() { answers[1] = s.order(hers, "ops-"+number) })
		all.Wait()
		for _, a := range answers {
			if !a.unknown() || a.took < 7900*time.Millisecond {
				t.Error(number, a)
			}
		}
		expect(t, s.b, "NOT EXISTS (SELECT FROM execution_controls WHERE command_id LIKE '%'||$1)", number)
		time.Sleep(time.Until(at.Add(10500 * time.Millisecond)))
		s.line.refuse(true)
		s.line.refuse(false)
		s.line.set(false, 0)
		eventually(t, s.database, 4*time.Second, "(SELECT count(*)=2 FROM execution_controls WHERE halted AND command_id LIKE '%'||$1)", number)
	}
	expect(t, s.b, `(SELECT count(*)=4 AND count(DISTINCT site)=2 FROM access_events
 WHERE action='HALT' AND outcome='OK' AND occurred_at-arrived_at BETWEEN interval '10 seconds' AND interval '16 seconds')
 AND NOT EXISTS (SELECT FROM access_events WHERE outcome='LOST')`)
}

// Many people may press the button while the database is silent, each in a session of his own,
// and four connections carry them all. Nobody has a second place.
func TestHaltsTakeTurns(t *testing.T) {
	s := openHaltSites(t)
	tickets := make([]authn.Ticket, 12)
	for i := range tickets {
		tickets[i] = s.trader(fmt.Sprint("trader-", i)).login(t)
		if a := (damCall{"control", "GET", "/v1/trader/control", "", "", tickets[i]}).send(s.p, s.platform); a.status != http.StatusOK {
			t.Fatal(i, a)
		}
	}
	s.line.set(true, 0)
	var all sync.WaitGroup
	for i, tk := range tickets {
		all.Go(func() {
			if a := s.press(tk, fmt.Sprint("turn-", i)); !a.unknown() {
				t.Error(i, a)
			}
		})
		if i > 0 {
			continue
		}
		time.Sleep(200 * time.Millisecond)
		if a := s.press(tk, "second"); a.status != http.StatusTooManyRequests || a.took > time.Second {
			t.Error("a second place", a)
		}
	}
	for i := range halts.Strangers {
		all.Go(func() {
			if a := s.press(authn.Issue(), fmt.Sprint("stranger-", i)); !a.unknown() {
				t.Error("stranger", i, a)
			}
		})
	}
	time.Sleep(time.Second)
	if a := s.press(authn.Issue(), "no-room"); a.status != http.StatusTooManyRequests || a.took > time.Second {
		t.Error("room for more strangers", a)
	}
	all.Wait()
	s.line.set(false, 0)
	eventually(t, s.database, 8*time.Second, "(SELECT count(*)=$1 FROM execution_controls WHERE halted AND command_id LIKE 'turn-%')", len(tickets))
	expect(t, s.b, "(SELECT count(*)=$1 FROM execution_controls WHERE halted)", len(tickets))
}

// Whoever could stop when the halt arrived has stopped. A session that has run out or was
// renewed since makes no difference. One that was taken away does.
func TestHaltOutlivesItsSession(t *testing.T) {
	s := openHaltSites(t)
	store := postgres.New(s.a)
	cases := []struct {
		name   string
		status int
		change func(*testing.T, authFixture, authn.Ticket)
	}{
		{"expired", 200, func(t *testing.T, u authFixture, _ authn.Ticket) {
			_, err := s.a.Exec(t.Context(), "UPDATE access_sessions SET idle_until=0,deadline=0 WHERE principal=$1", u.user.Principal)
			requireOK(t, err)
			_, err = s.a.Exec(t.Context(), "UPDATE access_sessions SET (idle_until,deadline)=(SELECT at,at FROM (SELECT floor(extract(epoch FROM clock_timestamp())*1000)::bigint AS at)) WHERE principal=$1", u.user.Principal)
			requireOK(t, err)
		}},
		{"renewed", 200, func(t *testing.T, u authFixture, tk authn.Ticket) {
			_, err := store.Session(t.Context(), u.request, u.Rules, tk, id.Renew)
			requireOK(t, err)
		}},
		{"left", 401, func(t *testing.T, u authFixture, tk authn.Ticket) {
			_, err := store.Session(t.Context(), u.request, u.Rules, tk, id.Logout)
			requireOK(t, err)
		}},
		{"disabled", 401, func(t *testing.T, u authFixture, _ authn.Ticket) {
			requireOK(t, u.update(t, postgres.IdentityChange{Profile: u.user, Expected: 1}))
		}},
	}
	users, tickets, answers := make([]authFixture, len(cases)), make([]authn.Ticket, len(cases)), make([]damAnswer, len(cases))
	for i, c := range cases {
		users[i] = s.trader(c.name)
		tickets[i] = users[i].login(t)
		// Whoever has been seen here may wait, however many strangers do.
		if a := (damCall{"control", "GET", "/v1/trader/control", "", "", tickets[i]}).send(s.p, s.platform); a.status != http.StatusOK {
			t.Fatal(c.name, a)
		}
	}
	s.line.set(true, 0)
	var all sync.WaitGroup
	for i, c := range cases {
		all.Go(func() { answers[i] = s.press(tickets[i], c.name) })
	}
	time.Sleep(500 * time.Millisecond)
	for i, c := range cases {
		c.change(t, users[i], tickets[i])
	}
	s.line.set(false, 0)
	all.Wait()
	for i, c := range cases {
		if answers[i].status != c.status {
			t.Error(c.name, answers[i])
		}
		expect(t, s.b, haltedBy+"=$2", c.name, c.status == 200)
		// The same ticket stops nothing now.
		if a := s.press(tickets[i], c.name+"-again"); a.status != 401 {
			t.Error(c.name, "again", a)
		}
	}
	expect(t, s.b, `(SELECT count(*)=2 FROM execution_controls WHERE halted) AND
 (SELECT array_agg(principal ORDER BY principal)=ARRAY['expired','renewed'] FROM access_events WHERE action='HALT' AND outcome='OK' AND arrived_at<occurred_at)`)
}

// Somebody keeps the lock of the halt. Nobody is told that trading has stopped as long
// as it has not, and asking again with the same number makes no second halt.
func TestHaltTimeout(t *testing.T) {
	s := openHaltSites(t)
	hers := s.lead.login(t)
	tx, err := s.a.Begin(t.Context())
	requireOK(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	_, err = tx.Exec(t.Context(), "INSERT INTO execution_locks(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;SELECT FROM execution_locks FOR UPDATE")
	requireOK(t, err)
	if a := s.order(hers, "stuck"); !a.unknown() {
		t.Fatal("a halt that did not happen", a)
	}
	expect(t, s.b, "NOT EXISTS (SELECT FROM execution_controls WHERE halted)")
	requireOK(t, tx.Commit(t.Context()))
	if a := s.order(hers, "stuck"); a.status != http.StatusOK {
		t.Fatal("the same halt again", a)
	}
	time.Sleep(halts.Expiry) // The first one is still being tried.
	expect(t, s.b, haltedBy, "stuck")
}

// What a halt has sent before it gave up cannot arrive later. That is what the full minute
// means which everybody waits before trading goes on.
func TestHaltGivenUp(t *testing.T) {
	s := openHaltSites(t)
	his := s.dealer.login(t)
	req := s.dealer.request
	req.Arrived = time.Now()
	try := func(number string) error {
		ctx, cancel := context.WithTimeout(t.Context(), halts.Attempt)
		defer cancel()
		_, err := postgres.Desk{Control: postgres.New(s.line.poolOf(t, s.database, postgres.HaltPool))}.Run(ctx, req, s.dealer.Rules, his, desk.Input{Task: desk.Halt, Reference: number})
		return err
	}
	s.line.behind(2, false, true)
	if err := try("held"); !errors.Is(err, postgres.ErrCommitUnknown) {
		t.Fatal(err)
	}
	time.Sleep(halts.Expiry)
	s.line.set(false, 0)
	time.Sleep(time.Second)
	expect(t, s.b, "NOT EXISTS (SELECT FROM execution_controls WHERE halted)")
	expect(t, s.b, `NOT EXISTS (SELECT FROM pg_stat_activity WHERE state LIKE 'idle in transaction%' AND pid<>pg_backend_pid() AND query LIKE '%access_events%')`)
	o := halts.Order{Request: req, Ticket: his, Number: "held"}
	requireOK(t, s.halts.Record(t.Context(), o))
	o.Ticket, o.Number = authn.Issue(), "nobody"
	requireOK(t, s.halts.Record(t.Context(), o))
	expect(t, s.b, `(SELECT jsonb_agg(jsonb_build_array(principal,resource,site,action) ORDER BY id)='[["dealer","held","platform","HALT"],["","nobody","platform","HALT"]]'
 AND bool_and(occurred_at-arrived_at BETWEEN interval '8 seconds' AND interval '20 seconds') FROM access_events WHERE outcome='LOST')`)
	requireOK(t, try("again"))
	expect(t, s.b, haltedBy, "again")
	for _, sql := range []string{
		"INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome,arrived_at) VALUES('issuer','x','ops','p','',0,'TRADE','','','OK',now())",
		"INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome) VALUES('issuer','x','ops','p','',0,'HALT','','','LOST')",
	} {
		if _, err := s.a.Exec(t.Context(), sql); err == nil {
			t.Error("accepted", sql)
		}
	}
}

// opsBehind is the operations site behind a dam, for one member of the staff.
func opsBehind(t *testing.T, user authFixture, key *registry.Protector) (*dam, func(string, any) damAnswer) {
	t.Helper()
	line, site := newDam(), httpapi.Operations(auditListener{})
	t.Cleanup(func() { line.set(false, 0) })
	b := httpapi.Browser{Site: id.Operations, Origin: "https://ops.localhost", Organization: "issuer", Rules: user.Rules}
	requireOK(t, (httpapi.OpsConsole{Browser: b, Run: postgres.NewProtected(line.pool(t, user.database), key).RunOperations}).Bind(site))
	ticket := user.login(t)
	return line, func(path string, body any) damAnswer {
		raw, err := json.Marshal(body)
		requireOK(t, err)
		return damCall{path, "POST", path, string(raw), "", ticket}.send(site, b)
	}
}

// answerLost sends a request again whose fact was stored and whose answer was lost.
func answerLost(t *testing.T, line *dam, send func() damAnswer, once func(int)) {
	t.Helper()
	once(0)
	line.set(false, 2)
	if a := send(); !a.unknown() {
		t.Fatal("answer to a stored fact", a)
	}
	line.set(false, 0)
	once(1)
	first, second := send(), send()
	var receipts [2]map[string]any
	requireOK(t, errors.Join(json.Unmarshal([]byte(first.body), &receipts[0]), json.Unmarshal([]byte(second.body), &receipts[1])))
	if first.status != http.StatusOK || second.status != http.StatusOK || receipts[0]["operationId"] == nil || !reflect.DeepEqual(receipts[0], receipts[1]) {
		t.Fatal("another receipt", first, second)
	}
	once(1)
}

func TestDepositAnswerLost(t *testing.T) {
	d := payments(t)
	c, proof := d.inbound(t, "RECEIPT", "lost-deposit", "8")
	apply(t.Context(), d.a, paymentTrust(proof)).check(t, nil, false)
	user := consoleSubject(t, d.database, id.Profile{
		Organization: "issuer", Principal: "cashier", Role: id.Operator, Accounts: []id.Account{{ID: "client", Name: "客户"}},
		Grants: []string{"OPS_CONTEXT", "CASH_READ", "CASH_REGISTER", "REGISTRY_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"},
	}, true)
	line, send := opsBehind(t, user, d.key)
	var preview mv.Preview
	requireOK(t, json.Unmarshal([]byte(send("/ops/v1/movements/preview", c).body), &preview))
	c.Snapshot = preview.Snapshot
	answerLost(t, line, func() damAnswer { return send("/ops/v1/movements", c) }, func(n int) {
		expect(t, d.b, "(SELECT count(*)=$2 FROM ops_movements WHERE operation_id=$1) AND (SELECT count(*)=$2 FROM journals) AND (SELECT count(*)=$2 FROM ops_commands)", c.OperationID, n)
	})
}

func TestManualFillAnswerLost(t *testing.T) {
	d := registrySchema(t)
	extendSchema(t, d, "00044_hedge_endings")
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "REGISTRY_READ", "OPS_CONTEXT")
	manager := consoleSubject(t, d, profile, true)
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(t.Context(), d.a, reserveHedge(req, &plan)).check(t, nil, false)
	report, external := hedgeReport(t, d, req), externalID(t, d)
	apply(t.Context(), d.a, importExternal(external, "independent", "lost-proof", report)).check(t, nil, false)
	c := ops.Review{OperationID: "lost-review", ExpectedVersion: "1", Proof: "lost-proof", Reason: "query confirmed"}
	line, send := opsBehind(t, manager, nil)
	answerLost(t, line, func() damAnswer { return send("/ops/v1/external-orders/"+external+"/review", c) }, func(n int) {
		expect(t, d.b, "(SELECT count(*)=$2 FROM venue_fills) AND (SELECT count(*)=$2 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=$2 FROM ops_commands WHERE operation_id=$1)", c.OperationID, n)
	})
}
