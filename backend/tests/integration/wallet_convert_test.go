//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

const convertMigration = "00042_wallet_convert"

var usdtRisk = risk.Key{Entity: "issuer", Instrument: "USDT/USD"}

// Terms with a spread and a fee of 0.2% each.
func convertTerms(side, version string) string {
	return "INSERT INTO wallet_convert_policies(entity_id,pair,side,version,pricing_mode,spread_rate,fee_rate,min_from,max_from,market_venue,market_pair,max_deviation_bps,min_sources,price_scale,quote_ttl_ms,price_max_age_ms,inventory_limit,warn_rate,enabled,changed_by,reason)" +
		" VALUES('issuer','USDT/USD','" + side + "'," + version + ",'ANCHORED_FIXED',0.002,0.002,10,5000,'anchor','BTC/USDT',100,1,5,60000,90000,100000,0.8,true,'admin','terms');"
}

// A quote with the amounts that the terms give at the price of steadyBook.
func convertQuote(id, account, side, from string) string {
	sign, price, gross, unit, digits := "+", "1.0005", "trunc("+from+"/r,6)", "1000000", "6"
	if side == "SELL" {
		sign, price, gross, unit, digits = "-", "0.9995", "trunc("+from+"*r,2)", "100", "2"
	}
	return "INSERT INTO wallet_convert_quotes(entity_id,quote_id,wallet_account_id,pair,side,policy_version,halt_version,fence_version,market_generation,market_sequence,price_source,price_version,price_observed_at,reference_price,rate,from_amount,fee_amount,to_amount)" +
		" SELECT 'issuer','" + id + "','" + account + "','USDT/USD','" + side + "',(SELECT max(version) FROM wallet_convert_policies WHERE side='" + side + "'),(SELECT max(revision) FROM execution_controls)," +
		"(SELECT fence_version FROM wallet_convert_states WHERE side='" + side + "'),(SELECT market_generation FROM wallet_convert_states WHERE side='" + side + "'),(SELECT market_sequence FROM wallet_convert_states WHERE side='" + side + "')," +
		"'sim-market','17',clock_timestamp(),p,r," + from + ",fee,gross-fee FROM (VALUES (" + price + ")) a(p),LATERAL (SELECT p*(1" + sign + "0.002)) b(r),LATERAL (SELECT " + gross +
		") c(gross),LATERAL (SELECT round(ceil(gross*0.002*" + unit + ")/" + unit + "," + digits + ")) f(fee);"
}

// A leg happens after its quote and before its commit.
const databaseTime = "(extract(epoch FROM clock_timestamp())*1000000)::bigint"

// The three writes of one conversion, in the order in which they lock.
type conversion struct{ journal, risk, order string }

func (c conversion) sql() string { return c.journal + c.risk + c.order }

func convert(id, quote, account string) conversion {
	from := " FROM (SELECT *,split_part(pair,'/',CASE side WHEN 'BUY' THEN 2 ELSE 1 END) AS paid,split_part(pair,'/',CASE side WHEN 'BUY' THEN 1 ELSE 2 END) AS got FROM wallet_convert_quotes WHERE quote_id='" + quote + "') q"
	return conversion{
		journal: "WITH q AS MATERIALIZED (SELECT *" + from + "),j AS (INSERT INTO journals(entity_id,event_kind,reference,purpose,content_hash,line_count)" +
			" SELECT 'issuer','WALLET_CONVERT','" + id + "','convert',#" + id + "#,CASE WHEN fee_amount=0 THEN 4 ELSE 5 END FROM q RETURNING id,line_count),a AS (INSERT INTO audit_events(entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM j)" +
			" INSERT INTO entries(entity_id,journal_id,line_count,line_no,side,account_key,amount,currency) SELECT 'issuer',j.id,j.line_count,v.* FROM j,q,LATERAL (VALUES (1,'D','wallet:" + account + "',from_amount,paid)," +
			"(2,'C','wallet:inventory',from_amount,paid),(3,'D','wallet:inventory',to_amount+fee_amount,got),(4,'C','wallet:" + account + "',to_amount,got),(5,'C','wallet:convert',fee_amount,got)) v(n,side,account,amount,currency) WHERE v.amount>0;",
		risk: "SELECT 1 FROM position_heads WHERE instrument='USDT/USD' FOR UPDATE;WITH e AS (INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','WALLET','" + id + "'," + databaseTime + ",'{}') RETURNING id)" +
			" INSERT INTO risk_legs SELECT 'issuer','USDT/USD',h.revision+1,e.id,x.qty,q.rate,x.val,0,'',0,0,0,h.net+x.qty,CASE WHEN h.net+x.qty=0 THEN 0 ELSE 1 END,abs(h.net+x.qty),0" + from +
			",e,position_heads h,LATERAL (SELECT CASE side WHEN 'BUY' THEN -to_amount ELSE from_amount END,CASE side WHEN 'BUY' THEN from_amount ELSE -to_amount END) x(qty,val) WHERE h.instrument='USDT/USD';" +
			"UPDATE position_heads h SET revision=l.revision,net=l.net,average=l.average,open_cost=l.open_cost,wake_us=1000 FROM risk_legs l WHERE l.instrument=h.instrument AND l.revision=h.revision+1;",
		order: "INSERT INTO wallet_convert_orders(entity_id,order_id,wallet_account_id,client_order_id,intent_hmac,intent_hmac_key_version,quote_id,pair,side,from_amount,fee_amount,to_amount,journal_id,risk_event_id)" +
			" SELECT 'issuer','" + id + "','" + account + "','client-" + id + "',#i-" + id + "#,1,'" + quote + "',pair,side,from_amount,fee_amount,to_amount," +
			journalOf("WALLET_CONVERT", id, "convert") + ",(SELECT id FROM risk_events WHERE kind='WALLET' AND reference='" + id + "')" + from + ";",
	}
}

// Money of a customer that no deposit explains. A real journal of a deposit has one.
const unexplained, explained = "ALTER TABLE journals DISABLE TRIGGER journals_wallet_deposit", "ALTER TABLE journals ENABLE TRIGGER journals_wallet_deposit"

const convertAccounts = `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',v.key,v.category,v.owner,v.sub,c,'WALLET' FROM (VALUES ('wallet:inventory','TRADING','issuer','wallet_inventory'),('wallet:convert','FEE','issuer','convert_fee_revenue'),
  ('wallet:other','TRADING','issuer','wallet_other'),('wallet:foreign','TRADING','elsewhere','wallet_inventory')) v(key,category,owner,sub),unnest(ARRAY['USD','USDT']) c`

// anchor opens a market of its own whose range stays good for an hour, so that
// nothing here depends on how fast the test runs. The clock of the market is that
// of its source, which the database does not doubt.
func anchor(t *testing.T, d *database) {
	t.Helper()
	k := market.Source{Venue: "anchor", Pair: "BTC/USDT"}
	apply(t.Context(), d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
	_, err := postgres.New(d.a).OpenFeed(t.Context(), k)
	requireOK(t, err)
	execute(t, d.a, steadyBook)
}

const steadyBook = `WITH h AS (UPDATE market_heads SET sequence_no=sequence_no+1,captured_us=(extract(epoch FROM clock_timestamp()+interval '1 hour')*1000000)::bigint WHERE venue='anchor' RETURNING *)
 INSERT INTO market_books(venue,pair,generation,sequence_no,levels) SELECT venue,pair,generation,sequence_no,jsonb_build_object('Origin','testnet','Bids',jsonb_build_array(),'Asks',jsonb_build_array(),
  'Peg',jsonb_build_object('Bid','0.9995','Ask','1.0005','Sources','bitstamp,kraken','At',captured_us,'Until',captured_us,'Version',sequence_no)) FROM h
 ON CONFLICT (venue,pair) DO UPDATE SET generation=excluded.generation,sequence_no=excluded.sequence_no,levels=excluded.levels`

// Customers with both currencies, terms for both directions and trading open.
func (d *walletTables) conversions(t *testing.T) {
	t.Helper()
	d.cashflows(t)
	d.run(t, convertAccounts, unexplained,
		postWallet("WALLET_DEPOSIT", "cash-1", "credit", "USD", "D wallet:bank 10000", "C wallet:w1 10000"),
		postWallet("WALLET_DEPOSIT", "cash-2", "credit", "USD", "D wallet:bank 10000", "C wallet:w2 10000"), explained,
		"INSERT INTO execution_locks VALUES('issuer');INSERT INTO execution_controls VALUES('issuer',1,'start','manager','','session-1',false,0,ARRAY['spot-1'])",
		"INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;INSERT INTO position_heads(entity_id,instrument) VALUES('issuer','USDT/USD')",
	)
	anchor(t, d.database)
	d.run(t, convertTerms("BUY", "1")+convertTerms("SELL", "1"))
}

func openConversions(t *testing.T) *walletTables {
	t.Helper()
	d := openTables(t, "00041_wallet_cashflows")
	d.reversible(t, convertMigration)
	d.names = append(d.names, "wallet_convert_policies", "wallet_convert_fences", "wallet_convert_states", "wallet_convert_quotes", "wallet_convert_orders", "risk_events", "risk_legs", "position_heads", "position_lots", "execution_controls")
	d.conversions(t)
	return d
}

func swapped(sql string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(sql, pairs[i]) {
			panic("nothing to replace: " + pairs[i])
		}
	}
	return strings.NewReplacer(pairs...).Replace(sql)
}

// The examples that the customer's page checks a quote against, judged by the table itself.
func (d *walletTables) sharedRounding(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/examples/convert.json")
	var rows []struct {
		Name, FromCurrency, FromAmount, Rate, FeeAmount, ToAmount string
		Valid                                                     bool
	}
	if err != nil || json.Unmarshal(raw, &rows) != nil || len(rows) < 20 {
		t.Fatal("shared conversions", err)
	}
	var rule string
	if err := d.b.QueryRow(t.Context(), "SELECT pg_get_expr(conbin,conrelid) FROM pg_constraint WHERE conname='wallet_quote_rounding' AND conrelid='wallet_convert_quotes'::regclass").Scan(&rule); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		side := map[string]string{"USD": "BUY", "USDT": "SELL"}[row.FromCurrency]
		var valid bool
		if err := d.b.QueryRow(t.Context(), "SELECT "+rule+" FROM (VALUES('USDT/USD',$1::text,$2::numeric,$3::numeric,$4::numeric,$5::numeric)) q(pair,side,from_amount,rate,fee_amount,to_amount)",
			side, row.FromAmount, row.Rate, row.FeeAmount, row.ToAmount).Scan(&valid); err != nil || valid != row.Valid {
			t.Error(row.Name, valid, err)
		}
	}
}

func TestWalletConvertTables(t *testing.T) {
	d := openConversions(t)
	buy := convertQuote("q1", "w1", "BUY", "200")
	d.run(t, buy, convertQuote("q2", "w1", "SELL", "200"), convertQuote("q3", "w1", "BUY", "10"), convertQuote("q4", "w2", "SELL", "5000"), convertQuote("q5", "w1", "BUY", "300"))
	// 200 / 1.002501 rounded down, and 200 * 0.997501 rounded down.
	expect(t, d.b, `(SELECT array_agg((rate,to_amount+fee_amount,fee_amount)::text ORDER BY quote_id)=ARRAY['(1.002501,199.501047,0.399003)','(0.997501,199.50,0.40)'] FROM (
  SELECT quote_id,trim_scale(rate) AS rate,to_amount,fee_amount FROM wallet_convert_quotes WHERE quote_id IN ('q1','q2')) q)
 AND (SELECT bool_and(expires_at-created_at BETWEEN interval '60 seconds' AND interval '60.1 seconds' AND consumed_by IS NULL) FROM wallet_convert_quotes)`)
	first := convert("C1", "q1", "w1")
	d.run(t, first.sql(), convert("C2", "q2", "w1").sql())
	expect(t, d.b, `(SELECT array_agg(consumed_by ORDER BY quote_id)=ARRAY['C1','C2',NULL,NULL,NULL] FROM wallet_convert_quotes)
 AND (SELECT array_agg(quantity=CASE side WHEN 'BUY' THEN -to_amount ELSE from_amount END ORDER BY order_id)=ARRAY[true,true] FROM wallet_convert_orders o JOIN risk_legs l ON l.event_id=o.risk_event_id)
 AND (SELECT count(*)=1 FROM position_lots WHERE instrument='USDT/USD') AND (SELECT net=(SELECT sum(quantity) FROM risk_legs) FROM position_heads WHERE instrument='USDT/USD')
 AND NOT EXISTS(SELECT FROM position_events) AND NOT EXISTS(SELECT FROM capacity_holds) AND NOT EXISTS(SELECT FROM obligations) AND NOT EXISTS(SELECT FROM hedge_tasks) AND NOT EXISTS(SELECT FROM customer_trades)
 AND (SELECT sum(balance)=0 FROM ledger_accounts WHERE currency='USD') AND (SELECT sum(balance)=0 FROM ledger_accounts WHERE currency='USDT')`)
	walletBalance(t, d.database, "wallet:inventory", "USD", "-0.50") // -200 paid in, 199.50 paid out
	d.sharedRounding(t)
	terms := convertTerms("BUY", "2")
	d.refuse(t, []refusal{
		{"terms that skip a version", "LP013", convertTerms("BUY", "3")},
		{"terms rewritten", "LP003", "UPDATE wallet_convert_policies SET fee_rate=0"},
		{"terms erased", "LP003", "DELETE FROM wallet_convert_policies"},
		{"limits the wrong way round", "23514 wallet_convert_policy_range", swapped(terms, ",10,5000,", ",10,9,")},
		{"no lower limit", "23514 wallet_convert_policies_min_from_amount", swapped(terms, ",10,5000,", ",0,5000,")},
		{"limit in parts of a cent", "23514 wallet_convert_policies_min_from_amount", swapped(terms, ",10,5000,", ",10.001,5000,")},
		{"upper limit in parts of a cent", "23514 wallet_convert_policies_max_from_amount", swapped(terms, ",10,5000,", ",10,5000.001,")},
		{"pair the other way round", "23514 wallet_convert_policies_pair", swapped(convertTerms("BUY", "1"), "USDT/USD", "USD/USDT")},
		{"unknown pricing", "23514 wallet_convert_policies_pricing_mode", swapped(terms, "ANCHORED_FIXED", "BEST_EFFORT")},
		{"unknown direction", "23514 wallet_convert_policies_side", swapped(convertTerms("BUY", "1"), "'BUY'", "'SWAP'")},
		{"spread of everything", "23514 wallet_convert_policies_spread_rate", swapped(terms, "0.002,0.002", "1,0.002")},
		{"spread too precise", "23514 wallet_convert_policies_spread_rate", swapped(terms, "0.002,0.002", "0.000000001,0.002")},
		{"fee of everything", "23514 wallet_convert_policies_fee_rate", swapped(terms, "0.002,0.002", "0.002,1")},
		{"fee too precise", "23514 wallet_convert_policies_fee_rate", swapped(terms, "0.002,0.002", "0.002,0.000000001")},
		{"quote open for minutes", "23514 wallet_convert_policies_quote_ttl", swapped(terms, "60000", "60001")},
		{"price of any age", "23514 wallet_convert_policies_price_max_age", swapped(terms, "90000", "300001")},
		{"terms without a price age", "23502", swapped(terms, "90000", "NULL")},
		{"terms without a limit on the position", "23502", swapped(terms, ",100000,0.8,", ",NULL,0.8,")},
		{"terms with a limit of nothing", "23514 wallet_convert_policies_inventory_limit_amount", swapped(terms, ",100000,0.8,", ",0,0.8,")},
		{"position limit in parts of a unit", "23514 wallet_convert_policies_inventory_limit_amount", swapped(terms, ",100000,0.8,", ",0.0000001,0.8,")},
		{"terms without an alarm", "23502", swapped(terms, ",100000,0.8,", ",100000,NULL,")},
		{"alarm from the start", "23514 wallet_convert_policies_warn_rate", swapped(terms, ",100000,0.8,", ",100000,0,")},
		{"alarm beyond the limit", "23514 wallet_convert_policies_warn_rate", swapped(terms, ",100000,0.8,", ",100000,1.0001,")},
		{"alarm too precise", "23514 wallet_convert_policies_warn_rate", swapped(terms, ",100000,0.8,", ",100000,0.12345,")},
		{"terms without a reason", "23514 wallet_convert_policies_reason", swapped(terms, "'terms'", "' '")},
	})
	open := convertQuote("q6", "w1", "BUY", "200")
	asked := func(price string) string {
		return swapped(steadyBook, "'1.0005'", "'"+price+"'") + ";SET CONSTRAINTS wallet_convert_book IMMEDIATE;"
	}
	d.refuse(t, []refusal{
		{"quote below the limit", "LP014 outside the limits", convertQuote("q6", "w1", "BUY", "9.99")},
		{"quote above the limit", "LP014 outside the limits", convertQuote("q6", "w1", "BUY", "5000.01")},
		{"quote at the reference price", "LP014 another rate", swapped(open, "p*(1+0.002)", "p*1")},
		{"quote with the spread turned round", "LP014 another rate", swapped(open, "p*(1+0.002)", "p*(1-0.002)")},
		{"sale with the spread turned round", "LP014 another rate", swapped(convertQuote("q6", "w1", "SELL", "200"), "p*(1-0.002)", "p*(1+0.002)")},
		{"quote with a lower fee", "LP014 another fee", swapped(open, ",fee,gross-fee", ",fee-0.000001,gross-fee+0.000001")},
		{"quote with a higher fee", "LP014 another fee", swapped(open, ",fee,gross-fee", ",fee+0.000001,gross-fee-0.000001")},
		{"quote rounded up", "23514 wallet_quote_rounding", swapped(open, ",fee,gross-fee", ",fee,gross-fee+0.000001")},
		{"quote short of a unit", "23514 wallet_quote_rounding", swapped(open, ",fee,gross-fee", ",fee,gross-fee-0.000001")},
		{"sale rounded up", "23514 wallet_quote_rounding", swapped(convertQuote("q6", "w1", "SELL", "200"), ",fee,gross-fee", ",fee,gross-fee+0.01")},
		{"sale short of a unit", "23514 wallet_quote_rounding", swapped(convertQuote("q6", "w1", "SELL", "200"), ",fee,gross-fee", ",fee,gross-fee-0.01")},
		{"purchase in parts of a unit", "23514 wallet_convert_quotes_to_amount", swapped(open, ",fee,gross-fee", ",fee,gross-fee+0.0000001")},
		{"fee in parts of a unit", "23514 wallet_convert_quotes_fee_amount", swapped(open, ",fee,gross-fee", ",fee+0.00000001,gross-fee")},
		{"sale that pays out nothing", "23514 wallet_convert_quotes_to_amount", swapped(convertTerms("SELL", "2"), ",10,5000,", ",0.000001,5000,") + convertQuote("q6", "w1", "SELL", "0.000001")},
		{"price of nothing", "23514 wallet_convert_quotes_rate", asked("0") + swapped(open, "(1.0005)", "(0)", "trunc(200/r,6)", "0")},
		{"payment in parts of a cent", "23514 wallet_convert_quotes_from_amount_amount", convertQuote("q6", "w1", "BUY", "200.001")},
		{"price of exactly one", "LP013 wallet_convert_price", swapped(open, "(1.0005)", "(1)")},
		{"purchase at the other end", "LP013 wallet_convert_price", swapped(open, "(1.0005)", "(0.9995)")},
		{"sale at the other end", "LP013 wallet_convert_price", swapped(convertQuote("q6", "w1", "SELL", "200"), "(0.9995)", "(1.0005)")},
		{"price that nobody saw", "LP013 wallet_convert_price", swapped(open, "(1.0005)", "(0.5)")},
		{"price that has moved", "LP013 wallet_convert_price", asked("1.0006") + open},
		{"price without a source", "23502", swapped(open, "'sim-market'", "NULL")},
		{"price without a version", "23502", swapped(open, "'17'", "NULL")},
		{"price without a time", "23502", swapped(open, "clock_timestamp(),p", "NULL,p")},
		{"price older than the terms allow", "LP015 too old", swapped(open, "clock_timestamp(),p", "clock_timestamp()-interval '90 seconds',p")},
		{"price from the future", "23514 wallet_quote_price_time", swapped(open, "clock_timestamp(),p", "clock_timestamp()+interval '2 seconds',p")},
		{"price too precise", "LP014 more decimal places", asked("1.000001") + swapped(open, "(1.0005)", "(1.000001)")},
		{"quote for nobody", "23503", swapped(open, "'w1'", "'w9'")},
		{"quote on other terms", "LP013 wallet_convert_policy", swapped(open, "(SELECT max(version) FROM wallet_convert_policies WHERE side='BUY')", "2")},
		{"quote before a stop that never was", "LP013 wallet_convert_halt", swapped(open, "(SELECT max(revision) FROM execution_controls)", "2")},
		{"quote on closed terms", "LP013 wallet_convert_closed", swapped(terms, "true", "false") + open},
		{"quote while trading is stopped", "LP013 wallet_convert_halted", convertStop + open},
		{"quote moved to another customer", "LP003", "UPDATE wallet_convert_quotes SET wallet_account_id='w2' WHERE quote_id='q3'"},
		{"quote extended", "LP003", "UPDATE wallet_convert_quotes SET expires_at=now()+interval '1 hour' WHERE quote_id='q3'"},
		{"quote erased", "LP003", "DELETE FROM wallet_convert_quotes WHERE quote_id='q3'"},
		{"quote used by no order", "23503 wallet_quote_consumer", "UPDATE wallet_convert_quotes SET consumed_by='C9' WHERE quote_id='q3'"},
		{"quote used by the order of another", "23503 wallet_quote_consumer", "UPDATE wallet_convert_quotes SET consumed_by='C1' WHERE quote_id='q3'"},
		{"used quote opened again", "LP013", "UPDATE wallet_convert_quotes SET consumed_by=NULL WHERE quote_id='q1'"},
	})
	// The caller names no deadline that counts, and a quote ends with its price.
	d.run(t, swapped(convertQuote("q7", "w1", "BUY", "200"), "to_amount)", "to_amount,expires_at)", "gross-fee FROM", "gross-fee,now()+interval '1 day' FROM"),
		swapped(convertQuote("q8", "w1", "BUY", "200"), "clock_timestamp(),p", "clock_timestamp()-interval '80 seconds',p"))
	expect(t, d.b, `(SELECT expires_at-created_at<interval '60.1 seconds' FROM wallet_convert_quotes WHERE quote_id='q7')
 AND (SELECT expires_at-price_observed_at=interval '90 seconds' FROM wallet_convert_quotes WHERE quote_id='q8')`)

	x, longest := convert("C3", "q5", "w1"), "C"+strings.Repeat("9", 63)
	numbered := func(id, quote string) string {
		return swapped(convert(id, quote, "w1").sql(), "'client-"+id+"'", "'client-9'")
	}
	leg := x.risk[:strings.Index(x.risk, "UPDATE position_heads")]
	line := func(pairs ...string) string { return swapped(x.journal, pairs...) + x.risk + x.order }
	event := func(pairs ...string) string { return x.journal + swapped(x.risk, pairs...) + x.order }
	d.refuse(t, []refusal{
		{"quote used twice", "LP013 already used", convert("C3", "q1", "w1").sql()},
		{"order number with other content", "23505 wallet_convert_request", x.journal + x.risk + swapped(x.order, "client-C3", "client-C1")},
		{"quote of another customer", "23503 wallet_convert_quoted", convert("C3", "q5", "w2").sql()},
		{"order for another amount", "23503 wallet_convert_quoted", x.journal + x.risk + swapped(x.order, "side,from_amount,fee_amount,to_amount,"+journalOf("WALLET_CONVERT", "C3", "convert"), "side,from_amount,fee_amount,to_amount+1,"+journalOf("WALLET_CONVERT", "C3", "convert"))},
		{"order the other way", "23503 wallet_convert_quoted", x.journal + x.risk + swapped(x.order, "'q5',pair,side", "'q5',pair,'SELL'")},
		{"order on no quote", "23503 wallet_convert_quoted", x.journal + x.risk + swapped(x.order, ",1,'q5',", ",1,'q9',")},
		{"order after the terms changed", "LP013 wallet_convert_policy", terms + x.sql()},
		{"order after a stop", "LP013 wallet_convert_halted", convertStop + x.sql()},
		{"order after a stop and a restart", "LP013 wallet_convert_halt", convertStop + "INSERT INTO execution_controls VALUES('issuer',3,'again','manager','','session-2',false,2,ARRAY['spot-1']);" + x.sql()},
		{"order of a suspended customer", "LP013 not open for conversions", "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1';" + x.sql()},
		{"order after the quote expired", "LP015", "SET LOCAL session_replication_role=replica;UPDATE wallet_convert_quotes SET expires_at=now() WHERE quote_id='q5';SET LOCAL session_replication_role=origin;" + x.sql()},
		{"order beyond the balance", "LP011", postWallet("WALLET_WITHDRAW_FREEZE", "all", "freeze", "USD", "D wallet:w1 9700", "C wallet:w1:frozen 9700") + x.sql()},

		{"conversion paid by another customer", "LP014 moved another amount", line("(1,'D','wallet:w1'", "(1,'D','wallet:w2'")},
		{"conversion paid out to another customer", "LP014 moved another amount", line("(4,'C','wallet:w1'", "(4,'C','wallet:w2'")},
		{"conversion paid from frozen money", "LP011", line("(1,'D','wallet:w1'", "(1,'D','wallet:w1:frozen'")},
		{"conversion paid out to a hold", "LP014 moved another amount", line("(4,'C','wallet:w1'", "(4,'C','wallet:w1:hold'")},
		{"conversion with another amount", "LP014 moved another amount", line("from_amount,paid", "from_amount-1,paid")},
		{"conversion paid short", "LP014 moved another amount", line("to_amount,got", "to_amount-1,got", "fee_amount,got),(4", "fee_amount-1,got),(4")},
		{"conversion with a higher fee", "LP014 moved another amount", line("(4,'C','wallet:w1',to_amount", "(4,'C','wallet:w1',to_amount-1", "'wallet:convert',fee_amount", "'wallet:convert',fee_amount+1")},
		{"conversion fee booked elsewhere", "LP014 moved another amount", line("wallet:convert", "wallet:fee")},
		{"conversion from another inventory", "LP014 moved another amount", line("(2,'C','wallet:inventory'", "(2,'C','wallet:other'")},
		{"conversion from the inventory of another", "LP014 moved another amount", line("(3,'D','wallet:inventory'", "(3,'D','wallet:foreign'")},
		{"conversion that the customer never paid", "LP014 moved another amount", line("ELSE 5 END", "ELSE 3 END", "(1,'D','wallet:w1',from_amount,paid),(2,'C','wallet:inventory',from_amount,paid),(3,", "(1,", "(4,'C'", "(2,'C'", "(5,'C'", "(3,'C'")},
		{"conversion with two more lines", "LP014 moved another amount", line("ELSE 5 END", "ELSE 7 END", ") v(n,side", ",(6,'D','wallet:other',1,got),(7,'C','wallet:other',1,got)) v(n,side")},
		{"conversion in another event", "LP014 another event or record", swapped(x.journal, "'WALLET_CONVERT'", "'WALLET_EXCHANGE'") + x.risk + swapped(x.order, "event_kind='WALLET_CONVERT'", "event_kind='WALLET_EXCHANGE'")},
		{"conversion with the journal of another order", "LP014 another event or record", x.risk + swapped(x.order, "reference='C3' AND purpose", "reference='C1' AND purpose")},
		{"conversion before its journal is complete", "LP014 still being written", x.journal[:strings.Index(x.journal, " INSERT INTO entries")] + " SELECT id FROM j;" + x.risk + x.order + "SET CONSTRAINTS wallet_convert_orders_settled IMMEDIATE"},
		{"journal without its order", "LP016 journals needs its order", x.journal},
		{"second journal for one order", "LP016 journals needs its order", swapped(first.journal, "'convert'", "'again'")},

		{"conversion with an institutional event", "LP014 risk event belongs", x.journal + swapped(x.risk, "'WALLET'", "'CLIENT'") + swapped(x.order, "kind='WALLET'", "kind='CLIENT'")},
		{"conversion with the event of another order", "LP014 risk event belongs", x.journal + swapped(x.order, "kind='WALLET' AND reference='C3'", "kind='WALLET' AND reference='C1'")},
		{"event without its order", "LP016 risk_events needs its order", x.risk},
		{"conversion without a leg", "LP014 another movement", x.journal + "INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','WALLET','C3'," + databaseTime + ",'{}');" + x.order},
		{"conversion that never reached the position", "LP014 another movement", x.journal + leg + x.order},
		{"leg of another quantity", "LP014 another movement", event("THEN -to_amount", "THEN -to_amount-fee_amount")},
		{"leg of another value", "LP014 another movement", event("THEN from_amount ELSE", "THEN from_amount-1 ELSE")},
		{"leg in the other direction", "LP014 another movement", event("THEN -to_amount", "THEN to_amount", "THEN from_amount ELSE", "THEN -from_amount ELSE")},
		{"leg at another price", "LP014 another movement", event("q.rate", "1")},
		{"leg with a cost", "LP014 another movement", event("x.val,0,''", "x.val,1,'USD'")},
		{"leg on another instrument", "LP014 another movement", "INSERT INTO position_heads(entity_id,instrument) VALUES('issuer','USDT/EUR');" + event("'USDT/USD',h.", "'USDT/EUR',h.", "h.instrument='USDT/USD'", "h.instrument='USDT/EUR'")},
		{"two legs", "LP014 another movement", "INSERT INTO position_heads(entity_id,instrument) VALUES('issuer','USDT/EUR');" + x.journal + x.risk + swapped(leg, "WITH e AS (INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','WALLET','C3',"+databaseTime+",'{}') RETURNING id)", "WITH e AS (SELECT id FROM risk_events WHERE reference='C3')",
			"'USDT/USD',h.", "'USDT/EUR',h.", "h.instrument='USDT/USD'", "h.instrument='USDT/EUR'") + x.order},
		{"order rewritten", "LP003", "UPDATE wallet_convert_orders SET to_amount=to_amount+1"},
		{"order moved to another journal", "LP003", "UPDATE wallet_convert_orders SET journal_id=(SELECT id FROM journals WHERE reference='cash-1') WHERE order_id='C1'"},
		{"order number with a slash", "23514 wallet_convert_orders_client_order_id_check", "SET LOCAL session_replication_role=replica;UPDATE wallet_convert_orders SET client_order_id='c/1' WHERE order_id='C1'"},
		{"order erased", "LP003", "DELETE FROM wallet_convert_orders WHERE order_id='C1'"},
		// Institutions tell their orders by another first letter, and an address on the
		// console has no room for a dot, a colon or a slash.
		{"order that looks like one of an institution", "23514 wallet_convert_orders_order_id", numbered("O3", "q5")},
		{"order number that is too long", "23514 wallet_convert_orders_order_id", numbered(longest+"x", "q5")},
		{"order number with a dot", "23514 wallet_convert_orders_order_id", numbered("C3.1", "q5")},
		{"quote number that is too long", "23514 wallet_convert_quotes_quote_id", convertQuote(longest+"x", "w1", "BUY", "200")},
		{"quote number with a colon", "23514 wallet_convert_quotes_quote_id", convertQuote("q:6", "w1", "BUY", "200")},
		{"leg from before the quote", "LP014 another time", event(databaseTime, "(SELECT (extract(epoch FROM created_at)*1000000)::bigint-1 FROM wallet_convert_quotes WHERE quote_id='q5')")},
		{"leg from the future", "LP014 another time", event(databaseTime, databaseTime+"+60000000")},
		{"fence that returns", "LP013 earlier fence", "UPDATE wallet_convert_states SET fence_version=0 WHERE side='BUY'"},
		{"fence that nobody recorded", "23503", "UPDATE wallet_convert_states SET fence_version=9 WHERE side='BUY'"},
		{"fence rewritten", "LP003", "UPDATE wallet_convert_fences SET open=false"},
		{"fence erased", "LP003", "DELETE FROM wallet_convert_fences"},
		{"direction erased", "LP003", "DELETE FROM wallet_convert_states"},
		{"unknown kind of event", "23514 risk_events_kind_check", "INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','OTHER','x',1000,'{}')"},
	})
	// No fee, no line for it.
	d.run(t, swapped(convertTerms("SELL", "2"), "0.002,0.002", "0.002,0"), swapped(convertQuote("q9", "w1", "SELL", "20"), "gross*0.002", "gross*0"), convert("C9", "q9", "w1").sql())
	expect(t, d.b, "(SELECT line_count=4 FROM journals WHERE reference='C9')")
	// Each direction has its own terms.
	d.run(t, convertQuote("q10", "w1", "BUY", "20"))
	// Exactly 64 characters are allowed.
	d.run(t, convertQuote(longest, "w1", "BUY", "20"), numbered(longest, longest))

	tables := []string{"wallet_convert_policies", "wallet_convert_fences", "wallet_convert_states", "wallet_convert_quotes", "wallet_convert_orders"}
	t.Run("malformed", func(t *testing.T) { d.malformed(t, "wallet_convert_policies.pair", tables...) })
	t.Run("rekey", func(t *testing.T) { d.rekey(t, "wallet_convert_orders") })
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, convertMigration, tables...) })
	d.indexed(t, "wallet_convert_orders journal_id", "wallet_convert_orders risk_event_id")
}

const convertStop = "INSERT INTO execution_controls VALUES('issuer',2,'stop','manager','DRILL','',true,0,ARRAY['spot-1']);"

// The desk of the conversions is outside the limit of the institutions, so its own
// limit has to hold. It is looked at when a conversion commits, and never stands
// in the way of one that brings the position back.
func TestWalletConvertLimit(t *testing.T) {
	d := openConversions(t)
	usage := func(want string) {
		t.Helper()
		expect(t, d.b, "(SELECT concat_ws(' ',trim_scale(net),trim_scale(inventory_limit),state)=$1 FROM wallet_convert_usage('issuer'))", want)
	}
	limited := func(side, version, limit string) string {
		return swapped(convertTerms(side, version), ",100000,0.8,", ","+limit+",0.8,")
	}
	expect(t, d.b, "(SELECT net=0 AND state=0 AND inventory_limit IS NULL FROM wallet_convert_usage('nobody'))")
	usage("0 100000 0")
	// 200 dollars buy 199.102044. One unit less is not enough.
	d.run(t, limited("BUY", "2", "199.102043"), convertQuote("q1", "w1", "BUY", "200"))
	d.refuse(t, []refusal{{"conversion beyond the limit", "LP013 wallet_convert_limit", convert("C1", "q1", "w1").sql()}})
	d.run(t, limited("BUY", "3", "199.102044"), convertQuote("q2", "w1", "BUY", "200"), convert("C2", "q2", "w1").sql())
	usage("-199.102044 199.102044 2")
	d.run(t, convertQuote("q3", "w1", "BUY", "10"))
	d.refuse(t, []refusal{{"conversion at the limit", "LP013 wallet_convert_limit", convert("C3", "q3", "w1").sql()}})
	// The alarm starts at exactly 80%, not before.
	d.run(t, limited("BUY", "4", "248.877555"))
	usage("-199.102044 248.877555 1")
	d.run(t, limited("BUY", "5", "248.877556"))
	usage("-199.102044 248.877556 0")
	// A lower limit forces nothing, and closed terms still tell what it was. The way back stays open.
	d.run(t, swapped(limited("BUY", "6", "100"), "true", "false"))
	usage("-199.102044 100 2")
	d.run(t, limited("SELL", "2", "50"), convertQuote("q4", "w1", "SELL", "20"), convert("C4", "q4", "w1").sql())
	usage("-179.102044 100 2")
	// Past zero the other direction counts, against its own limit.
	d.run(t, convertQuote("q5", "w1", "SELL", "229.102045"), convertQuote("q6", "w1", "SELL", "229.102044"))
	d.refuse(t, []refusal{{"conversion that turns the position too far", "LP013 wallet_convert_limit", convert("C5", "q5", "w1").sql()}})
	d.run(t, convert("C6", "q6", "w1").sql())
	usage("50 50 2")
	// Below what the desk is long already, only the way back is open.
	d.run(t, limited("SELL", "3", "10"), limited("BUY", "7", "100"), convertQuote("q9", "w1", "SELL", "10"), convertQuote("q10", "w1", "BUY", "10"))
	d.refuse(t, []refusal{{"conversion beyond a limit that was lowered", "LP013 wallet_convert_limit", convert("C9", "q9", "w1").sql()}})
	d.run(t, convert("C10", "q10", "w1").sql())
	usage("40.044899 10 2")
	// Two at once cannot share what is left for one.
	d.run(t, limited("SELL", "4", "250"), convertQuote("q7", "w1", "SELL", "150"), convertQuote("q8", "w1", "SELL", "150"))
	d.onlyOne(t, convert("C7", "q7", "w1").sql(), convert("C8", "q8", "w1").sql(), "LP013 wallet_convert_limit")
	usage("190.044899 250 0")
}

func TestWalletConvertDebts(t *testing.T) {
	d := openConversions(t)
	d.run(t, convertQuote("q1", "w1", "BUY", "200"), convertQuote("q2", "w2", "BUY", "200"),
		walletStep("deposit", "d1", "AVAILABLE", "recovery_due=10000,recovery_reference='case-1',recovery_at=now()"))
	d.refuse(t, []refusal{{"order of a customer who owes", "LP013 recovered first", convert("C1", "q1", "w1").sql()}})
	d.run(t, convert("C2", "q2", "w2").sql())
}

func TestWalletConvertRaces(t *testing.T) {
	d := openConversions(t)
	d.run(t, convertQuote("q1", "w1", "BUY", "200"), convertQuote("q2", "w1", "BUY", "200"), convertQuote("q3", "w1", "SELL", "200"), convertQuote("q4", "w2", "SELL", "200"))
	d.onlyOne(t, convert("C1", "q1", "w1").sql(), convert("C1b", "q1", "w1").sql(), "LP013 already used")
	// Whatever was accepted is finished before the terms change.
	if n, err := d.queue(t, "SET CONSTRAINTS wallet_convert_orders_settled IMMEDIATE;"+convert("C3", "q3", "w1").sql(), convertTerms("SELL", "2")); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	d.onlyOne(t, convertTerms("BUY", "2"), convert("C2", "q2", "w1").sql(), "LP013 wallet_convert_policy")
	d.onlyOne(t, convertTerms("SELL", "3"), convertQuote("q5", "w1", "SELL", "200"), "LP013 wallet_convert_policy")
	// The clock is read after the last wait, not when the transaction began or
	// the order was written.
	d.run(t, convertTerms("BUY", "3"), convertQuote("q6", "w1", "BUY", "200"),
		"SET LOCAL session_replication_role=replica;UPDATE wallet_convert_quotes SET expires_at=clock_timestamp()+interval '1 second' WHERE quote_id='q6'")
	if err := d.try(t.Context(), d.a, convert("C6", "q6", "w1").sql()+"SELECT pg_sleep(1.05)"); !refusedBy(err, "LP015") {
		t.Fatal("an expired quote was used", err)
	}
	expect(t, d.b, "(SELECT array_agg(order_id ORDER BY order_id)=ARRAY['C1','C3'] FROM wallet_convert_orders)")
}

// The store opens its transaction inside one that the test holds.
type nested struct{ pgx.Tx }

func (n nested) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) { return n.Begin(ctx) }

// Convert through the writer of the service.
func (d *walletTables) exchange(t *testing.T, id, quote string, at time.Time) {
	t.Helper()
	ctx, x := t.Context(), convert(id, quote, "w1")
	requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, walletSQL(x.journal)); err != nil {
			return err
		}
		var text [3]string
		if err := tx.QueryRow(ctx, "SELECT CASE side WHEN 'BUY' THEN -to_amount ELSE from_amount END::text,CASE side WHEN 'BUY' THEN from_amount ELSE -to_amount END::text,trim_scale(rate)::text FROM wallet_convert_quotes WHERE quote_id=$1", quote).
			Scan(&text[0], &text[1], &text[2]); err != nil {
			return err
		}
		move := risk.Conversion{Key: usdtRisk, Order: id, Quantity: riskUnits(t, text[0]), Value: riskUnits(t, text[1]), Price: riskUnits(t, text[2]), At: at, Window: riskWindow(usdtRisk)}
		return postgres.New(nested{tx}).WithinFacts(ctx, func(f *postgres.Facts) error {
			event, err := f.ApplyConversion(ctx, move)
			if err != nil {
				return err
			}
			if again, err := f.ApplyConversion(ctx, move); err != nil || !again.Replay || again.ID != event.ID {
				t.Error("a repeated leg", again, err)
			}
			_, err = tx.Exec(ctx, walletSQL(x.order))
			return err
		})
	}))
}

// Institutional fills and conversions share one position. Replaying the stored
// movements gives the same lots, one by one, in Go and in the database.
func TestWalletConvertLots(t *testing.T) {
	d := openConversions(t)
	ctx := t.Context()
	// A conversion is confirmed when it is made, so the fills are around that.
	start := orderClock(t, d.database)
	at := func(sec int) time.Time { return start.Add(time.Duration(sec) * time.Second) }
	fill := func(id int64, quantity string, when time.Time) {
		x := riskFill(t, usdtRisk, id, quantity, "1.001", 0)
		x.At = when
		apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	}
	now := func() time.Time { return orderClock(t, d.database) }
	for _, q := range [][3]string{{"q1", "BUY", "200"}, {"q2", "SELL", "500"}, {"q3", "BUY", "300"}, {"q4", "SELL", "40"}} {
		d.run(t, convertQuote(q[0], "w1", q[1], q[2]))
	}
	fill(1, "120", now())
	d.exchange(t, "C1", "q1", now()) // closes the fill and opens the other side
	fill(2, "-50", at(-9))           // confirmed late, so it is the oldest lot
	d.exchange(t, "C2", "q2", now())
	fill(3, "-30", now())
	d.exchange(t, "C3", "q3", now())
	d.exchange(t, "C4", "q4", now())
	fill(4, "75", now())
	expect(t, d.b, `(SELECT count(*)=8 AND count(DISTINCT e.kind)=2 FROM risk_legs l JOIN risk_events e ON e.id=l.event_id)
 AND (SELECT count(*)>1 AND sum(l.quantity)=(SELECT abs(net) FROM positions) FROM position_lots l)
 AND (SELECT wake_us>0 FROM positions WHERE instrument='USDT/USD')`)
	check, err := postgres.New(d.b).RebuildRisk(ctx, usdtRisk)
	if err != nil || !check.Matches || len(check.Rebuilt.Lots) < 2 {
		t.Fatal(check, err)
	}
	due, err := postgres.New(d.b).DueRisk(ctx, "issuer", risk.TradingDesk, at(60), postgres.RiskWake{}, 10)
	if err != nil || len(due) != 0 {
		t.Fatal("no automatic hedger may pick up a conversion position", due, err)
	}
	lots := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) (out string) {
		t.Helper()
		requireOK(t, q.QueryRow(ctx, "SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(l) ORDER BY instrument,revision) FROM position_lots l),(SELECT jsonb_agg(to_jsonb(h) ORDER BY instrument) FROM position_heads h))::text").Scan(&out))
		return out
	}
	online := lots(d.b)
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	// Only the replay of the lots, on the state that it was written for.
	_, err = tx.Exec(ctx, convertReplay)
	requireOK(t, err)
	if again := lots(tx); again != online {
		t.Fatalf("the replay differs:\n%s\n%s", online, again)
	}
}

// Rebuild every lot with the function that also applies the online ones.
const convertReplay = `CREATE TEMP TABLE replayed AS SELECT h.entity_id,h.instrument,0::bigint AS n,0::numeric AS total FROM position_heads h;
 DELETE FROM position_lots;
 DO $$ DECLARE step record; was numeric; r record; BEGIN
  FOR r IN SELECT * FROM replayed LOOP
   was := 0;
   FOR step IN SELECT l AS leg,e.confirmed_us FROM risk_legs l JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
     WHERE l.entity_id=r.entity_id AND l.instrument=r.instrument ORDER BY l.revision LOOP
    SELECT * INTO STRICT r.n,r.total FROM advance_position_lots(step.leg,step.confirmed_us,was,r.n,r.total);
    was := (step.leg).net;
   END LOOP;
   ALTER TABLE position_heads DISABLE TRIGGER USER;
   UPDATE position_heads h SET lot_count=r.n,lot_total=r.total,net=was WHERE h.entity_id=r.entity_id AND h.instrument=r.instrument;
  END LOOP;
 END $$;`

// The same position seen from the desks. A real conversion takes nothing from what
// an institution may add, does not stop its quotes when the coin has no price, and
// is never offered to the automatic hedger. The decision records it apart.
func TestWalletConvertDesk(t *testing.T) {
	b := walletBoard(t, convertMigration)
	d := &walletTables{database: b.database}
	d.users(t)
	d.run(t, walletAccountRows, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',v.key,v.category,v.owner,v.sub,c,'WALLET' FROM (VALUES ('wallet:bank','BANK','pool','va_pool'),('wallet:w1','CLIENT','w1','wallet_available')) v(key,category,owner,sub),unnest(ARRAY['USD','USDT']) c`, convertAccounts, unexplained,
		postWallet("WALLET_DEPOSIT", "cash-1", "credit", "USD", "D wallet:bank 10000", "C wallet:w1 10000"), explained,
	)
	anchor(t, d.database)
	d.run(t, convertTerms("BUY", "1"), convertQuote("q1", "w1", "BUY", "2000"))
	s, req := b.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY", Quantity: "0.05"}
	coin := func(o catalog.Observation) { s.Observations["USDT"] = o }
	priced := s.Observations["USDT"]
	before := orderQuote(t, d.database, s, req, nil)
	d.exchange(t, "C1", "q1", orderClock(t, d.database))
	expect(t, d.b, "(SELECT net<-1900 AND wake_us>0 FROM positions WHERE instrument='USDT/USD')")

	// The institutions trade in the coin, so without its range they have no price
	// of their own. That is not about the conversion.
	coin(catalog.Observation{})
	orderQuote(t, d.database, s, req, orders.ErrUnavailable)
	apply(t.Context(), d.a, executeOrder(s, orders.Intent{ClientOrderID: "unpriced", QuoteID: before.QuoteID, Quantity: "0.05", SeenPrice: before.Levels[0].Price}, new(orders.Receipt))).check(t, orders.ErrUnavailable, false)
	priced.High = units(t, "1.0005")
	coin(priced)
	q := orderQuote(t, d.database, s, req, nil)
	apply(t.Context(), d.a, executeOrder(s, orders.Intent{ClientOrderID: "beside", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}, new(orders.Receipt))).check(t, nil, false)
	// A short coin is noted at its ask, and is no part of the gross of the next trade.
	expect(t, d.b, `(SELECT a.detail->>'other_usd'='0' AND a.detail->'portfolio'='{}' AND a.detail #>> '{apart,USDT/USD,USDPerBase}'='1.0005' AND (a.detail #>> '{apart,USDT/USD,Quantity}')::numeric=p.net
 FROM risk_actions a,positions p WHERE a.instrument='BTC/USDT' AND p.instrument='USDT/USD' ORDER BY a.id DESC LIMIT 1)`)
	wakes, err := postgres.New(d.a).DueRisk(t.Context(), "issuer", risk.TradingDesk, orderClock(t, d.database).Add(time.Hour), postgres.RiskWake{}, 5)
	if err != nil || len(wakes) != 1 || wakes[0].Key != btcRisk {
		t.Fatal("only the desk's own position is for the hedger", wakes, err)
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM hedge_plans WHERE instrument='USDT/USD')")

	// Without a range that is good enough only the conversions end.
	d.run(t, convertQuote("q2", "w1", "BUY", "20"), brokenBook)
	if err := d.try(t.Context(), d.a, convert("C2", "q2", "w1").sql()); !refusedBy(err, "LP013 wallet_convert_market") {
		t.Fatal("a conversion without a range", err)
	}
	q = orderQuote(t, d.database, s, req, nil)
	apply(t.Context(), d.a, executeOrder(s, orders.Intent{ClientOrderID: "goes-on", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}, new(orders.Receipt))).check(t, nil, false)
	expect(t, d.b, "(SELECT count(*)=1 AND NOT bool_or(halted) FROM execution_controls)")
}

// Conversions change neither what an institution owes nor what its desks hold.
// Customers who convert hand dollars to the company or take them. That is no
// dollar trade of the institutions: it neither uses up their limit nor makes room
// in it. The page still shows what the company holds in all.
func TestWalletConvertNetUSD(t *testing.T) {
	for _, tc := range []struct{ direction, increase, reduce, along, against string }{
		{"LONG", "BUY", "SELL", "BUY", "SELL"}, {"SHORT", "SELL", "BUY", "SELL", "BUY"},
	} {
		t.Run(tc.direction, func(t *testing.T) {
			b := prepareAnchor(t, true)
			s := b.scope
			d := &walletTables{database: b.database}
			laterMigrations(t, b.database, "00030_policy_board", convertMigration)
			id := ops.ResourceID(s.Entity, "USD_"+tc.direction, s.Institution, s.Subject, anchoredPair)
			b.approval.Choices[id] = []string{"600", "800"}
			b.op.Grants = append(b.op.Grants, id)
			requireOK(t, b.importPolicy(t, b.approval))
			d.users(t)
			d.run(t, walletAccountRows, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',v.key,v.category,v.owner,v.sub,c,'WALLET' FROM (VALUES ('wallet:bank','BANK','pool','va_pool'),('wallet:w1','CLIENT','w1','wallet_available')) v(key,category,owner,sub),unnest(ARRAY['USD','USDT']) c`, convertAccounts, unexplained,
				postWallet("WALLET_DEPOSIT", "cash-1", "credit", "USD", "D wallet:bank 10000", "C wallet:w1 10000"),
				postWallet("WALLET_DEPOSIT", "cash-2", "credit", "USDT", "D wallet:bank 10000", "C wallet:w1 10000"), explained,
			)
			anchor(t, d.database)
			d.run(t, convertTerms("BUY", "1")+convertTerms("SELL", "1"))
			swap := func(id, side, from string) {
				t.Helper()
				d.run(t, convertQuote("q-"+id, "w1", side, from))
				d.exchange(t, "C-"+id, "q-"+id, orderClock(t, d.database))
			}
			quote := func(side, qty string, want error) orders.Quote {
				t.Helper()
				return orderQuote(t, b.database, s, orders.Request{Pair: anchoredPair, Side: side, Quantity: qty}, want)
			}
			trade := func(id, side, qty string) (fill orders.Receipt) {
				t.Helper()
				q := quote(side, qty, nil)
				apply(t.Context(), d.a, executeOrder(s, orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: qty, SeenPrice: q.Levels[0].Price}, &fill)).check(t, nil, false)
				return fill
			}
			dollars := func(where string) (sum string) {
				t.Helper()
				requireOK(t, d.b.QueryRow(t.Context(), "SELECT trim_scale(coalesce(sum(balance),0))::text FROM ledger_accounts WHERE currency='USD' AND category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN','CUSTODY')"+where).Scan(&sum))
				return sum
			}
			show := func(warned bool) {
				t.Helper()
				r := opsGet(t, b.database, netReader(s.Entity), ops.Query{Resource: "risk"}, "").(ops.Risk)
				own, found := strings.TrimPrefix(dollars(" AND business_scope='OTC'"), "-"), false
				for _, a := range r.Alerts {
					if strings.HasPrefix(a.ID, "USD-") {
						found = true
						if a.ID != "USD-"+tc.direction || !strings.Contains(a.Text, "机构美元净") || !strings.Contains(a.Text, " "+own+" USD") {
							t.Fatal("the warning counts the conversions", a, own)
						}
					}
				}
				if found != warned {
					t.Fatal("wrong warning beside a conversion", r.Alerts)
				}
				for _, row := range r.Balances {
					if row.Asset == "USD" && (row.Net == nil || *row.Net != dollars("") || dollars("") == dollars(" AND business_scope='OTC'")) {
						t.Fatal("the page hides what the company holds", row)
					}
				}
			}
			// 2000 dollars the same way are far above the limit of 800.
			change := func(value string) {
				t.Helper()
				r := b.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)[0]
				_, err := b.call(t, board.Change{OperationID: "limit-" + value, ResourceID: id, ExpectedVersion: r.Version, OldValue: r.Value, Value: value, Reason: "recheck dollar gate"})
				requireOK(t, err)
			}
			change("800")
			swap("along", tc.along, "2000")
			show(false)
			trade("beside", tc.increase, "0.01")
			show(false)
			// At their own limit, 4000 dollars the other way make no room.
			change("600")
			quote(tc.increase, "0.001", orders.ErrLimit)
			show(true)
			swap("against", tc.against, "4000")
			quote(tc.increase, "0.001", orders.ErrLimit)
			show(true)
			trade("back", tc.reduce, "0.008")
			show(false)
			quote(tc.increase, "0.001", nil)
		})
	}
}

func TestWalletConvertRecon(t *testing.T) {
	b := walletBoard(t, convertMigration)
	d := &walletTables{database: b.database}
	b.stopAndAck(t)
	before := b.institutional(t, "before")
	// The limit of the institutions leaves conversions out, so it needs no price for them.
	evaluate := func(marks map[string]risk.Mark) string {
		t.Helper()
		var out risk.Decision
		in := riskCase(t, btcRisk, 0)
		in.At = orderClock(t, d.database)
		apply(t.Context(), d.a, riskRun(in, marks, &out)).check(t, nil, false)
		return fmt.Sprint(out.Reason, out.Sendable, out.BlockBuy, out.BlockSell, out.StopLatched, out.Alarm)
	}
	alone := evaluate(nil)
	var controls string
	read := func() (out string) {
		t.Helper()
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(u) ORDER BY to_jsonb(u)) FROM capacity_usage u),(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM capacity_holds h),
  (SELECT jsonb_agg(to_jsonb(o) ORDER BY o.id) FROM obligations o),(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM position_events p),(SELECT jsonb_agg(to_jsonb(p)) FROM positions p WHERE instrument='BTC/USDT'))::text`).Scan(&out))
		return out
	}
	controls = read()
	d.users(t)
	d.run(t, walletAccountRows, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 SELECT 'issuer',v.key,v.category,v.owner,v.sub,c,'WALLET' FROM (VALUES ('wallet:bank','BANK','pool','va_pool'),('wallet:w1','CLIENT','w1','wallet_available')) v(key,category,owner,sub),unnest(ARRAY['USD','USDT']) c`, convertAccounts, unexplained,
		postWallet("WALLET_DEPOSIT", "cash-1", "credit", "USD", "D wallet:bank 10000", "C wallet:w1 10000"), explained,
		"INSERT INTO execution_controls SELECT 'issuer',max(revision)+1,'again','manager','','session-9',false,max(revision),ARRAY['spot-1'] FROM execution_controls",
	)
	anchor(t, d.database)
	d.run(t, convertTerms("BUY", "1"), convertQuote("q1", "w1", "BUY", "200")+convertQuote("q2", "w1", "BUY", "300"))
	d.exchange(t, "C1", "q1", orderClock(t, d.database))
	d.exchange(t, "C2", "q2", orderClock(t, d.database))
	if read() != controls {
		t.Fatal("a conversion changed an institutional limit, claim or position")
	}
	metric := func(check, asset string) (out string) {
		t.Helper()
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT coalesce(jsonb_agg(jsonb_build_array(m->>'value',m->>'compare'))::text,'none') FROM jsonb_array_elements(recon_spot_net('issuer',recon_material('issuer','[]'))->'Metrics') m
  WHERE m->>'Check'=$1 AND m->>'asset'=$2 AND m->>'field' IN ('NET','TRADING','POSITION')`, check, asset).Scan(&out))
		return out
	}
	var net string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT trim_scale(net)::text FROM positions WHERE instrument='USDT/USD'").Scan(&net))
	pair := `[["` + net + `", "` + net + `"]]`
	if got := metric("RECON-01", "USDT/USD"); got != pair {
		t.Fatal("RECON-01 does not rebuild the conversions", got, pair)
	}
	if got := metric("RECON-06", "USDT/USD"); got != pair {
		t.Fatal("RECON-06 changed", got, pair)
	}
	if got := metric("RECON-05", "USDT/USD"); got != "none" {
		t.Fatal("there is no institutional desk to compare", got)
	}
	for want, marks := range map[string]map[string]risk.Mark{"": nil, "1": {usdtRisk.Instrument: flat(t, "1")}} {
		// More dollars than the institutions may hold in all change nothing for them.
		if got := evaluate(marks); got != alone {
			t.Fatal("a conversion changed the decision for an institution", got, alone)
		}
		expect(t, d.b, "(SELECT detail->'portfolio'='{}' AND detail->>'other_usd'='0' AND detail #>> '{apart,USDT/USD,USDPerBase}'=$1 FROM risk_actions WHERE instrument='BTC/USDT' ORDER BY id DESC LIMIT 1)", want)
	}
	d.run(t, "INSERT INTO execution_controls SELECT 'issuer',max(revision)+1,'pause','manager','DRILL','',true,0,ARRAY['spot-1'] FROM execution_controls;INSERT INTO execution_acks SELECT 'issuer',max(revision),'spot-1',(extract(epoch FROM clock_timestamp())*1000000)::bigint FROM execution_controls")
	after := b.institutional(t, "after")
	if after.Trading != before.Trading || after.Spot != before.Spot || after.Accounts != before.Accounts {
		t.Fatalf("a conversion changed an institutional comparison:\n%s\n%s", before.Trading, after.Trading)
	}
	for tab := range before.Balances {
		if len(after.Balances[tab]) != len(before.Balances[tab]) {
			t.Fatal("a conversion changed the balances", tab)
		}
	}
	report := boardCapture(t, d.database, "converted")
	for _, f := range report.Findings {
		if f.Check == recon.Movement || f.Check == recon.Rolling || f.Check == recon.Trial || f.Asset == "USDT/USD" {
			t.Error("unexpected finding", f)
		}
	}
	// The same on the instrument that the desks do trade. Only the position and
	// its legs matter here, so the pair rule of the orders is left out.
	desk := metric("RECON-05", "BTC/USDT")
	requireOK(t, func() error {
		_, err := d.a.Exec(t.Context(), `SET session_replication_role=replica;
  INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload) VALUES('issuer','WALLET','mixed',1000,'{}');
  INSERT INTO risk_legs SELECT 'issuer',h.instrument,h.revision+1,e.id,0.02,70000,-1400,0,'',0,0,0,h.net+0.02,h.average,h.open_cost,h.realized FROM position_heads h,risk_events e WHERE h.instrument='BTC/USDT' AND e.reference='mixed';
  UPDATE position_heads SET net=net+0.02,lot_total=abs(net+0.02),revision=revision+1 WHERE instrument='BTC/USDT';
  SET session_replication_role=origin`)
		return err
	}())
	if got := metric("RECON-05", "BTC/USDT"); got != desk || desk == "none" || strings.Contains(desk, "UNMAPPED") {
		t.Fatal("a wallet leg reached the comparison of the desks", desk, got)
	}
	if got := metric("RECON-01", "BTC/USDT"); got == metric("RECON-06", "BTC/USDT") {
		t.Fatal("a leg without its order must show", got)
	}
}
