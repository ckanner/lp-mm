-- Review the current deposit policy, including frozen or expired heads.
-- Only return internal references. Do not infer account ownership from a
-- generated key, create accounts on replay or transfer historical balances.
WITH required AS (
    SELECT h.entity_id, h.institution_id, h.revision, d.asset
    FROM budget_heads h
    LEFT JOIN LATERAL jsonb_object_keys(
      CASE WHEN jsonb_typeof(h.policy->'Conversions')='object'
           THEN h.policy->'Conversions' ELSE '{}'::jsonb END
    ) d(asset) ON true
    WHERE h.institution_id<>'' AND h.asset='' AND h.policy->>'Mode'='DEPOSIT'
), reviewed AS (
    SELECT r.entity_id, r.institution_id, r.revision, r.asset,
        CASE WHEN r.asset IS NULL THEN 'CHECK_TERMS'
             WHEN count(a.id)=0 THEN 'MISSING'
             WHEN count(a.id)>1 THEN 'MULTIPLE'
             WHEN NOT bool_and(a.registry_active) THEN 'DISABLED'
             WHEN NOT bool_and(a.subaccount='DEPOSIT') THEN 'CHECK_PURPOSE'
        END AS issue
    FROM required r LEFT JOIN ledger_accounts a
      ON a.entity_id=r.entity_id AND a.owner_key=r.institution_id
      AND a.category='MARGIN' AND a.currency=r.asset
    GROUP BY r.entity_id, r.institution_id, r.revision, r.asset
)
SELECT entity_id, institution_id, revision, coalesce(asset,'') AS currency, issue
FROM reviewed WHERE issue IS NOT NULL
ORDER BY entity_id, institution_id, currency;
