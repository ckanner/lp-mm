-- name: LockPolicyRegistry :one
SELECT entity_id FROM registry_guards WHERE entity_id=$1 FOR SHARE;

-- name: LockBoardQuote :one
INSERT INTO quote_guards(entity_id) VALUES ($1)
ON CONFLICT(entity_id) DO UPDATE SET entity_id=excluded.entity_id RETURNING entity_id;

-- name: LockSetupBudgets :exec
-- Quote and registry guards are already held. Lock the customer's root
-- before its direction and the entity's global limit, as in the order gate.
SELECT h.revision FROM budget_heads h
WHERE h.entity_id=sqlc.arg(entity) AND EXISTS (
 SELECT FROM risk_books b JOIN ops_policy_versions p ON p.entity_id=b.entity_id
  AND p.imported AND p.proof=b.ops_policy->>'Proof'
 CROSS JOIN LATERAL jsonb_array_elements(p.profile->'PairSetups') x(v)
 WHERE b.entity_id=h.entity_id AND h.institution_id=x.v->>'Party'
  AND h.asset IN ('',split_part(x.v->>'Pair','/',1))
  AND sqlc.arg(resource)::text='PAIR_SETUP-'||left(encode(sha256(convert_to(
   concat_ws('|',h.entity_id,'PAIR_SETUP',h.institution_id,'',x.v->>'Pair'),'UTF8')),'hex'),24)
)
ORDER BY h.institution_id,h.asset<>'' FOR UPDATE OF h;

-- name: SaveBoardPolicy :one
WITH saved AS (
 INSERT INTO ops_policy_versions(entity_id,revision,actor,proof,imported,profile,payload,changed_us)
 SELECT b.entity_id,sqlc.arg(revision)::bigint,sqlc.arg(actor),sqlc.arg(proof),sqlc.arg(imported),
        sqlc.arg(profile)::jsonb,sqlc.arg(payload),sqlc.arg(changed_us)::bigint FROM risk_books b
 WHERE b.entity_id=sqlc.arg(entity) AND coalesce((b.ops_policy->>'Revision')::bigint,0)=sqlc.arg(expected)::bigint
 AND least((sqlc.arg(profile)::jsonb->>'UntilUS')::bigint,nullif(sqlc.arg(setup_until)::bigint,0))>(extract(epoch FROM clock_timestamp())*1000000)::bigint
 RETURNING entity_id,revision,profile,changed_us
), reconsider AS (
 -- The caller already owns this entity's risk book. Limits, route status
 -- and cross-instrument exposure can all invalidate a waiting decision.
 -- Only move a wake forward. Lots retain the original confirmation times
 -- and deadlines, and risk calculation owns the next control revision.
 UPDATE positions p SET wake_us=s.changed_us FROM saved s
 WHERE p.entity_id=s.entity_id AND p.net<>0
   AND (p.wake_us=0 OR p.wake_us>s.changed_us)
)
-- Keep independent templates only in the immutable import. Quote and
-- hedge readers never deserialize candidate accounts or execution policies.
UPDATE risk_books b SET ops_policy=s.profile-'PairSetups' FROM saved s WHERE b.entity_id=s.entity_id RETURNING s.revision;

-- name: CaptureResumeCut :one
WITH cut AS (
 SELECT facts,(extract(epoch FROM statement_timestamp())*1000000)::bigint AS captured_us
 FROM ops_resume_state WHERE entity_id=$1 AND revision=$2
)
SELECT ops_resume_hash(facts,captured_us)::text AS fingerprint,captured_us,
 (facts||jsonb_build_object('captured_us',captured_us))::jsonb AS facts FROM cut;

-- name: LockResumeFacts :exec
SELECT pg_advisory_xact_lock(hashtextextended('lpmm/resume/'||sqlc.arg(entity)::text,0));

-- name: AddResumeProof :one
INSERT INTO ops_resume_proofs(entity_id,revision,proof,verifier,writer,required,until_us,captured_us,verified_us,fingerprint)
 SELECT x.entity_id,x.revision,sqlc.arg(proof),sqlc.arg(verifier),sqlc.arg(writer),sqlc.arg(nodes),
    sqlc.arg(until_us),sqlc.arg(captured_us),sqlc.arg(verified_us),sqlc.arg(fingerprint)::text
 FROM ops_resume_state x WHERE x.entity_id=sqlc.arg(entity) AND x.revision=sqlc.arg(revision)
 AND ops_resume_hash(x.facts,sqlc.arg(captured_us)::bigint)=sqlc.arg(fingerprint)::text
 AND x.verified_after<=sqlc.arg(captured_us)::bigint
 AND sqlc.arg(verified_us)::bigint<=(extract(epoch FROM clock_timestamp())*1000000)::bigint
 AND least(sqlc.arg(until_us)::bigint,x.policy_until)>(extract(epoch FROM clock_timestamp())*1000000)::bigint
 RETURNING revision;

-- name: LimitResume :exec
-- Conversions wait for a resume while they hold what the market waits for. It
-- ends as soon as a stop does, whichever lock it stands at.
SELECT set_config('lock_timeout', sqlc.arg(waiting)::text, true), set_config('transaction_timeout', sqlc.arg(altogether)::text, true);

-- name: FindResumeProof :one
SELECT p.writer,p.required,least(p.until_us,x.policy_until)::bigint AS until_us
 FROM ops_resume_proofs p JOIN ops_resume_state x USING(entity_id,revision)
 WHERE p.entity_id=$1 AND p.revision=$2 AND p.proof=$3 AND p.verifier<>sqlc.arg(actor)::text
 AND ops_resume_hash(x.facts,p.captured_us)=p.fingerprint
 AND p.captured_us>=x.verified_after AND p.verified_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint
 AND p.until_us>(extract(epoch FROM clock_timestamp())*1000000)::bigint;

-- name: PolicyBoardFrame :one
WITH RECURSIVE fiat AS (
 SELECT DISTINCT ON(currency) currency,revision,enabled FROM fiat_versions
 WHERE entity_id=sqlc.arg(entity) ORDER BY currency,revision DESC
), providers AS (
 SELECT e.id,e.provider,e.account_alias,e.kind,e.revision,e.active AND c.active AS enabled,
 -- Public quotes are retained per provider and pair, never per account.
 -- Only report a complete retained book inside this registration's lifetime,
 -- and of a pair that a current route of this entity names. The same venue also
 -- carries the market of the wallets, which says nothing about these prices.
 CASE WHEN sqlc.arg(venue_activity)::boolean THEN (
   SELECT max(m.captured_us) FROM market_heads m JOIN market_books b USING(venue,pair,generation,sequence_no)
   WHERE m.venue=e.provider AND m.captured_us>=(extract(epoch FROM e.created_at)*1000000)::bigint
    AND (e.disabled_at IS NULL OR m.captured_us<(extract(epoch FROM e.disabled_at)*1000000)::bigint)
    AND m.captured_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
    AND EXISTS (SELECT FROM registry_current_routes r CROSS JOIN LATERAL jsonb_array_elements(NULLIF(r.definition->'Routes','null'::jsonb)) x
      WHERE r.entity_id=e.entity_id AND x->>'Venue'=m.venue AND x->>'Pair'=m.pair)
 ) END AS latest,
 -- A server-accepted machine response is historical evidence of communication,
 -- not a promise of current availability. Never advance it on a manual review,
 -- unresolved FIX gap, resend duplicate, rejection or order conflict.
 CASE WHEN sqlc.arg(venue_activity)::boolean THEN (
   SELECT (extract(epoch FROM max(a.observed))*1000000)::bigint FROM (
    SELECT r.received_at AS observed
    FROM venue_orders o JOIN hedge_reports r ON (r.entity_id,r.order_id)=(o.entity_id,o.id)
    WHERE e.kind='CEX' AND (o.entity_id,o.venue,o.venue_account)=(e.entity_id,e.provider,e.account_alias)
     AND o.created_at>=e.created_at AND o.sending_at<=r.received_at
     AND r.channel IN ('PUSH','QUERY') AND r.outcome IN ('ACK','APPLIED') AND NOT r.review
     AND r.applied_state IN ('ACCEPTED','PARTIAL','FILLED','CANCELED') AND r.remote_id<>''
    UNION ALL
    SELECT r.recorded_at FROM fx_trade_heads h JOIN fx_trade_received r ON r.head_id=h.id
    LEFT JOIN venue_orders o ON (o.entity_id,o.id)=(h.entity_id,r.order_id)
    WHERE e.kind='BROKER' AND (h.entity_id,h.venue,h.venue_account)=(e.entity_id,e.provider,e.account_alias)
     AND r.original_us BETWEEN 0 AND r.sent_us
     AND coalesce(nullif(r.original_us,0),r.sent_us)>=(extract(epoch FROM e.created_at)*1000000)::bigint
     AND r.sent_us<=(extract(epoch FROM r.recorded_at)*1000000)::bigint
     -- A high Logon is stored with a ResendRequest in the same transaction.
     -- A later conflict can also advance next_in. It cannot clear that gap.
     AND ((r.outcome='LOGON' AND NOT EXISTS (
           SELECT FROM fx_trade_sent gap WHERE gap.head_id=r.head_id AND gap.generation=r.generation AND gap.kind='2'))
       OR (r.outcome IN ('APPLIED','STATUS') AND o.created_at>=e.created_at
           AND r.state IN ('ACCEPTED','PARTIAL','FILLED','CANCELED') AND r.remote_id<>''))
   ) a WHERE a.observed>=e.created_at AND (e.disabled_at IS NULL OR a.observed<e.disabled_at)
    AND a.observed<=statement_timestamp()
 ) END AS healthy,
 (SELECT jsonb_agg(jsonb_build_object('Key',b.account_key,'Role',b.role,'Currency',b.currency) ORDER BY b.role,b.currency)
  FROM registry_bindings b JOIN ledger_accounts a USING (entity_id,account_key,currency)
  JOIN registry_codes x ON x.entity_id=b.entity_id AND x.kind='CURRENCY' AND x.code=b.currency AND x.active
  WHERE b.entity_id=e.entity_id AND b.external_id=e.id AND a.registry_active) AS bindings
 FROM registry_externals e LEFT JOIN registry_codes c ON c.entity_id=e.entity_id AND c.kind='VENUE' AND c.code=e.provider
 WHERE e.entity_id=sqlc.arg(entity) AND e.kind<>'BANK'
), setup_banks AS (
 SELECT b.external_id AS id,b.account_key AS key,b.currency
 FROM registry_bindings b JOIN registry_externals e ON e.id=b.external_id AND e.entity_id=b.entity_id
 JOIN registry_codes c ON c.entity_id=b.entity_id AND c.kind='CHANNEL' AND c.channel_type='BANK' AND c.code=e.provider
 JOIN registry_codes v ON v.entity_id=b.entity_id AND v.kind='CURRENCY' AND v.code=b.currency
 JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency)
 WHERE b.entity_id=sqlc.arg(entity) AND e.kind='BANK' AND b.role='BANK' AND a.category='BANK'
  AND c.active AND v.active AND e.active AND a.registry_active
  AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
), setup_candidates AS (
 -- Pin the exact imported authority. A later edit of another rule can
 -- refresh BankCurrencies but must never approve an additional binding.
 SELECT x.n,x.v AS template,p.profile->'BankCurrencies' @> jsonb_build_array(x.v->>'Currency') AS approved,
   NOT EXISTS (
    SELECT FROM jsonb_array_elements(x.v->'Policies') y(pol)
    CROSS JOIN LATERAL unnest(string_to_array(x.v->>'Pair','/')) u(ccy)
    WHERE NOT EXISTS(SELECT FROM registry_codes c WHERE c.entity_id=b.entity_id
      AND c.kind='CURRENCY' AND c.code=u.ccy AND c.active)
    OR 3<>(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=b.entity_id
      AND a.registry_active AND a.currency=u.ccy AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC' AND (
        a.category='CLIENT' AND a.owner_key=x.v->>'Party'
         AND (a.subaccount='UNALLOCATED' OR a.account_key=y.pol#>>'{Policy,ClientAccount}')
        OR a.category='TRADING' AND a.owner_key=b.entity_id AND a.account_key=y.pol#>>'{Policy,TradingAccount}'))
   ) AS accounts
 FROM risk_books b JOIN ops_policy_versions p ON p.entity_id=b.entity_id AND p.imported
   AND p.proof=b.ops_policy->>'Proof' AND p.changed_us::text=b.ops_policy->>'ImportedUS'
 CROSS JOIN LATERAL jsonb_array_elements(p.profile->'PairSetups') WITH ORDINALITY x(v,n)
 WHERE sqlc.arg(pair_setups)::boolean AND b.entity_id=sqlc.arg(entity)
   AND NOT EXISTS (SELECT FROM instrument_versions i WHERE i.entity_id=b.entity_id
     AND i.institution_id=x.v->>'Party' AND i.pair=x.v->>'Pair')
   AND NOT EXISTS (SELECT FROM trading_policies t WHERE t.entity_id=b.entity_id
     AND t.institution_id=x.v->>'Party' AND t.pair=x.v->>'Pair')
), resource_rows AS (
 SELECT o.*,CASE WHEN sqlc.arg(pair_depth)::boolean AND o.kind='PAIR_BPS' THEN
   4<>(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=o.entity_id AND a.category='CLIENT'
      AND a.owner_key=o.party AND a.currency=ANY(string_to_array(o.symbol,'/')) AND a.registry_active
      AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
      AND (a.subaccount='UNALLOCATED' OR a.account_key=o.policy->>'ClientAccount'))
   OR 2<>(SELECT count(*) FROM ledger_accounts a WHERE a.entity_id=o.entity_id AND a.category='TRADING'
      AND a.owner_key=o.entity_id AND a.account_key=o.policy->>'TradingAccount'
      AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
      AND a.registry_active AND a.currency=ANY(string_to_array(o.symbol,'/')))
   ELSE false END AS "MissingAccounts"
 FROM ops_resources o WHERE o.entity_id=sqlc.arg(entity) AND o.kind<>'POSITION'
), candidate_routes AS (
 SELECT DISTINCT route FROM resource_rows WHERE kind='VENUE_ENABLED' AND enabled AND sqlc.arg(pair_depth)::boolean
), pair_settings AS (
 -- Check the feed before applying the account schedule, as readBooks does.
 -- A malformed live feed can abort all quotes. Over-limit or empty feed
 -- sides need no raw levels: the shared decoder rejects an empty book.
 SELECT v.revision,v.payload,(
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
 WHERE v.entity_id=sqlc.arg(entity)::text AND sqlc.arg(pair_depth)::boolean
), rule_series(family,party,subject,symbol,revision,actor,at_us,expected,doc,preceding_version,prior_us,head) AS (
 -- Only the rules read asks for history. Keep this and all following CTEs
 -- behind that flag and the final CASE, including on generic query plans.
 -- Each immutable source has an independent version sequence. An import of
 -- the board may legitimately skip numbers already used by positions.
 SELECT s.family,s.party,s.subject,s.symbol,s.revision,s.actor,s.at_us,s.expected,s.doc,
    lag(revision,1,0::bigint) OVER seq AS preceding_version,lag(at_us,1,0::bigint) OVER seq AS prior_us,
    max(revision) OVER (PARTITION BY family,party,subject,symbol) AS head
 FROM (
    SELECT 'TRADING' AS family,institution_id AS party,subject_id AS subject,pair AS symbol,
      revision,actor,(extract(epoch FROM recorded_at)*1000000)::bigint AS at_us,
      to_jsonb(revision-1) AS expected,definition AS doc
    FROM trading_policies WHERE entity_id=sqlc.arg(entity)
    UNION ALL SELECT 'BUDGET',institution_id,'',asset,revision,actor,
      (extract(epoch FROM recorded_at)*1000000)::bigint,to_jsonb(revision-1),policy
    FROM budget_versions WHERE entity_id=sqlc.arg(entity)
    UNION ALL SELECT 'INSTRUMENT',institution_id,'',pair,revision,actor,
      (extract(epoch FROM recorded_at)*1000000)::bigint,to_jsonb(revision-1),definition
    FROM instrument_versions WHERE entity_id=sqlc.arg(entity)
    UNION ALL SELECT 'FIAT','','',currency,revision,actor,
      (extract(epoch FROM recorded_at)*1000000)::bigint,to_jsonb(revision-1),to_jsonb(enabled)
    FROM fiat_versions WHERE entity_id=sqlc.arg(entity)
    UNION ALL SELECT 'BOARD','','','',revision,actor,changed_us,
      CASE WHEN imported THEN profile->'Expected' ELSE to_jsonb(revision-1) END,profile
    FROM ops_policy_versions WHERE entity_id=sqlc.arg(entity)
 ) s WHERE sqlc.arg(rule_stamps)::boolean
 WINDOW seq AS (PARTITION BY family,party,subject,symbol ORDER BY revision)
), rule_items AS (
 -- Compare the actual selected values, never the board approval, the set of
 -- alternative choices, an inherited spread, or the clock of a sibling.
 SELECT s.family,s.party,s.subject,s.symbol,s.revision,s.actor,s.at_us,s.expected,
   s.preceding_version,s.prior_us,s.head,i.kind,i.address,i.val,
   lag(s.revision,1,0::bigint) OVER item AS seen_version,
   lag(i.val) OVER item AS previous_value
 FROM rule_series s
 CROSS JOIN LATERAL (
   SELECT p.key AS kind,s.symbol::text AS address,p.value AS val FROM jsonb_each(
    CASE s.family
     WHEN 'INSTRUMENT' THEN jsonb_build_object('PAIR_ENABLED',s.doc->'Enabled')
     WHEN 'FIAT' THEN jsonb_build_object('FIAT_ENABLED',s.doc)
     WHEN 'TRADING' THEN jsonb_build_object('PAIR_BPS',s.doc->'PairBPS','GLOBAL_BPS',s.doc->'GlobalBPS',
       'MANUAL_BPS',s.doc->'ManualBPS','QUOTE_TTL',s.doc->'TTL','USD_LONG',s.doc->'LongUSD','USD_SHORT',s.doc->'ShortUSD')
     WHEN 'BUDGET' THEN CASE
       WHEN s.party='' THEN jsonb_build_object('SINGLE_LIMIT',jsonb_build_array(s.doc->'Single',s.doc->'Currency'),
         'DAILY_LIMIT',jsonb_build_array(s.doc->'Day',s.doc->'Currency'))
       WHEN s.symbol<>'' THEN jsonb_build_object('LONG_LIMIT',s.doc->'Long','SHORT_LIMIT',s.doc->'Short',
         'QUANTITY_THRESHOLD',s.doc->'Threshold')
       ELSE jsonb_build_object('NEAR_LIMIT',jsonb_build_array(s.doc->'Near',s.doc->'Currency'),
         CASE WHEN s.doc->>'Mode'='CREDIT' THEN 'CREDIT_LIMIT' ELSE 'DEPOSIT_LIMIT' END,
         jsonb_build_array(coalesce(nullif(s.doc->>'CreditLine',''),s.doc->>'Absolute'),s.doc->'Currency'),
         'RATING',CASE WHEN s.doc->>'Mode'='DEPOSIT' AND s.doc->>'Rating'<>'' AND s.doc->>'Multiplier'<>''
               THEN jsonb_build_array(s.doc->'Rating',s.doc->'Multiplier') END) END
     ELSE jsonb_build_object('ANCHOR_RATE',s.doc->'AnchorRate','DEPEG_LOWER',s.doc->'DepegLower',
       'DEPEG_UPPER',s.doc->'DepegUpper') END
   ) p(key,value)
   UNION ALL
   -- The chosen label can be withdrawn, newly assigned, or reused for a
   -- different ladder. Resolve it only from the approval valid at this cut.
   SELECT 'QUOTE_TEMPLATE',s.symbol::text,
     CASE WHEN choice.label IS NOT NULL THEN jsonb_build_array(choice.label,s.doc->'Tiers') END
   FROM LATERAL (
     SELECT min(t.key) AS label FROM jsonb_each((
       SELECT CASE WHEN EXISTS (
           SELECT FROM trading_policies a WHERE
            (a.entity_id,a.institution_id,a.subject_id,a.pair,a.revision,a.actor)=
            (c.entity_id,c.institution_id,c.subject_id,c.pair,c.revision,c.actor)
         ) THEN c.options END
       FROM ops_choice_sets c WHERE c.entity_id=sqlc.arg(entity)
         AND (c.institution_id,c.subject_id,c.pair)=(s.party,s.subject,s.symbol)
         AND c.revision<=s.revision ORDER BY c.revision DESC LIMIT 1
     )) t(key,value) WHERE t.value=s.doc->'Tiers'
   ) choice WHERE s.family='TRADING'
   UNION ALL
   SELECT 'TIER_'||t.n,s.symbol::text,jsonb_build_array(t.v->'Through',t.v->'ExtraBPS')
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.doc->'Tiers')='array' THEN s.doc->'Tiers' END)
     WITH ORDINALITY t(v,n) WHERE s.family='TRADING'
   UNION ALL
   SELECT 'VENUE_ENABLED',concat_ws('@',s.symbol,r.v->>'Venue',r.v->>'Pair',r.v->>'Account',r.v->>'Inventory'),
     coalesce(r.v->'Disabled','false'::jsonb)
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.doc->'Routes')='array' THEN s.doc->'Routes' END) r(v)
   WHERE s.family='TRADING'
   UNION ALL
   SELECT 'CUSTOMER_BPS',concat_ws('@',s.symbol,r.v->>'Venue',r.v->>'Account'),
     coalesce(s.doc->'CustomerBPS'->(r.v->>'Venue'),'""'::jsonb)
   FROM (
     SELECT DISTINCT ON (v->>'Venue') v
     FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.doc->'Routes')='array' THEN s.doc->'Routes' END)
       WITH ORDINALITY a(v,n) ORDER BY v->>'Venue',n
   ) r WHERE s.family='TRADING'
   UNION ALL
   SELECT a.key,l.v->>'Instrument',a.value
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.doc->'Limits')='array' THEN s.doc->'Limits' END) l(v)
   CROSS JOIN LATERAL jsonb_each(jsonb_build_object(
     'LONG_BAND',l.v->'LongBand','SHORT_BAND',l.v->'ShortBand','LONG_CAP',l.v->'LongLimit','SHORT_CAP',l.v->'ShortLimit',
     'LONG_USD',l.v->'LongUSD','SHORT_USD',l.v->'ShortUSD','MINIMUM',l.v->'Minimum','GROSS_USD',l.v->'MaxGrossUSD',
     'LOSS_USD',l.v->'MaxLossUSD','NORMAL_TOLERANCE',l.v->'NormalTolerance','FORCED_TOLERANCE',l.v->'ForcedTolerance',
     'MAX_EXCESS',l.v->'MaxExcessMS','LONG_WAIT',l.v->'LongWaitMS','SHORT_WAIT',l.v->'ShortWaitMS')) a(key,value)
   WHERE s.family='BOARD'
   UNION ALL
   SELECT a.key,concat_ws('@',src.v->>'Instrument',src.v->>'Venue',src.v->>'Account'),a.value
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.doc->'Sources')='array' THEN s.doc->'Sources' END) src(v)
   CROSS JOIN LATERAL (SELECT src.v->'Schedules'->(src.v->>'Schedule') AS selected) cal
   CROSS JOIN LATERAL jsonb_each(jsonb_build_object(
     'SOURCE_ENABLED',src.v->'Enabled','MARKET_TTL',src.v->'TTLMS',
     'SCHEDULE',CASE WHEN cal.selected->>'Enabled'='true' THEN
       jsonb_build_array(src.v->'Schedule',cal.selected->'MaxLevels',cal.selected#>'{Hours,Always}',
        coalesce(nullif(cal.selected#>'{Hours,Sessions}','null'::jsonb),'[]'::jsonb),
        coalesce(nullif(cal.selected->'Pauses','null'::jsonb),'[]'::jsonb)) END,
     CASE WHEN src.v->>'FeeBasis'='PER_BASE' THEN 'FX_FEE' ELSE 'FEE_RATE' END,
     CASE WHEN src.v->>'FeeBasis'='PER_BASE' THEN src.v->'FeePerBase'
          ELSE jsonb_build_array(src.v->'FeeBasis',src.v->'FeeRate') END)) a(key,value)
   WHERE s.family='BOARD'
 ) i
 WINDOW item AS (PARTITION BY s.family,s.party,s.subject,s.symbol,i.kind,i.address ORDER BY s.revision)
), rule_changes AS (
 -- A -> B -> A belongs to the last A, even if both changes share a clock.
 -- A missing predecessor invalidates attribution through an unchanged run.
 SELECT DISTINCT ON (family,party,subject,symbol,kind,address) *
 FROM rule_items
 WHERE val IS DISTINCT FROM previous_value OR seen_version<>preceding_version OR preceding_version=0
    OR expected IS DISTINCT FROM to_jsonb(preceding_version)
 ORDER BY family,party,subject,symbol,kind,address,revision DESC
), rule_origins AS (
 SELECT m.*,kind||'-'||left(encode(sha256(convert_to(concat_ws('|',sqlc.arg(entity)::text,kind,party,subject,address),'UTF8')),'hex'),24) AS rid,
   CASE WHEN left(kind,5)='TIER_' THEN 'QUOTE_TEMPLATE' ELSE kind END AS direct_kind
 FROM rule_changes m
 WHERE expected=to_jsonb(preceding_version) AND val IS NOT NULL AND val<>'null'::jsonb
), rule_dates AS (
 SELECT o.*,direct_kind||'-'||left(encode(sha256(convert_to(concat_ws('|',sqlc.arg(entity)::text,direct_kind,party,subject,address),'UTF8')),'hex'),24) AS direct_id
 FROM rule_origins o
), rule_edits AS (
 -- A console publication is timed at its locked board cut, not at the
 -- later INSERT of its underlying source row. Pre-binding named edits may
 -- use their immutable SYS-03 receipt, but never a bare Actor/AtUS hint.
 SELECT DISTINCT p.actor,p.changed_us,k.key AS rid,CASE
   WHEN k.value ? 'SourceAfter' THEN k.value->>'SourceAfter'
   WHEN split_part(k.key,'-',1) IN ('QUOTE_TEMPLATE','RATING') THEN (
   SELECT min(r.receipt#>>'{_ruleHistory,sourceAfter}')
   FROM ops_commands c JOIN ops_receipts r ON (r.entity_id,r.command_id)=(c.entity_id,c.id)
   WHERE c.entity_id=p.entity_id AND c.actor=p.actor AND c.action='RULE_MANAGE'
    AND r.receipt#>>'{_ruleHistory,resourceId}'=k.key
    AND r.receipt#>>'{_ruleHistory,boardAfter}'=p.revision::text
    AND r.receipt#>>'{audit,resourceId}'=k.key
    AND r.receipt#>>'{audit,version}'=p.revision::text
    AND r.receipt#>>'{audit,actor}'=p.actor AND r.receipt->>'status'='APPLIED'
    AND r.receipt->>'_ruleDigest' ~ '^[a-f0-9]{64}$'
    AND r.receipt#>>'{audit,effectiveAt}'=to_char(to_timestamp(p.changed_us/1000000.0) AT TIME ZONE 'UTC',
      'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
   HAVING count(*)=1
 ) END AS source_revision
 FROM ops_policy_versions p CROSS JOIN LATERAL
   jsonb_each(CASE WHEN jsonb_typeof(p.profile->'Changes')='object' THEN p.profile->'Changes' END) k(key,value)
 WHERE sqlc.arg(rule_stamps)::boolean AND p.entity_id=sqlc.arg(entity) AND NOT p.imported
   AND k.value->>'Actor'=p.actor AND k.value->'AtUS'=to_jsonb(p.changed_us)
), rule_times AS (
 SELECT d.rid,d.head,d.actor,d.at_us,
   CASE WHEN count(e.rid)=1 THEN min(e.changed_us) ELSE d.at_us END AS applied_us
 FROM rule_dates d LEFT JOIN rule_edits e ON d.family<>'BOARD'
   AND e.rid=d.direct_id AND e.actor=d.actor AND e.source_revision=d.revision::text
   AND e.changed_us>0 AND e.changed_us>=d.prior_us AND e.changed_us<=d.at_us
 GROUP BY d.rid,d.head,d.actor,d.at_us
), stop_actions AS NOT MATERIALIZED (
 -- The current position's control number is the write fence, not the last
 -- stop transition. Historic controls may lack a shortcut or be incomplete.
 SELECT a.instrument,a.id,a.actor,a.at_us,a.reason='STOP_RESTORED' AS restored,
   CASE WHEN a.reason='STOP_RESTORED' AND NOT (a.detail ? 'stop') THEN false
        WHEN a.reason<>'STOP_RESTORED' AND jsonb_typeof(a.detail->'stop')='boolean'
         THEN (a.detail->>'stop')::boolean END AS latched,
   CASE WHEN jsonb_typeof(a.detail->'prior_control')='number'
         AND pg_input_is_valid(a.detail->>'prior_control','bigint')
         THEN (a.detail->>'prior_control')::bigint END AS prior_id,
   a.detail ? 'stop_origin' AS marked,
   coalesce(a.detail->'stop_origin'='"SELF"'::jsonb,false) AS self_marked,
   CASE WHEN jsonb_typeof(a.detail->'stop_origin')='number'
         AND pg_input_is_valid(a.detail->>'stop_origin','bigint')
         THEN (a.detail->>'stop_origin')::bigint END AS origin_id
 FROM risk_actions a WHERE a.entity_id=sqlc.arg(entity) AND a.id>0 AND sqlc.arg(rule_stamps)::boolean
), stop_walk AS (
 -- Every step is a primary key lookup. New rows link directly to the
 -- originating transition. Legacy chains have a strict 64-action ceiling.
 SELECT a.*,1 AS depth
 FROM positions p CROSS JOIN LATERAL (
   SELECT x.* FROM stop_actions x
   WHERE x.id=p.control_id AND x.instrument=p.instrument AND x.latched=p.stopped
    AND x.at_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint OFFSET 0
 ) a WHERE p.entity_id=sqlc.arg(entity) AND p.control_id>0 AND sqlc.arg(rule_stamps)::boolean
 UNION ALL
 SELECT a.*,w.depth+1 FROM stop_walk w CROSS JOIN LATERAL (
   SELECT x.* FROM stop_actions x
   WHERE x.id=CASE WHEN w.marked THEN w.origin_id ELSE w.prior_id END
    AND x.instrument=w.instrument AND x.latched=w.latched AND x.id<w.id AND x.at_us<=w.at_us
    AND (NOT w.marked OR (x.self_marked AND x.id<=w.prior_id AND EXISTS(
       SELECT FROM stop_actions b WHERE b.id=w.prior_id AND b.instrument=w.instrument
        AND b.id<w.id AND b.at_us<=w.at_us AND b.latched=w.latched
        AND (b.id=x.id OR b.origin_id=x.id)
    ))) OFFSET 0
 ) a WHERE w.depth<64 AND NOT w.self_marked AND NOT w.restored
), stop_origins AS (
 -- A hint cannot prove a change. Verify the actual predecessor, including
 -- its exact identity, ordering and opposite state. Initial state is false.
 SELECT w.instrument,w.actor,w.at_us FROM stop_walk w
 LEFT JOIN LATERAL (
   SELECT x.latched FROM stop_actions x
   WHERE x.id=w.prior_id AND x.instrument=w.instrument AND x.id<w.id AND x.at_us<=w.at_us OFFSET 0
 ) prior ON true
 WHERE (w.latched OR w.restored) AND (NOT w.marked OR w.self_marked)
   AND ((w.prior_id=0 AND w.latched) OR prior.latched<>w.latched)
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 jsonb_build_object('Entity',sqlc.arg(entity)::text,
 'Registered',EXISTS(SELECT FROM registry_codes WHERE entity_id=sqlc.arg(entity) AND kind='ENTITY' AND active),
 'BankCurrencies',(SELECT jsonb_agg(DISTINCT currency ORDER BY currency) FROM setup_banks),
 'Banks',CASE WHEN sqlc.arg(pair_setups)::boolean THEN (SELECT jsonb_agg(to_jsonb(s)) FROM setup_banks s) END,
 'Candidates',CASE WHEN sqlc.arg(pair_setups)::boolean THEN
   (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.n) FROM setup_candidates s) END,
 -- The rules projection uses independently checked origin rows. Do not
 -- decode a stale or malformed historical Changes hint into the live DTO.
 'Profile',(SELECT CASE WHEN sqlc.arg(rule_stamps)::boolean THEN ops_policy-'Changes' ELSE ops_policy END
              FROM risk_books WHERE entity_id=sqlc.arg(entity)),
 'MaxRevision',(SELECT max(config_revision) FROM positions WHERE entity_id=sqlc.arg(entity)),
 'Running',(SELECT NOT halted FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'ControlActor',(SELECT actor FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'ControlUS',(SELECT changed_us FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'Control',(SELECT max(revision) FROM execution_controls WHERE entity_id=sqlc.arg(entity)),
 'Resources',(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.resource_id) FROM resource_rows r),
 'RuleStamps',CASE WHEN sqlc.arg(rule_stamps)::boolean THEN (
   SELECT jsonb_object_agg(rid,jsonb_build_object('Head',head,'Actor',actor,'AtUS',applied_us))
   FROM rule_times WHERE at_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
 ) END,
 'Fiat',(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.currency) FROM fiat f),
 'Providers',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM providers p),
 'Quotes',(SELECT jsonb_agg(jsonb_build_object('Party',q.institution_id,'Subject',q.subject_id,'Pair',q.pair,
  'Policy',q.policy_revision,'Product',q.product_revision,'Fiat',q.fiat_revision,'Revision',q.snapshot->'BoardRevision'))
  FROM order_quotes q JOIN quote_usage u USING(quote_id) WHERE q.entity_id=sqlc.arg(entity) AND q.channel='CUSTOMER'
  AND NOT u.closed AND u.used<q.maximum AND q.expires_us>(extract(epoch FROM statement_timestamp())*1000000)::bigint),
 'Current',CASE WHEN sqlc.arg(pair_depth)::boolean THEN (SELECT payload FROM pair_settings) END,
 'RouteBooks',CASE WHEN sqlc.arg(pair_depth)::boolean THEN (SELECT route_books FROM pair_settings) END,
 'Stops',CASE WHEN sqlc.arg(rule_stamps)::boolean THEN (SELECT jsonb_agg(jsonb_build_object('Instrument',p.instrument,'Stopped',p.stopped,
    'Revision',p.revision,'Control',p.control_id,'Actor',a.actor,'Changed',a.at_us) ORDER BY p.instrument)
    FROM positions p LEFT JOIN stop_origins a ON a.instrument=p.instrument
    WHERE p.entity_id=sqlc.arg(entity))
    ELSE (SELECT jsonb_agg(jsonb_build_object('Instrument',p.instrument,'Stopped',p.stopped,
      'Revision',p.revision,'Control',p.control_id) ORDER BY p.instrument)
      FROM positions p WHERE p.entity_id=sqlc.arg(entity)) END)::jsonb AS snapshot;

-- name: PriorBoardSwitch :one
SELECT halted FROM execution_controls WHERE entity_id=$1 AND revision=$2;

-- name: FreezeBoardLimits :exec
SELECT entity_id FROM budget_heads WHERE entity_id=$1 AND institution_id='' AND asset='' FOR UPDATE;

-- name: AnchorOnlyPolicy :one
SELECT ops_policy::text AS profile FROM risk_books WHERE entity_id=$1 FOR SHARE;
