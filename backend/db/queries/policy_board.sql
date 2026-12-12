-- name: LockPolicyRegistry :one
SELECT entity_id FROM registry_guards WHERE entity_id=$1 FOR SHARE;

-- name: LockBoardQuote :one
INSERT INTO quote_guards(entity_id) VALUES ($1)
ON CONFLICT(entity_id) DO UPDATE SET entity_id=excluded.entity_id RETURNING entity_id;

-- name: SaveBoardPolicy :one
WITH saved AS (
 INSERT INTO ops_policy_versions(entity_id,revision,actor,proof,imported,profile,payload,changed_us)
 SELECT b.entity_id,sqlc.arg(revision)::bigint,sqlc.arg(actor),sqlc.arg(proof),sqlc.arg(imported),
        sqlc.arg(profile)::jsonb,sqlc.arg(payload),sqlc.arg(changed_us)::bigint FROM risk_books b
 WHERE b.entity_id=sqlc.arg(entity) AND coalesce((b.ops_policy->>'Revision')::bigint,0)=sqlc.arg(expected)::bigint
 AND (sqlc.arg(profile)::jsonb->>'UntilUS')::bigint>(extract(epoch FROM clock_timestamp())*1000000)::bigint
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
UPDATE risk_books b SET ops_policy=s.profile FROM saved s WHERE b.entity_id=s.entity_id RETURNING s.revision;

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

-- name: FindResumeProof :one
SELECT p.writer,p.required,least(p.until_us,x.policy_until)::bigint AS until_us
 FROM ops_resume_proofs p JOIN ops_resume_state x USING(entity_id,revision)
 WHERE p.entity_id=$1 AND p.revision=$2 AND p.proof=$3 AND p.verifier<>sqlc.arg(actor)::text
 AND ops_resume_hash(x.facts,p.captured_us)=p.fingerprint
 AND p.captured_us>=x.verified_after AND p.verified_us<=(extract(epoch FROM clock_timestamp())*1000000)::bigint
 AND p.until_us>(extract(epoch FROM clock_timestamp())*1000000)::bigint;

-- name: PolicyBoardFrame :one
WITH fiat AS (
 SELECT DISTINCT ON(currency) currency,revision,enabled,actor,(extract(epoch FROM recorded_at)*1000000)::bigint AS changed FROM fiat_versions
 WHERE entity_id=sqlc.arg(entity) ORDER BY currency,revision DESC
), providers AS (
 SELECT e.id,e.provider,e.account_alias,e.kind,e.revision,e.active AND c.active AS enabled,
 -- Public quotes are retained per provider and pair, never per account.
 -- Only report a complete retained book inside this registration's lifetime.
 CASE WHEN sqlc.arg(venue_activity)::boolean THEN (
   SELECT max(m.captured_us) FROM market_heads m JOIN market_books b USING(venue,pair,generation,sequence_no)
   WHERE m.venue=e.provider AND m.captured_us>=(extract(epoch FROM e.created_at)*1000000)::bigint
    AND (e.disabled_at IS NULL OR m.captured_us<(extract(epoch FROM e.disabled_at)*1000000)::bigint)
    AND m.captured_us<=(extract(epoch FROM statement_timestamp())*1000000)::bigint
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
), resources AS (
 SELECT r.*,u.actor,(extract(epoch FROM u.recorded_at)*1000000)::bigint AS changed
 FROM ops_resources r LEFT JOIN LATERAL (
  SELECT i.actor,i.recorded_at FROM instrument_versions i
   WHERE r.kind='PAIR_ENABLED' AND (i.entity_id,i.institution_id,i.pair,i.revision)=(r.entity_id,r.party,r.symbol,r.version)
  UNION ALL SELECT p.actor,p.recorded_at FROM trading_policies p
   WHERE r.kind IN ('PAIR_BPS','VENUE_ENABLED','QUOTE_TEMPLATE') AND
   (p.entity_id,p.institution_id,p.subject_id,p.pair,p.revision)=(r.entity_id,r.party,r.subject,r.symbol,r.version)
  UNION ALL SELECT v.actor,v.recorded_at FROM budget_versions v
   WHERE r.kind NOT IN ('PAIR_ENABLED','PAIR_BPS','VENUE_ENABLED','QUOTE_TEMPLATE') AND
    (v.entity_id,v.institution_id,v.asset,v.revision)=(r.entity_id,r.party,r.symbol,r.version)
 ) u ON true WHERE r.entity_id=sqlc.arg(entity) AND r.kind<>'POSITION'
)
SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS at_us,
 jsonb_build_object('Entity',sqlc.arg(entity)::text,
 'Registered',EXISTS(SELECT FROM registry_codes WHERE entity_id=sqlc.arg(entity) AND kind='ENTITY' AND active),
 'BankCurrencies',(SELECT jsonb_agg(DISTINCT b.currency ORDER BY b.currency)
  FROM registry_bindings b JOIN registry_externals e ON e.id=b.external_id AND e.entity_id=b.entity_id
  JOIN registry_codes c ON c.entity_id=b.entity_id AND c.kind='CHANNEL' AND c.channel_type='BANK' AND c.code=e.provider
  JOIN registry_codes v ON v.entity_id=b.entity_id AND v.kind='CURRENCY' AND v.code=b.currency
  JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency)
  WHERE b.entity_id=sqlc.arg(entity) AND e.kind='BANK' AND b.role='BANK' AND a.category='BANK'
   AND c.active AND v.active AND e.active AND a.registry_active),
 'Profile',(SELECT ops_policy FROM risk_books WHERE entity_id=sqlc.arg(entity)),
 'MaxRevision',(SELECT max(config_revision) FROM positions WHERE entity_id=sqlc.arg(entity)),
 'Running',(SELECT NOT halted FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'ControlActor',(SELECT actor FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'ControlUS',(SELECT changed_us FROM execution_controls WHERE entity_id=sqlc.arg(entity) ORDER BY revision DESC LIMIT 1),
 'Control',(SELECT max(revision) FROM execution_controls WHERE entity_id=sqlc.arg(entity)),
 'Resources',(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.resource_id) FROM resources r),
 'Fiat',(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.currency) FROM fiat f),
 'Providers',(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM providers p),
 'Quotes',(SELECT jsonb_agg(jsonb_build_object('Party',q.institution_id,'Subject',q.subject_id,'Pair',q.pair,
  'Policy',q.policy_revision,'Product',q.product_revision,'Fiat',q.fiat_revision,'Revision',q.snapshot->'BoardRevision'))
  FROM order_quotes q JOIN quote_usage u USING(quote_id) WHERE q.entity_id=sqlc.arg(entity) AND q.channel='CUSTOMER'
  AND NOT u.closed AND u.used<q.maximum AND q.expires_us>(extract(epoch FROM statement_timestamp())*1000000)::bigint),
 'Current',(SELECT payload FROM ops_check_settings WHERE entity_id=sqlc.arg(entity)),
 'Stops',(SELECT jsonb_agg(jsonb_build_object('Instrument',p.instrument,'Stopped',p.stopped,
    'Revision',p.revision,'Control',p.control_id,'Actor',a.actor,'Changed',a.at_us) ORDER BY p.instrument)
    FROM positions p LEFT JOIN risk_actions a ON a.id=p.control_id AND a.entity_id=p.entity_id
    WHERE p.entity_id=sqlc.arg(entity)))::jsonb AS snapshot;

-- name: PriorBoardSwitch :one
SELECT halted FROM execution_controls WHERE entity_id=$1 AND revision=$2;

-- name: FreezeBoardLimits :exec
SELECT entity_id FROM budget_heads WHERE entity_id=$1 AND institution_id='' AND asset='' FOR UPDATE;

-- name: AnchorOnlyPolicy :one
SELECT ops_policy::text AS profile FROM risk_books WHERE entity_id=$1 FOR SHARE;
