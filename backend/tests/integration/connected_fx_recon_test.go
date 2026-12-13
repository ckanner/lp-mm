//go:build integration && connected

package integration

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

// Four real cuts of one order. The browser opens only after the contradiction,
// so historical reconciliation and the current trace cannot share a status.
func TestConnectedFXRecon(t *testing.T) {
	if os.Getenv("DEBUG") != "" || os.Getenv("PWDEBUG") != "" {
		t.Fatal("turn off debug logging for private fixtures")
	}
	hlog.SetOutput(io.Discard)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })

	x, trading := prepareFXTrace(t, "fx")
	b := x.brokers[0]
	d := b.d
	x.place("customer-a", "0.02", "1000")
	b.submit()
	order := externalID(t, d)
	connectedFXCuts(t, b, order)

	dir := t.TempDir()
	cert := connectedCertificate(t, dir)
	vault := connectedUsers(t, d, dir)
	trading.Trading, trading.Control = connectedStore(t, d), connectedStore(t, d)
	platformURL := connectedServer(t, id.Platform, cert, vault, trading.Trading, trading)
	opsURL := connectedServer(t, id.Operations, cert, vault, connectedStore(t, d), postgres.Desk{})
	before := connectedFXFacts(t, d)
	connectedJourney(t, dir, platformURL, opsURL, "fxBoard.spec.ts", order, 1)
	if before != connectedFXFacts(t, d) {
		t.Fatal("read-only reconciliation changed trading or accounting facts")
	}

	// Six visits to the board, each with its own order filter. Only the
	// original FX trace and its journals may be opened, never a spot review.
	expect(t, d.b, `(SELECT count(*) FILTER (WHERE resource='recon-board')>=12
	 AND count(*) FILTER (WHERE resource='traces')=1
	 AND count(*) FILTER (WHERE resource='journals')=1
	 AND count(*) FILTER (WHERE resource='review')=0
	 AND bool_and(valid AND outcomes=ARRAY['ADMITTED','OK']::text[])
	 FROM (SELECT request_id,resource,
	          bool_and(site='ops' AND entity_id='issuer' AND principal='observer' AND request_id<>'') AS valid,
	          array_agg(outcome ORDER BY id) AS outcomes
	       FROM access_events WHERE action='OPS_VIEW' AND resource IN ('recon-board','traces','journals','review')
	       GROUP BY request_id,resource) visits)`)
}

func connectedFXCuts(t *testing.T, b *brokerTrial, order string) {
	t.Helper()
	// UNKNOWN is a legal remote id. Before ACK it is known only to the
	// independent statement, not to the local FIX session.
	execution := func(seq int, at time.Time, fields string) string {
		body := fmt.Sprintf("37=UNKNOWN|11=%s|1=%s|55=%s|460=4|54=%s|38=1000|40=2|44=%s|15=EUR|59=3|%s75=%s|60=%s|",
			b.r.Intent.ClientID(), b.a.Alias, b.a.Pair, b.side, b.price, fields, at.Format("20060102"), at.Format(brokerStamp))
		return fxFrame{kind: "8", seq: seq, body: body}.wire(b.a.Binding, at)
	}
	var fillAt time.Time
	record := func(phase, state, remote string, review bool) {
		t.Helper()
		observed, filled := "ACCEPTED", "0"
		if !fillAt.IsZero() {
			observed, filled = "PARTIAL", "400"
		}
		cut := capture(t, b.d, fxCutSpec("cut-"+phase, b))
		if checkFXCut(t, b, cut, state, remote, filled, review) != strings.Replace(order, "H-", "H", 1) {
			t.Fatal("cut did not retain original hedge")
		}
		clientID := b.r.Intent.ClientID()
		statement := sheet(cut, b.a.Venue, b.a.Alias, "sheet-"+phase,
			datum("ORDER", b.a.Pair, clientID, "STATE", observed), datum("ORDER", b.a.Pair, clientID, "REMOTE_ID", "UNKNOWN"),
			datum("ORDER", b.a.Pair, clientID, "SIDE", "SELL"), datum("ORDER", b.a.Pair, clientID, "QUANTITY", "1000"),
			datum("ORDER", b.a.Pair, clientID, "FILLED", filled))
		if !fillAt.IsZero() {
			// The statement charges USD 0.05. FIX actually booked USD 0.04.
			key := fillAt.Format("20060102") + "-F.1"
			for _, pair := range [][2]string{{"ORDER_ID", clientID}, {"QUANTITY", "400"}, {"PRICE", "1.119"},
				{"FEE", "0.05"}, {"FEE_ASSET", "USD"}, {"EXECUTED_US", strconv.FormatInt(fillAt.UnixMicro(), 10)}} {
				statement.Rows = append(statement.Rows, datum("FILL", b.a.Pair, key, pair[0], pair[1]))
			}
		}
		compare(t, b.d, recon.Request{Entity: cut.Entity, Actor: "operator", Owner: "finance",
			Reference: "batch-" + phase, CutID: cut.ID, Sheets: []recon.Sheet{statement}}, nil)
	}
	record("sent", "SENDING", "[UNCONFIRMED]", false)
	b.apply(execution(2, brokerNow(), "17=ACK|150=0|39=0|151=1000|14=0|6=0|"))
	record("accepted", "ACCEPTED", "UNKNOWN", false)
	fillAt = brokerNow()
	b.apply(execution(3, fillAt, "17=F.1|150=F|39=1|32=400|31=1.119|151=600|14=400|6=1.119|12=0.04|13=3|479=USD|"))
	record("partial", "PARTIAL", "UNKNOWN", false)
	reconFXConflict(t, b, execution(4, brokerNow(), "17=reject|150=8|39=8|103=3|151=0|14=0|6=0|"))
	record("conflict", "PARTIAL", "UNKNOWN", true)
}

// Observe committed state through a different connection from the browser.
// Keep only the digest, excluding the expected login and read audit records.
func connectedFXFacts(t *testing.T, d *database) string {
	t.Helper()
	expect(t, d.b, `(SELECT count(*)=4 FROM recon_cuts) AND (SELECT count(*)=4 FROM recon_runs)
	 AND (SELECT count(*)=1 FROM customer_trades)
	 AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D')
	 AND (SELECT array_agg(outcome ORDER BY seq)=ARRAY['APPLIED','APPLIED','CONFLICT']::text[]
	      AND bool_and(order_id IS NOT NULL AND remote_id='UNKNOWN') FROM fx_trade_received WHERE kind='8')
	 AND (SELECT review FROM fx_trade_heads)
	 AND (SELECT state='PARTIAL' AND quantity=1000 AND filled=400 AND in_flight=600 FROM venue_orders)
	 AND (SELECT credit=600 AND margin=12 FROM fx_broker_holds)
	 AND (SELECT net=600 FROM positions WHERE instrument='EUR/USD')
	 AND (SELECT quantity=400 AND price=1.119 FROM venue_fills)
	 AND (SELECT fee=0.04 AND asset='USD' FROM hedge_fill_costs)
	 AND (SELECT count(*)=1 FROM journals WHERE purpose='broker')
	 AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)
	 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)`)
	var digest string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT encode(sha256(convert_to(jsonb_build_array(
	 (SELECT jsonb_agg(a ORDER BY a.id) FROM ledger_accounts a),
	 (SELECT jsonb_agg(u ORDER BY u.id) FROM capacity_usage u),
	 (SELECT jsonb_agg(j ORDER BY j.id) FROM journals j),
	 (SELECT jsonb_agg(e ORDER BY e.journal_id,e.line_no) FROM entries e),
	 (SELECT jsonb_agg(p ORDER BY p.instrument) FROM positions p),
	 (SELECT jsonb_agg(o ORDER BY o.id) FROM venue_orders o),
	 (SELECT jsonb_agg(f ORDER BY f.id) FROM venue_fills f),
	 (SELECT jsonb_agg(s ORDER BY s.head_id,s.seq) FROM fx_trade_sent s),
	 (SELECT jsonb_agg(r ORDER BY r.id) FROM fx_trade_received r),
	 (SELECT jsonb_agg(t ORDER BY t.id) FROM customer_trades t),
	 (SELECT jsonb_agg(c ORDER BY c.fill_id) FROM hedge_fill_costs c),
	 (SELECT jsonb_agg(h ORDER BY h.order_id) FROM fx_broker_holds h),
	 (SELECT jsonb_agg(c ORDER BY c.id) FROM recon_cuts c),
	 (SELECT jsonb_agg(r ORDER BY r.id) FROM recon_runs r),
	 (SELECT jsonb_agg(n ORDER BY n.id) FROM recon_notes n),
	 (SELECT jsonb_agg(c ORDER BY c.id) FROM ops_recon_corrections c),
	 (SELECT jsonb_agg(v ORDER BY v.id) FROM ops_recon_explanations v),
	 (SELECT jsonb_agg(c ORDER BY c.id) FROM ops_commands c)
	)::text,'UTF8')),'hex')`).Scan(&digest))
	return digest
}
