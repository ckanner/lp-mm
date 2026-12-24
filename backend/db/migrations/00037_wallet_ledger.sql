-- +goose Up
-- One ledger, two books. Existing accounts stay institutional (OTC). A wallet
-- balance is a claim on the company, so its customer accounts may be credited
-- or empty, never overdrawn. A company account may briefly go below zero when
-- the bank confirms a payment before its funding; reconciliation reports it.
LOCK TABLE ledger_accounts, journals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM journals WHERE left(event_kind,7)='WALLET_') THEN
        RAISE EXCEPTION 'reserved wallet event kind already posted' USING ERRCODE = 'LP005';
    END IF;
    IF EXISTS (SELECT FROM ledger_accounts WHERE left(account_key,7)='wallet:') THEN
        RAISE EXCEPTION 'reserved wallet key already in use' USING ERRCODE = 'LP005';
    END IF;
END;
$$;
-- +goose StatementEnd
ALTER TABLE ledger_accounts
    DROP CONSTRAINT ledger_accounts_category_check,
    ADD COLUMN business_scope text NOT NULL DEFAULT 'OTC',
    ADD CONSTRAINT ledger_accounts_category_check CHECK (category IN (
        'VENUE', 'CLIENT', 'TRADING', 'FEE', 'EQUITY', 'BANK', 'BROKER', 'MARGIN', 'CUSTODY')),
    ADD CONSTRAINT ledger_accounts_scope_check CHECK (business_scope IN ('OTC', 'WALLET')),
    -- Policies name a key without its currency, so one key serves one book.
    ADD CONSTRAINT ledger_wallet_keys CHECK ((business_scope = 'WALLET') = (left(account_key, 7) = 'wallet:')),
    ADD CONSTRAINT ledger_custody_scope CHECK (category <> 'CUSTODY' OR business_scope = 'WALLET'),
    ADD CONSTRAINT ledger_wallet_subaccounts CHECK (left(subaccount, 7) <> 'wallet_' OR business_scope = 'WALLET'),
    -- Venues, brokers and margin are institutional facts read by hedging,
    -- limits and reconciliation without regard to the business scope.
    ADD CONSTRAINT ledger_wallet_categories CHECK (business_scope <> 'WALLET' OR
        category IN ('CLIENT', 'BANK', 'CUSTODY', 'TRADING', 'FEE', 'EQUITY')),
    ADD CONSTRAINT ledger_wallet_clients CHECK (business_scope <> 'WALLET' OR category <> 'CLIENT' OR
        (subaccount IN ('wallet_available', 'wallet_withdraw_frozen', 'wallet_compliance_hold') AND balance <= 0));

DROP TRIGGER ledger_dimensions_immutable ON ledger_accounts;
CREATE TRIGGER ledger_dimensions_immutable
    BEFORE UPDATE OF id, entity_id, account_key, category, owner_key, subaccount, currency, business_scope
    OR DELETE ON ledger_accounts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_account_balances() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (TG_OP = 'INSERT' AND NEW.balance <> 0) OR
       (TG_OP = 'UPDATE' AND pg_trigger_depth() = 1) THEN
        RAISE EXCEPTION 'post a journal to change a balance' USING ERRCODE = 'LP003';
    END IF;
    -- Name the overdraft before the generic check constraint rejects it. The
    -- row is already locked, so this reads the last committed balance.
    IF TG_OP = 'UPDATE' AND NEW.business_scope = 'WALLET' AND NEW.category = 'CLIENT' AND NEW.balance > 0 THEN
        RAISE EXCEPTION 'insufficient wallet balance' USING ERRCODE = 'LP011';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION check_and_post_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    delta record;
    kind text := NEW.event_kind;
    touches_wallet boolean;
    only_wallet boolean;
BEGIN
    IF NOT EXISTS (SELECT FROM audit_events WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) THEN
        RAISE EXCEPTION 'missing journal audit' USING ERRCODE = 'LP004';
    END IF;
    IF (SELECT count(*) FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) <> NEW.line_count
       OR EXISTS (
           SELECT FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
           GROUP BY currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END) <> 0
       ) THEN
        RAISE EXCEPTION 'missing or unbalanced entries' USING ERRCODE = 'LP002';
    END IF;
    IF NEW.reverses_journal_id IS NOT NULL THEN
        IF NOT EXISTS (
            SELECT FROM journals WHERE entity_id = NEW.entity_id AND id = NEW.reverses_journal_id
              AND reverses_journal_id IS NULL AND line_count = NEW.line_count
        ) OR EXISTS (
            SELECT FROM entries e WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.id
              AND NOT EXISTS (
                SELECT FROM entries src WHERE src.entity_id = e.entity_id AND src.journal_id = NEW.reverses_journal_id
                  AND src.line_no = e.line_no AND src.account_key = e.account_key
                  AND src.currency = e.currency AND src.side <> e.side AND src.amount = e.amount
              )
        ) THEN
            RAISE EXCEPTION 'invalid reversal' USING ERRCODE = 'LP005';
        END IF;
    END IF;
    -- A wallet event posts only wallet accounts and nothing else ever does. A
    -- reversal answers for its original, already matched line by line above.
    IF NEW.reverses_journal_id IS NOT NULL THEN
        SELECT event_kind INTO STRICT kind FROM journals WHERE entity_id = NEW.entity_id AND id = NEW.reverses_journal_id;
    END IF;
    SELECT bool_or(a.business_scope = 'WALLET'), bool_and(a.business_scope = 'WALLET') INTO STRICT touches_wallet, only_wallet
    FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
    WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.id;
    IF touches_wallet <> only_wallet OR touches_wallet <> (left(kind, 7) = 'WALLET_') THEN
        RAISE EXCEPTION 'wallet and institutional books cannot mix' USING ERRCODE = 'LP012';
    END IF;
    -- Lock by the complete key in a stable order; debits are positive.
    FOR delta IN
        SELECT account_key, currency, sum(CASE side WHEN 'D' THEN amount ELSE -amount END) AS change
        FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
        GROUP BY account_key, currency ORDER BY account_key, currency
    LOOP
        UPDATE ledger_accounts SET balance = trim_scale(balance + delta.change)
        WHERE entity_id = NEW.entity_id AND account_key = delta.account_key AND currency = delta.currency;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'account disappeared' USING ERRCODE = 'LP006';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Routing keys are chosen by an approved template, not by an account id. The
-- posting check above would only refuse the trade after it was agreed.
-- +goose StatementBegin
CREATE FUNCTION reject_wallet_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT FROM unnest(ARRAY[NEW.definition->>'ClientAccount', NEW.definition->>'TradingAccount']
            || ARRAY(SELECT r->>'Inventory' FROM jsonb_array_elements(NULLIF(NEW.definition->'Routes', 'null'::jsonb)) r)) AS key
        WHERE left(key, 7) = 'wallet:'
    ) THEN
        RAISE EXCEPTION 'trading policy names a wallet account' USING ERRCODE = 'LP012';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER trading_policy_scope BEFORE INSERT ON trading_policies
    FOR EACH ROW EXECUTE FUNCTION reject_wallet_route();

-- Economic exposure spans both books. Everything below is institutional.
CREATE OR REPLACE VIEW currency_exposures AS
 SELECT entity_id,currency,
   sum(CASE WHEN category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN','CUSTODY') THEN balance ELSE 0 END) AS net,
   sum(CASE WHEN category='BANK' THEN balance ELSE 0 END) AS bank,
   sum(CASE WHEN category='BROKER' THEN balance ELSE 0 END) AS broker,
   sum(CASE WHEN category='VENUE' THEN balance ELSE 0 END) AS venue
 FROM ledger_accounts GROUP BY entity_id,currency;
CREATE OR REPLACE VIEW registry_account_view AS
 SELECT a.entity_id,a.id AS row_id,a.account_key,a.currency,a.category,a.owner_key,a.subaccount,
  COALESCE(b.role,CASE WHEN a.category='BROKER' AND a.subaccount LIKE '%.margin' THEN 'BROKER_MARGIN'
      WHEN a.category='BROKER' AND a.subaccount LIKE '%.position' THEN 'BROKER_POSITION' ELSE a.category END) AS role,
  b.external_id,trim_scale(a.balance)::text AS balance,a.registry_active AS active,
  a.registry_revision AS revision,a.registry_updated_at AS updated_at
 FROM ledger_accounts a LEFT JOIN registry_bindings b ON
  (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency)
 WHERE a.business_scope='OTC';
CREATE OR REPLACE VIEW ops_resume_state AS
 SELECT c.entity_id,c.revision,greatest(acks.last_ack,(b.ops_policy->>'ChangedUS')::bigint) AS verified_after,
   (b.ops_policy->>'UntilUS')::bigint AS policy_until,
   jsonb_build_object(
    'entity',c.entity_id,'halt',c.revision,'nodes',c.required,'acks',acks.receipts,'policy',b.ops_policy->'Revision',
    'positions',
    (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.instrument) FROM positions p WHERE p.entity_id=c.entity_id),
    'orders',(SELECT jsonb_agg(jsonb_build_array(o.id,o.venue,o.venue_account,o.client_order_id,o.pair,o.side,
       o.quantity,o.filled,o.in_flight,o.state,o.external_id,o.plan_id,o.fx_reference,o.limit_price,o.inventory_account,
       r.remote_id,r.applied_state,r.announced,r.terminal,r.review,r.trusted_seq,
       f.margin,f.fee_cap,fx.remote_id,fx.state,fx.filled) ORDER BY o.id)
     FROM venue_orders o
      LEFT JOIN LATERAL (SELECT * FROM hedge_reports z WHERE z.entity_id=o.entity_id AND z.order_id=o.id
                         ORDER BY z.id DESC LIMIT 1) r ON true
      LEFT JOIN fx_broker_holds f ON f.order_id=o.id
      LEFT JOIN LATERAL (SELECT * FROM fx_trade_received z WHERE z.order_id=o.id AND z.outcome IN ('APPLIED','STATUS')
                         ORDER BY z.id DESC LIMIT 1) fx ON true
     WHERE o.entity_id=c.entity_id AND o.state IN ('PENDING_SEND','SENDING','PARTIAL')),
    'holds',(SELECT jsonb_agg(jsonb_build_array(h.plan_id,h.asset,h.held,h.spent,h.stock_revision,
       p.instrument,p.side,p.quantity,p.venue,p.venue_account,p.client_order_id)
       ORDER BY h.plan_id,h.asset) FROM hedge_holds h JOIN hedge_plans p ON p.entity_id=h.entity_id AND p.id=h.plan_id WHERE h.entity_id=c.entity_id AND h.held>0),
    'inventory',(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.venue,i.venue_account,i.asset)
        FROM hedge_inventory i WHERE i.entity_id=c.entity_id),
    'accounts',(SELECT jsonb_agg(jsonb_build_array(e.id,e.revision,e.kind,e.provider,e.account_alias,e.active,
       a.account_key,a.currency,a.category,a.owner_key,a.subaccount,a.registry_revision,a.registry_active,a.balance,m.role)
       ORDER BY e.id,a.account_key,a.currency)
     FROM ledger_accounts a LEFT JOIN registry_bindings m USING(entity_id,account_key,currency)
       LEFT JOIN registry_externals e ON m.entity_id=e.entity_id AND m.external_id=e.id
     WHERE a.entity_id=c.entity_id AND a.category IN ('VENUE','BROKER','BANK')
       AND a.business_scope='OTC' AND a.registry_active),
    'brokers',(SELECT jsonb_agg(jsonb_build_array(x.id,x.venue,x.venue_account,x.pair,x.revision,x.generation,x.enabled,
       x.review,x.changed_us,z.id,z.cut_us,z.matched,z.base,z.counter,z.deposit,z.used,z.credit)
       ORDER BY x.id) FROM fx_trade_heads x
       LEFT JOIN LATERAL (SELECT * FROM fx_broker_checks q WHERE q.head_id=x.id ORDER BY q.cut_us DESC LIMIT 1) z ON true
       WHERE x.entity_id=c.entity_id),
    'reviews',(SELECT jsonb_agg(jsonb_build_array(v.venue,v.venue_account) ORDER BY v.venue,v.venue_account)
       FROM hedge_review_accounts v WHERE v.entity_id=c.entity_id)
   ) AS facts
 FROM execution_controls c JOIN risk_books b USING(entity_id)
 CROSS JOIN LATERAL (
    SELECT max(a.ack_us) AS last_ack,count(*) AS accepted,
       jsonb_agg(jsonb_build_array(a.node_id,a.ack_us) ORDER BY a.node_id) AS receipts
    FROM execution_acks a WHERE a.entity_id=c.entity_id AND a.revision=c.revision
     AND a.node_id=ANY(c.required) AND a.ack_us>=c.changed_us
 ) acks
 WHERE c.halted AND cardinality(c.required)>0 AND acks.accepted=cardinality(c.required)
   AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
   AND b.ops_policy->>'Blocked'='false' AND (b.ops_policy->>'Revision')::bigint>0
   AND (b.ops_policy->>'FromUS')::bigint<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
   AND (b.ops_policy->>'UntilUS')::bigint>(extract(epoch FROM statement_timestamp())*1000000)::bigint;
DROP TRIGGER resume_ledger ON ledger_accounts;
CREATE TRIGGER resume_ledger AFTER INSERT OR UPDATE ON ledger_accounts
 FOR EACH ROW WHEN (NEW.category IN ('VENUE','BROKER','BANK') AND NEW.business_scope='OTC') EXECUTE FUNCTION fence_resume_change();
DROP TRIGGER deny_invalid_account ON ledger_accounts;
CREATE TRIGGER deny_invalid_account AFTER UPDATE OF registry_active ON ledger_accounts
 FOR EACH ROW WHEN (NOT NEW.registry_active AND NEW.business_scope='OTC') EXECUTE FUNCTION invalidate_ops_policy();
CREATE OR REPLACE VIEW ops_book_heads AS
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
 LEFT JOIN cash_evidence ce ON ce.entity_id=j.entity_id AND ce.journal_id=coalesce(j.reverses_journal_id,j.id)
 -- Kind and scope are equivalent once posted. Testing the kind avoids
 -- reading the lines of every journal, and only a reversal needs a lookup.
 WHERE left(j.event_kind,7)<>'WALLET_' AND (j.reverses_journal_id IS NULL OR NOT EXISTS(
   SELECT FROM journals origin WHERE origin.entity_id=j.entity_id AND origin.id=j.reverses_journal_id
     AND left(origin.event_kind,7)='WALLET_'));
CREATE OR REPLACE VIEW ops_book_fees AS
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
 WHERE a.category='FEE' AND a.business_scope='OTC';
CREATE OR REPLACE VIEW ops_book_customers AS
 WITH customer AS (
  SELECT a.entity_id,a.owner_key AS party,a.currency,sum(a.balance) AS balance,
   coalesce(sum(a.balance) FILTER (WHERE a.subaccount='UNALLOCATED'),0) AS unapplied
  FROM ledger_accounts a WHERE a.category='CLIENT' AND a.business_scope='OTC' GROUP BY a.entity_id,a.owner_key,a.currency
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
-- Two long comparators and one snapshot need a single extra predicate each.
-- Rewrite the stored text so owner, security and search path stay as they are.
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ('recon_material(text,jsonb)',
         $q$FROM accounts WHERE category='TRADING' GROUP BY currency$q$,
         $q$FROM accounts WHERE category='TRADING' AND business_scope='OTC' GROUP BY currency$q$),
        ('recon_spot_net(text,jsonb)',
         $q$AND a.category='TRADING' AND a.currency=t.currency$q$,
         $q$AND a.category='TRADING' AND a.business_scope='OTC' AND a.currency=t.currency$q$),
        ('ops_recon_capture_banks()',
         $q$AND category='BANK' AND registry_active$q$,
         $q$AND category='BANK' AND business_scope='OTC' AND registry_active$q$)
    ) AS v(signature, old_text, new_text) LOOP
        body := pg_get_functiondef(fix.signature::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of %', fix.signature USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd

-- Trade material: the credit taken by the order and the rate stored with it.
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ('recon_material(text,jsonb)',
         $q$AND e.reference=t.id::text
 )
 SELECT$q$,
         $q$AND e.reference=t.id::text
    LEFT JOIN status s ON s.trade_id=t.id
    LEFT JOIN budget_decisions b ON b.entity_id=org AND b.id=s.decision_id
    LEFT JOIN capacity_holds h ON h.entity_id=org AND h.id=b.hold_id
 )
 SELECT$q$),
        ('recon_material(text,jsonb)',
         $q$e.payload AS booking$q$,
         $q$e.payload AS booking,
      jsonb_build_object('Notional',trim_scale(b.notional)::text,'Held',trim_scale(h.amount)::text,'Currency',h.currency,
       'AtUS',(extract(epoch FROM b.valued_at)*1000000)::bigint,'FX',b.evidence->'FX') AS charge$q$)
    ) AS v(signature, old_text, new_text) LOOP
        body := pg_get_functiondef(fix.signature::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of %', fix.signature USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd
-- End of trade material.

-- +goose Down
-- A wallet or custody account cannot be represented by the older schema.
LOCK TABLE ledger_accounts, journals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ('recon_material(text,jsonb)',
         $q$e.payload AS booking,
      jsonb_build_object('Notional',trim_scale(b.notional)::text,'Held',trim_scale(h.amount)::text,'Currency',h.currency,
       'AtUS',(extract(epoch FROM b.valued_at)*1000000)::bigint,'FX',b.evidence->'FX') AS charge$q$,
         $q$e.payload AS booking$q$),
        ('recon_material(text,jsonb)',
         $q$AND e.reference=t.id::text
    LEFT JOIN status s ON s.trade_id=t.id
    LEFT JOIN budget_decisions b ON b.entity_id=org AND b.id=s.decision_id
    LEFT JOIN capacity_holds h ON h.entity_id=org AND h.id=b.hold_id
 )
 SELECT$q$,
         $q$AND e.reference=t.id::text
 )
 SELECT$q$)
    ) AS v(signature, old_text, new_text) LOOP
        body := pg_get_functiondef(fix.signature::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of %', fix.signature USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM ledger_accounts WHERE business_scope <> 'OTC' OR category = 'CUSTODY') THEN
        RAISE EXCEPTION 'refusing to drop live wallet accounts' USING ERRCODE = 'LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
DO $patch$
DECLARE
    fix record;
    body text;
BEGIN
    FOR fix IN SELECT * FROM (VALUES
        ('recon_material(text,jsonb)',
         $q$FROM accounts WHERE category='TRADING' AND business_scope='OTC' GROUP BY currency$q$,
         $q$FROM accounts WHERE category='TRADING' GROUP BY currency$q$),
        ('recon_spot_net(text,jsonb)',
         $q$AND a.category='TRADING' AND a.business_scope='OTC' AND a.currency=t.currency$q$,
         $q$AND a.category='TRADING' AND a.currency=t.currency$q$),
        ('ops_recon_capture_banks()',
         $q$AND category='BANK' AND business_scope='OTC' AND registry_active$q$,
         $q$AND category='BANK' AND registry_active$q$)
    ) AS v(signature, old_text, new_text) LOOP
        body := pg_get_functiondef(fix.signature::regprocedure);
        IF length(body) - length(replace(body, fix.old_text, '')) <> length(fix.old_text) THEN
            RAISE EXCEPTION 'unexpected definition of %', fix.signature USING ERRCODE = 'LP005';
        END IF;
        EXECUTE replace(body, fix.old_text, fix.new_text);
    END LOOP;
END $patch$;
-- +goose StatementEnd
CREATE OR REPLACE VIEW ops_book_customers AS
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
CREATE OR REPLACE VIEW ops_book_fees AS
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
CREATE OR REPLACE VIEW ops_book_heads AS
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
DROP TRIGGER deny_invalid_account ON ledger_accounts;
CREATE TRIGGER deny_invalid_account AFTER UPDATE OF registry_active ON ledger_accounts
 FOR EACH ROW WHEN (NOT NEW.registry_active) EXECUTE FUNCTION invalidate_ops_policy();
DROP TRIGGER resume_ledger ON ledger_accounts;
CREATE TRIGGER resume_ledger AFTER INSERT OR UPDATE ON ledger_accounts
 FOR EACH ROW WHEN (NEW.category IN ('VENUE','BROKER','BANK')) EXECUTE FUNCTION fence_resume_change();
CREATE OR REPLACE VIEW ops_resume_state AS
 SELECT c.entity_id,c.revision,greatest(acks.last_ack,(b.ops_policy->>'ChangedUS')::bigint) AS verified_after,
   (b.ops_policy->>'UntilUS')::bigint AS policy_until,
   jsonb_build_object(
    'entity',c.entity_id,'halt',c.revision,'nodes',c.required,'acks',acks.receipts,'policy',b.ops_policy->'Revision',
    'positions',
    (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.instrument) FROM positions p WHERE p.entity_id=c.entity_id),
    'orders',(SELECT jsonb_agg(jsonb_build_array(o.id,o.venue,o.venue_account,o.client_order_id,o.pair,o.side,
       o.quantity,o.filled,o.in_flight,o.state,o.external_id,o.plan_id,o.fx_reference,o.limit_price,o.inventory_account,
       r.remote_id,r.applied_state,r.announced,r.terminal,r.review,r.trusted_seq,
       f.margin,f.fee_cap,fx.remote_id,fx.state,fx.filled) ORDER BY o.id)
     FROM venue_orders o
      LEFT JOIN LATERAL (SELECT * FROM hedge_reports z WHERE z.entity_id=o.entity_id AND z.order_id=o.id
                         ORDER BY z.id DESC LIMIT 1) r ON true
      LEFT JOIN fx_broker_holds f ON f.order_id=o.id
      LEFT JOIN LATERAL (SELECT * FROM fx_trade_received z WHERE z.order_id=o.id AND z.outcome IN ('APPLIED','STATUS')
                         ORDER BY z.id DESC LIMIT 1) fx ON true
     WHERE o.entity_id=c.entity_id AND o.state IN ('PENDING_SEND','SENDING','PARTIAL')),
    'holds',(SELECT jsonb_agg(jsonb_build_array(h.plan_id,h.asset,h.held,h.spent,h.stock_revision,
       p.instrument,p.side,p.quantity,p.venue,p.venue_account,p.client_order_id)
       ORDER BY h.plan_id,h.asset) FROM hedge_holds h JOIN hedge_plans p ON p.entity_id=h.entity_id AND p.id=h.plan_id WHERE h.entity_id=c.entity_id AND h.held>0),
    'inventory',(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.venue,i.venue_account,i.asset)
        FROM hedge_inventory i WHERE i.entity_id=c.entity_id),
    'accounts',(SELECT jsonb_agg(jsonb_build_array(e.id,e.revision,e.kind,e.provider,e.account_alias,e.active,
       a.account_key,a.currency,a.category,a.owner_key,a.subaccount,a.registry_revision,a.registry_active,a.balance,m.role)
       ORDER BY e.id,a.account_key,a.currency)
     FROM ledger_accounts a LEFT JOIN registry_bindings m USING(entity_id,account_key,currency)
       LEFT JOIN registry_externals e ON m.entity_id=e.entity_id AND m.external_id=e.id
     WHERE a.entity_id=c.entity_id AND a.category IN ('VENUE','BROKER','BANK') AND a.registry_active),
    'brokers',(SELECT jsonb_agg(jsonb_build_array(x.id,x.venue,x.venue_account,x.pair,x.revision,x.generation,x.enabled,
       x.review,x.changed_us,z.id,z.cut_us,z.matched,z.base,z.counter,z.deposit,z.used,z.credit)
       ORDER BY x.id) FROM fx_trade_heads x
       LEFT JOIN LATERAL (SELECT * FROM fx_broker_checks q WHERE q.head_id=x.id ORDER BY q.cut_us DESC LIMIT 1) z ON true
       WHERE x.entity_id=c.entity_id),
    'reviews',(SELECT jsonb_agg(jsonb_build_array(v.venue,v.venue_account) ORDER BY v.venue,v.venue_account)
       FROM hedge_review_accounts v WHERE v.entity_id=c.entity_id)
   ) AS facts
 FROM execution_controls c JOIN risk_books b USING(entity_id)
 CROSS JOIN LATERAL (
    SELECT max(a.ack_us) AS last_ack,count(*) AS accepted,
       jsonb_agg(jsonb_build_array(a.node_id,a.ack_us) ORDER BY a.node_id) AS receipts
    FROM execution_acks a WHERE a.entity_id=c.entity_id AND a.revision=c.revision
     AND a.node_id=ANY(c.required) AND a.ack_us>=c.changed_us
 ) acks
 WHERE c.halted AND cardinality(c.required)>0 AND acks.accepted=cardinality(c.required)
   AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
   AND b.ops_policy->>'Blocked'='false' AND (b.ops_policy->>'Revision')::bigint>0
   AND (b.ops_policy->>'FromUS')::bigint<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
   AND (b.ops_policy->>'UntilUS')::bigint>(extract(epoch FROM statement_timestamp())*1000000)::bigint;
CREATE OR REPLACE VIEW registry_account_view AS
 SELECT a.entity_id,a.id AS row_id,a.account_key,a.currency,a.category,a.owner_key,a.subaccount,
  COALESCE(b.role,CASE WHEN a.category='BROKER' AND a.subaccount LIKE '%.margin' THEN 'BROKER_MARGIN'
      WHEN a.category='BROKER' AND a.subaccount LIKE '%.position' THEN 'BROKER_POSITION' ELSE a.category END) AS role,
  b.external_id,trim_scale(a.balance)::text AS balance,a.registry_active AS active,
  a.registry_revision AS revision,a.registry_updated_at AS updated_at
 FROM ledger_accounts a LEFT JOIN registry_bindings b ON
  (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency);
CREATE OR REPLACE VIEW currency_exposures AS
 SELECT entity_id,currency,
   sum(CASE WHEN category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN') THEN balance ELSE 0 END) AS net,
   sum(CASE WHEN category='BANK' THEN balance ELSE 0 END) AS bank,
   sum(CASE WHEN category='BROKER' THEN balance ELSE 0 END) AS broker,
   sum(CASE WHEN category='VENUE' THEN balance ELSE 0 END) AS venue
 FROM ledger_accounts GROUP BY entity_id,currency;
DROP TRIGGER trading_policy_scope ON trading_policies;
DROP FUNCTION reject_wallet_route();
-- Replacing a function resets who it runs as. The service role cannot post
-- without the owner's rights, so keep them if this database had granted them.
SELECT set_config('lpmm.posting_definer', prosecdef::text, true) FROM pg_proc WHERE oid = 'check_and_post_journal()'::regprocedure;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION check_and_post_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    delta record;
BEGIN
    IF NOT EXISTS (SELECT FROM audit_events WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) THEN
        RAISE EXCEPTION 'missing journal audit' USING ERRCODE = 'LP004';
    END IF;
    IF (SELECT count(*) FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id) <> NEW.line_count
       OR EXISTS (
           SELECT FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
           GROUP BY currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END) <> 0
       ) THEN
        RAISE EXCEPTION 'missing or unbalanced entries' USING ERRCODE = 'LP002';
    END IF;
    IF NEW.reverses_journal_id IS NOT NULL THEN
        IF NOT EXISTS (
            SELECT FROM journals WHERE entity_id = NEW.entity_id AND id = NEW.reverses_journal_id
              AND reverses_journal_id IS NULL AND line_count = NEW.line_count
        ) OR EXISTS (
            SELECT FROM entries e WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.id
              AND NOT EXISTS (
                SELECT FROM entries src WHERE src.entity_id = e.entity_id AND src.journal_id = NEW.reverses_journal_id
                  AND src.line_no = e.line_no AND src.account_key = e.account_key
                  AND src.currency = e.currency AND src.side <> e.side AND src.amount = e.amount
              )
        ) THEN
            RAISE EXCEPTION 'invalid reversal' USING ERRCODE = 'LP005';
        END IF;
    END IF;
    -- Lock by the complete key in a stable order; debits are positive.
    FOR delta IN
        SELECT account_key, currency, sum(CASE side WHEN 'D' THEN amount ELSE -amount END) AS change
        FROM entries WHERE entity_id = NEW.entity_id AND journal_id = NEW.id
        GROUP BY account_key, currency ORDER BY account_key, currency
    LOOP
        UPDATE ledger_accounts SET balance = trim_scale(balance + delta.change)
        WHERE entity_id = NEW.entity_id AND account_key = delta.account_key AND currency = delta.currency;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'account disappeared' USING ERRCODE = 'LP006';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
DO $$
BEGIN
    IF current_setting('lpmm.posting_definer')::boolean THEN
        ALTER FUNCTION check_and_post_journal() SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
    END IF;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_account_balances() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (TG_OP = 'INSERT' AND NEW.balance <> 0) OR
       (TG_OP = 'UPDATE' AND pg_trigger_depth() = 1) THEN
        RAISE EXCEPTION 'post a journal to change a balance' USING ERRCODE = 'LP003';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER ledger_dimensions_immutable ON ledger_accounts;
CREATE TRIGGER ledger_dimensions_immutable
    BEFORE UPDATE OF id, entity_id, account_key, category, owner_key, subaccount, currency
    OR DELETE ON ledger_accounts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
ALTER TABLE ledger_accounts
    DROP CONSTRAINT ledger_wallet_clients,
    DROP CONSTRAINT ledger_wallet_categories,
    DROP CONSTRAINT ledger_wallet_subaccounts,
    DROP CONSTRAINT ledger_custody_scope,
    DROP CONSTRAINT ledger_accounts_scope_check,
    DROP CONSTRAINT ledger_wallet_keys,
    DROP CONSTRAINT ledger_accounts_category_check,
    DROP COLUMN business_scope,
    ADD CONSTRAINT ledger_accounts_category_check CHECK (category IN (
        'VENUE', 'CLIENT', 'TRADING', 'FEE', 'EQUITY', 'BANK', 'BROKER', 'MARGIN'));
