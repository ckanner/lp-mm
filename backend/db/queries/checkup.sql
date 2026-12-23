-- name: InspectSettings :one
-- One read-only snapshot. Do not select raw bank, address or operator fields.
WITH policies AS (
 SELECT DISTINCT ON(institution_id,subject_id,pair) institution_id,subject_id,pair,revision,definition
 FROM trading_policies WHERE entity_id=sqlc.arg(entity) ORDER BY institution_id,subject_id,pair,revision DESC
), candidate_routes AS (
 SELECT DISTINCT r.route FROM policies p
 CROSS JOIN LATERAL jsonb_array_elements(
   CASE WHEN jsonb_typeof(p.definition->'Routes')='array' THEN p.definition->'Routes' ELSE '[]'::jsonb END
 ) r(route) WHERE NOT coalesce((r.route->>'Disabled')::boolean,false)
), config AS (
 -- Check the feed before applying the account schedule, as readBooks does.
 -- A malformed live feed can abort all quotes. Over-limit or empty feed
 -- sides need no raw levels: the shared decoder rejects an empty book.
 -- Compare actual product terms with the approved runtime, independently
 -- of the diagnostic payload and of banks registered after that approval.
 SELECT v.revision,v.payload,
   jsonb_build_object('Rate',p.profile->'AnchorRate','Lower',p.profile->'DepegLower',
     'Upper',p.profile->'DepegUpper','BankCurrencies',p.profile->'BankCurrencies') AS approved_anchor,(
   SELECT jsonb_agg(CASE WHEN m.active AND m.sequence_no>0 AND b.levels IS NOT NULL THEN
    jsonb_build_object('Route',r.route,'Source',s.src,'UntilUS',p.profile->'UntilUS',
      'Revision',m.revision,'Generation',m.generation,'SequenceNo',m.sequence_no,
      'OpenedUS',m.opened_us,'CapturedUS',m.captured_us,'Definition',h.definition,
      'WithinDepth',size.bids BETWEEN 1 AND lim.maximum AND size.asks BETWEEN 1 AND lim.maximum,
      'Levels',CASE WHEN size.bids BETWEEN 1 AND size.feed AND size.asks BETWEEN 1 AND size.feed THEN b.levels END,
      -- Keep registered keys even when unusable: lockBooks selects
      -- the feed before readBooks checks HedgeFreeStock. No hold is
      -- excluded for a new request. Both views use the statement cut.
      'Stock',(
        SELECT coalesce(jsonb_object_agg(i.asset,CASE
          WHEN NOT i.refresh_required AND i.observed_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
           AND i.expires_us>(extract(epoch FROM statement_timestamp())*1000000)::bigint
           AND NOT EXISTS(SELECT FROM hedge_review_accounts x
             WHERE (x.entity_id,x.venue,x.venue_account)=(i.entity_id,i.venue,i.venue_account))
          THEN trim_scale(least(i.available,a.balance)-coalesce((SELECT sum(h.held) FROM hedge_holds h
            WHERE (h.entity_id,h.venue,h.venue_account,h.asset)=(i.entity_id,i.venue,i.venue_account,i.asset)
              AND h.held>0),0))::text END),'{}'::jsonb)
        FROM hedge_inventory i JOIN ledger_accounts a
          ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
        WHERE i.entity_id=v.entity_id AND i.venue=m.venue
          AND i.venue_account=r.route->>'Account' AND i.ledger_key=r.route->>'Inventory'
          AND i.asset IN (split_part(m.pair,'/',1),split_part(m.pair,'/',2)))
    ) END ORDER BY r.route)
   -- Customer routes select the feed before Source checks the approval.
   -- A later withdrawal of a source does not retire its feed session.
   FROM candidate_routes r
   LEFT JOIN jsonb_array_elements(p.profile->'Sources') s(src)
     ON s.src->>'Venue'=r.route->>'Venue' AND s.src->>'Instrument'=r.route->>'Pair'
    AND s.src->>'Account'=r.route->>'Account' AND s.src->>'Inventory'=r.route->>'Inventory'
   LEFT JOIN market_heads m ON m.venue=r.route->>'Venue' AND m.pair=r.route->>'Pair'
   LEFT JOIN market_books b USING(venue,pair,generation,sequence_no)
   LEFT JOIN market_source_versions h USING(venue,pair,revision)
   CROSS JOIN LATERAL (SELECT s.src->'Schedules'->(s.src->>'Schedule') AS schedule) cap
   CROSS JOIN LATERAL (SELECT least(1000,coalesce((h.definition->>'MaxLevels')::int,0)) AS feed,
     CASE WHEN jsonb_typeof(b.levels->'Bids')='array' THEN jsonb_array_length(b.levels->'Bids') ELSE 0 END AS bids,
     CASE WHEN jsonb_typeof(b.levels->'Asks')='array' THEN jsonb_array_length(b.levels->'Asks') ELSE 0 END AS asks) size
   CROSS JOIN LATERAL (SELECT least(size.feed,coalesce((cap.schedule->>'MaxLevels')::int,0)) AS maximum) lim
 ) AS route_books
 FROM ops_check_settings v
 JOIN ops_policy_versions p ON p.entity_id=v.entity_id AND p.revision=v.revision::bigint
 WHERE v.entity_id=sqlc.arg(entity)::text
), products AS (
 SELECT DISTINCT ON(institution_id,pair) institution_id,pair,revision,definition
 FROM instrument_versions WHERE entity_id=sqlc.arg(entity) ORDER BY institution_id,pair,revision DESC
), fiat AS (
 SELECT DISTINCT ON(currency) currency,revision,enabled FROM fiat_versions
 WHERE entity_id=sqlc.arg(entity) ORDER BY currency,revision DESC
), users AS (
 SELECT institution_id FROM capacity_usage WHERE entity_id=sqlc.arg(entity)
 UNION SELECT institution_id FROM budget_heads WHERE entity_id=sqlc.arg(entity) AND institution_id<>''
 UNION SELECT institution_id FROM products WHERE definition->>'Enabled'='true'
), external AS (
 SELECT e.id,e.kind,e.provider,e.account_alias,e.revision,coalesce(d.active,false) AS enabled,
  (SELECT jsonb_agg(jsonb_build_object('Role',b.role,'Category',a.category,
    'Key',b.account_key,'Owner',a.owner_key,'Subaccount',a.subaccount,'Currency',b.currency,
    'Active',a.registry_active AND coalesce(cc.active,false),'Revision',a.registry_revision)
    ORDER BY b.role,b.currency,b.account_key)
   FROM registry_bindings b LEFT JOIN ledger_accounts a
    ON (b.entity_id,b.account_key,b.currency)=(a.entity_id,a.account_key,a.currency)
   LEFT JOIN registry_codes cc ON cc.entity_id=b.entity_id AND cc.kind='CURRENCY' AND cc.code=b.currency
   WHERE b.entity_id=e.entity_id AND b.external_id=e.id) AS accounts
 FROM registry_externals e LEFT JOIN registry_codes d ON d.entity_id=e.entity_id AND d.code=e.provider
    AND ((e.kind='BANK' AND d.kind='CHANNEL' AND d.channel_type='BANK') OR (e.kind<>'BANK' AND d.kind='VENUE'))
 WHERE e.entity_id=sqlc.arg(entity) AND e.active
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS captured,
 jsonb_build_object('Entity',sqlc.arg(entity)::text,'SettingsRevision',(SELECT revision FROM config),
 'ApprovedAnchor',(SELECT approved_anchor FROM config),
 'Profile',(SELECT payload FROM config),'RouteBooks',(SELECT route_books FROM config),
 'Single',(SELECT policy->>'Single' FROM budget_heads WHERE entity_id=sqlc.arg(entity) AND institution_id='' AND asset=''),
 'Currency',(SELECT policy->>'Currency' FROM budget_heads WHERE entity_id=sqlc.arg(entity) AND institution_id='' AND asset=''),
 'RegistryRevision',(SELECT max(id) FROM registry_events WHERE entity_id=sqlc.arg(entity)),
 'Products',(SELECT jsonb_agg(jsonb_build_object('Party',p.institution_id,'Pair',p.pair,'Revision',p.revision,
   'Enabled',p.definition->'Enabled','Spot',p.definition->>'Spot','FX',p.definition->>'FX',
   'Settlement',p.definition #>> '{Settlement,Asset}','Rate',p.definition #>> '{Settlement,Rate}',
   'Lower',p.definition #>> '{Settlement,Lower}','Upper',p.definition #>> '{Settlement,Upper}',
   'PermitAnchor',p.definition #> '{Settlement,PermitAnchor}') ORDER BY p.institution_id,p.pair) FROM products p),
 'Policies',(SELECT jsonb_agg(jsonb_build_object('Party',p.institution_id,'Subject',p.subject_id,
    'MissingAccounts',EXISTS(SELECT FROM risk_books rb WHERE rb.entity_id=sqlc.arg(entity) AND to_jsonb(rb)->'ops_policy' IS NOT NULL)
      AND (4<>(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.category='CLIENT'
        AND a.owner_key=p.institution_id AND a.currency=ANY(string_to_array(p.pair,'/')) AND a.registry_active
        AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
        AND (a.subaccount='UNALLOCATED' OR a.account_key=p.definition->>'ClientAccount'))
      OR 2<>(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=sqlc.arg(entity) AND a.category='TRADING'
        AND a.owner_key=sqlc.arg(entity) AND a.account_key=p.definition->>'TradingAccount'
        AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
        AND a.registry_active AND a.currency=ANY(string_to_array(p.pair,'/')))),
    'Pair',p.pair,'Revision',p.revision,'PairBPS',p.definition->>'PairBPS','GlobalBPS',p.definition->>'GlobalBPS',
    'Tiers',p.definition->'Tiers','Valuation',p.definition->'Valuation','CustomerBPS',p.definition->'CustomerBPS','Routes',p.definition->'Routes')
    ORDER BY p.institution_id,p.subject_id,p.pair) FROM policies p),
 'Customers',(SELECT jsonb_agg(jsonb_build_object('Party',u.institution_id,'Revision',h.revision,
    'Limit',CASE h.policy->>'Mode' WHEN 'CREDIT' THEN h.policy->>'CreditLine' WHEN 'DEPOSIT' THEN h.policy->>'Absolute' END,
    'Recipient',EXISTS(SELECT FROM registry_recipients r
     JOIN registry_codes c ON c.entity_id=r.entity_id AND c.kind='CHANNEL' AND c.code=r.channel AND c.active
     JOIN registry_codes v ON v.entity_id=r.entity_id AND v.kind='CURRENCY' AND v.code=r.currency AND v.active
     WHERE r.entity_id=sqlc.arg(entity) AND r.owner_kind='CUSTOMER' AND r.active AND r.party=u.institution_id))
   ORDER BY u.institution_id) FROM users u LEFT JOIN budget_heads h ON h.entity_id=sqlc.arg(entity)
     AND h.institution_id=u.institution_id AND h.asset=''),
 'Externals',(SELECT jsonb_agg(jsonb_build_object('ID',a.id,'Kind',a.kind,'Provider',a.provider,
    'Alias',a.account_alias,'Revision',a.revision,'Enabled',a.enabled,'Accounts',a.accounts) ORDER BY a.id) FROM external a),
 'Fiats',(SELECT jsonb_agg(jsonb_build_object('Currency',f.currency,'Revision',f.revision,'Enabled',f.enabled)
    ORDER BY f.currency) FROM fiat f))::jsonb AS snapshot;
