-- +goose Up
-- An append-only counter works under concurrent commits and never depends
-- on the order sequences were allocated. A rolled-back action leaves no gap.
CREATE VIEW ops_party_state AS
 SELECT b.entity_id,b.institution_id,b.revision,b.policy,u.used,
   (1+(SELECT count(*) FROM cash_evidence e WHERE e.entity_id=b.entity_id AND e.institution_id=b.institution_id)
     +(SELECT count(*) FROM cash_corrections c WHERE c.entity_id=b.entity_id AND c.institution_id=b.institution_id)
     +(SELECT count(*) FROM ops_correction_proofs p JOIN cash_evidence e ON e.entity_id=p.entity_id AND e.journal_id=p.original_id
       WHERE e.entity_id=b.entity_id AND e.institution_id=b.institution_id)
     +(SELECT count(*) FROM deposit_freezes w WHERE w.entity_id=b.entity_id AND w.institution_id=b.institution_id)
     +(SELECT count(*) FROM settlement_actions a WHERE a.entity_id=b.entity_id AND a.institution_id=b.institution_id)
    )::bigint AS cash_version
 FROM budget_heads b JOIN capacity_usage u USING(entity_id,institution_id)
 WHERE b.asset='' AND b.institution_id<>'';
CREATE INDEX cash_for_party ON cash_evidence(entity_id,institution_id);
CREATE INDEX corrections_for_party ON cash_corrections(entity_id,institution_id);
CREATE INDEX freezes_for_party ON deposit_freezes(entity_id,institution_id);
CREATE INDEX settlements_for_party ON settlement_actions(entity_id,institution_id);
-- +goose Down
DROP VIEW ops_party_state;
DROP INDEX settlements_for_party,freezes_for_party,corrections_for_party,cash_for_party;
