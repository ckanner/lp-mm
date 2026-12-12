-- +goose Up
-- All projections here are read-only. Never match postings by an approximate
-- amount/time window or use an order id outside its institution.
CREATE INDEX book_journal_clock ON journals(entity_id,created_at DESC,id DESC);
CREATE INDEX book_account_filter ON entries(entity_id,currency,account_key,journal_id);
CREATE INDEX book_party_entries ON ledger_accounts(entity_id,category,owner_key,currency);
CREATE VIEW ops_book_heads AS
 SELECT j.entity_id,j.id,j.created_at,j.line_count,
  CASE WHEN j.reverses_journal_id IS NOT NULL OR j.event_kind IN ('CLIENT_TRADE','VENUE_FILL','ALLOCATION') THEN j.event_kind ELSE coalesce(m.kind,j.event_kind) END AS kind,
  coalesce(j.reverses_journal_id,j.id) AS root_id,
  j.reverses_journal_id AS reverses,r.id AS reversed_by,
  (ce.id IS NOT NULL OR EXISTS(
    SELECT FROM ops_movement_legs ml JOIN ops_movement_proofs mp USING(entity_id,proof)
    WHERE ml.entity_id=m.entity_id AND ml.operation_id=m.operation_id)) AS cash,
  coalesce(nullif(m.party,''),ce.institution_id,'') AS party,
  EXISTS(SELECT FROM settlement_actions a WHERE a.entity_id=ce.entity_id AND a.evidence_id=ce.id
    AND a.delta>0 AND NOT EXISTS(SELECT FROM settlement_actions v WHERE v.entity_id=a.entity_id AND v.corrects_id=a.id)) AS allocated,
  EXISTS(SELECT FROM deposit_lots d WHERE d.entity_id=j.entity_id AND d.journal_id=j.id AND (d.paid>0 OR d.frozen>0)) AS reserved
 FROM journals j LEFT JOIN journals r ON r.entity_id=j.entity_id AND r.reverses_journal_id=j.id
 LEFT JOIN ops_movements m ON m.entity_id=j.entity_id AND m.journal_id=coalesce(j.reverses_journal_id,j.id)
 LEFT JOIN cash_evidence ce ON ce.entity_id=j.entity_id AND ce.journal_id=coalesce(j.reverses_journal_id,j.id);
-- Direct links and separately labelled hedge triggers. A net hedge may cover
-- many customers. Its latest position revision is not a fill allocation.
CREATE VIEW ops_book_links AS
 WITH client_journals AS (
   SELECT p.entity_id,p.journal_id,p.customer_trade_id AS trade_id,'ORDER'::text AS relation
   FROM position_events p WHERE p.customer_trade_id IS NOT NULL
   UNION ALL
   SELECT a.entity_id,a.journal_id,o.trade_id,'ORDER' FROM settlement_actions a
    JOIN obligations o ON o.entity_id=a.entity_id AND o.id=a.obligation_id WHERE a.journal_id IS NOT NULL
   UNION ALL
   SELECT e.entity_id,e.journal_id,o.trade_id,'ORDER' FROM cash_evidence e JOIN settlement_actions a
    ON a.entity_id=e.entity_id AND a.evidence_id=e.id JOIN obligations o ON o.entity_id=a.entity_id AND o.id=a.obligation_id
   UNION ALL
   SELECT p.entity_id,p.journal_id,t.id,'TRIGGER' FROM position_events p JOIN venue_fills f ON f.entity_id=p.entity_id AND f.id=p.venue_fill_id
    JOIN venue_orders v ON v.entity_id=f.entity_id AND v.id=f.order_id
    JOIN hedge_plans h ON h.entity_id=v.entity_id AND h.id=v.plan_id
    JOIN risk_legs l ON l.entity_id=h.entity_id AND l.instrument=h.instrument AND l.revision=h.position_revision
    JOIN risk_events ev ON ev.entity_id=l.entity_id AND ev.id=l.event_id AND ev.kind='CLIENT'
    JOIN customer_trades t ON t.entity_id=ev.entity_id AND t.id::text=ev.reference
   UNION ALL
   SELECT p.entity_id,p.journal_id,q.customer_trade_id,'TRIGGER' FROM position_events p JOIN venue_fills f ON f.entity_id=p.entity_id AND f.id=p.venue_fill_id
    JOIN venue_orders v ON v.entity_id=f.entity_id AND v.id=f.order_id JOIN hedge_tasks k ON k.entity_id=v.entity_id AND k.id=v.task_id
    JOIN position_events q ON q.entity_id=k.entity_id AND q.id=k.position_id WHERE q.customer_trade_id IS NOT NULL
 )
 SELECT x.entity_id,x.journal_id,x.relation AS kind,'O'||t.id AS ref,t.institution_id AS party
 FROM client_journals x JOIN customer_trades t ON t.entity_id=x.entity_id AND t.id=x.trade_id
 UNION ALL
 SELECT x.entity_id,x.journal_id,'CLIENT_ORDER',t.client_order_id,t.institution_id
 FROM client_journals x JOIN customer_trades t ON t.entity_id=x.entity_id AND t.id=x.trade_id
 UNION ALL
 SELECT x.entity_id,x.journal_id,'QUOTE',t.quote_id,t.institution_id
 FROM client_journals x JOIN customer_trades t ON t.entity_id=x.entity_id AND t.id=x.trade_id
 UNION ALL
 SELECT a.entity_id,a.journal_id,'OPERATION',c.operation_id,a.institution_id
 FROM settlement_actions a JOIN ops_commands c ON a.entity_id=c.entity_id AND a.actor=c.actor AND c.action='SETTLEMENT_ALLOCATE'
  AND a.operation_id='ops:'||left(encode(sha256(convert_to(c.actor,'UTF8')),'hex'),32)||'-'||c.operation_id
 WHERE a.journal_id IS NOT NULL
 UNION ALL
 SELECT p.entity_id,p.journal_id,'HEDGE','H-'||f.order_id,'' FROM position_events p
  JOIN venue_fills f ON f.entity_id=p.entity_id AND f.id=p.venue_fill_id
 UNION ALL
 SELECT p.entity_id,p.journal_id,'FILL','F-'||p.venue_fill_id,'' FROM position_events p WHERE p.venue_fill_id IS NOT NULL
 UNION ALL
 SELECT entity_id,journal_id,'OPERATION',operation_id,coalesce(party,'') FROM ops_movements
 UNION ALL
 SELECT p.entity_id,j.id,'OPERATION',c.operation_id,p.party FROM ops_receipts p JOIN ops_commands c
  ON c.entity_id=p.entity_id AND c.id=p.command_id JOIN journals j
  ON j.entity_id=p.entity_id AND coalesce(p.receipt->'journal'->>'id',p.receipt->'current'->>'journalId')='J-CASH-'||j.id
 UNION ALL
 SELECT a.entity_id,a.journal_id,'OBLIGATION','S-'||a.obligation_id,a.institution_id FROM settlement_actions a WHERE a.journal_id IS NOT NULL
 UNION ALL
 SELECT a.entity_id,a.journal_id,'JOURNAL','J-CASH-'||e.journal_id,a.institution_id FROM settlement_actions a JOIN cash_evidence e
  ON e.entity_id=a.entity_id AND e.id=a.evidence_id WHERE a.journal_id IS NOT NULL
 UNION ALL
 SELECT e.entity_id,e.journal_id,'EVIDENCE','V-'||e.id,e.institution_id FROM cash_evidence e
 UNION ALL
 SELECT s.entity_id,s.journal_id,'OBLIGATION','S-'||s.id,s.institution_id FROM obligations s;
CREATE VIEW ops_book_fees AS
 SELECT j.entity_id,j.id,j.created_at,e.currency,e.account_key,
  CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END AS amount,
  coalesce(v.venue,channel.venue,'') AS venue
 FROM journals j JOIN entries e ON j.entity_id=e.entity_id AND j.id=e.journal_id
 JOIN ledger_accounts a ON a.entity_id=e.entity_id AND a.account_key=e.account_key AND a.currency=e.currency
 LEFT JOIN position_events p ON p.entity_id=j.entity_id AND p.journal_id=coalesce(j.reverses_journal_id,j.id)
 LEFT JOIN venue_fills v ON v.entity_id=p.entity_id AND v.id=p.venue_fill_id
 LEFT JOIN ops_movements m ON m.entity_id=j.entity_id AND m.journal_id=coalesce(j.reverses_journal_id,j.id)
 -- For a registered transfer the independent evidence names the account
 -- actually debited for the fee. The receiving venue can pay it too.
 -- For legacy postings, accept only an exact, unambiguous counter-entry.
 -- A reversal uses the original charge with the sign of the new posting.
 LEFT JOIN LATERAL (
   SELECT CASE WHEN count(DISTINCT item.account_key)=1 THEN min(origin.owner_key) END AS venue
   FROM entries item JOIN ledger_accounts origin USING(entity_id,account_key,currency)
   WHERE item.entity_id=j.entity_id AND item.journal_id=coalesce(j.reverses_journal_id,j.id)
    AND origin.category IN ('VENUE','BANK','BROKER') AND item.currency=e.currency AND item.amount=e.amount
    AND (item.side=e.side)=(j.reverses_journal_id IS NOT NULL)
    AND (m.operation_id IS NULL OR EXISTS (
       SELECT FROM ops_movement_legs l JOIN ops_movement_proofs p USING(entity_id,proof)
       JOIN registry_bindings b ON b.entity_id=l.entity_id AND b.account_key=item.account_key AND b.currency=item.currency
       WHERE l.entity_id=m.entity_id AND l.operation_id=m.operation_id
       GROUP BY l.entity_id,l.operation_id
       HAVING bool_and(coalesce(p.body->>'Expense'=e.account_key AND p.body#>>'{Fee,ledgerKey}'=item.account_key
          AND p.body#>>'{Fee,externalId}'=b.external_id AND p.body#>>'{Fee,currency}'=item.currency
          AND p.body#>>'{Fee,amount}'=trim_scale(item.amount)::text,false))))
 ) channel ON true
 WHERE a.category='FEE';
-- One row per institution/currency. A receipt changes the net immediately;
-- its allocation reduces a gross leg only. Posted collateral is separate.
CREATE VIEW ops_book_customers AS
 WITH customer AS (
  SELECT a.entity_id,a.owner_key AS party,a.currency,sum(a.balance) AS balance,
   coalesce(sum(a.balance) FILTER (WHERE a.subaccount='UNALLOCATED'),0) AS unapplied
  FROM ledger_accounts a WHERE a.category='CLIENT' GROUP BY a.entity_id,a.owner_key,a.currency
 ), pending AS (
  SELECT e.entity_id,e.institution_id AS party,e.currency FROM cash_evidence e
   WHERE e.kind IN ('RECEIPT','DELIVERY') AND NOT EXISTS (
    SELECT FROM journals j WHERE j.entity_id=e.entity_id AND j.reverses_journal_id=e.journal_id)
    AND e.amount>coalesce((SELECT sum(a.delta) FROM settlement_actions a WHERE a.entity_id=e.entity_id AND a.evidence_id=e.id),0)
  GROUP BY e.entity_id,e.institution_id,e.currency
 ), source AS (
  SELECT s.*,d.notional,coalesce(r.filled_us,(extract(epoch FROM t.created_at)*1000000)::bigint) AS at_us
    FROM settlement_status s JOIN budget_decisions d ON s.entity_id=d.entity_id AND s.decision_id=d.id
    JOIN customer_trades t ON t.entity_id=s.entity_id AND t.id=s.trade_id
    LEFT JOIN order_receipts r ON r.entity_id=t.entity_id AND r.trade_id=t.id WHERE NOT s.released
 ), legs AS (
  SELECT s.entity_id,s.institution_id AS party,s.receive_currency AS currency,
   s.receivable-s.received AS inc,0::numeric AS outgo,s.at_us,s.review,
   jsonb_build_object('Notional',trim_scale(s.notional)::text,'Received',trim_scale(s.received)::text,
     'Due',trim_scale(s.receivable)::text) AS evidence,s.id
  FROM source s
  UNION ALL
  SELECT s.entity_id,s.institution_id,s.pay_currency,0,s.payable-s.delivered,s.at_us,s.review,NULL,s.id FROM source s
 ), totals AS (
  SELECT l.entity_id,l.party,l.currency,sum(l.inc) AS open_in,sum(l.outgo) AS open_out,
   min(l.at_us) FILTER(WHERE l.inc>0 OR l.outgo>0) AS oldest,bool_or(l.review<>'') AS disputed,
   jsonb_agg(l.evidence ORDER BY l.id) FILTER (WHERE l.evidence IS NOT NULL) AS claims
  FROM legs l GROUP BY l.entity_id,l.party,l.currency
 )
 SELECT c.entity_id,c.party,c.currency,trim_scale(c.balance)::text AS net,trim_scale(c.unapplied)::text AS unapplied,
  trim_scale(coalesce(t.open_in,0))::text AS open_in,trim_scale(coalesce(t.open_out,0))::text AS open_out,
  coalesce(t.oldest,0)::bigint AS oldest,coalesce(t.disputed,false) AS disputed,coalesce(t.claims,'[]'::jsonb) AS claims,
  (p.party IS NOT NULL OR c.unapplied<>0) AS pending
 FROM customer c LEFT JOIN totals t USING (entity_id,party,currency)
 LEFT JOIN pending p ON p.entity_id=c.entity_id AND p.party=c.party AND p.currency=c.currency
 WHERE c.balance<>0 OR c.unapplied<>0 OR p.party IS NOT NULL OR t.party IS NOT NULL;
-- Store the selection, size and digest without retaining another copy of
-- the financial data. The producing operator lives in ops_commands.
CREATE TABLE ops_book_exports (
 entity_id text NOT NULL, operation_id text NOT NULL,
 filters jsonb NOT NULL CHECK (jsonb_typeof(filters)='object' AND filters ? 'snapshot' AND filters ? 'tab'),
 row_count bigint NOT NULL CHECK (row_count >= 0),
 file_digest text NOT NULL CHECK (file_digest ~ '^[a-f0-9]{64}$'),
 PRIMARY KEY(entity_id,operation_id),
 FOREIGN KEY(entity_id,operation_id) REFERENCES ops_commands(entity_id,operation_id)
);
CREATE TRIGGER ops_export_immutable BEFORE UPDATE OR DELETE ON ops_book_exports
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
-- No rollback may erase a delivered file's filters or row count. Wait for
-- concurrent writers before deciding whether the table is empty.
LOCK TABLE ops_book_exports IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT FROM ops_book_exports) THEN
   RAISE EXCEPTION 'balance export evidence must be retained' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP TABLE ops_book_exports;
DROP VIEW ops_book_customers,ops_book_fees,ops_book_links,ops_book_heads;
DROP INDEX book_party_entries,book_account_filter,book_journal_clock;
