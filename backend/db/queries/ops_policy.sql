-- name: ClaimChoices :one
INSERT INTO ops_choice_sets(entity_id,institution_id,subject_id,pair,revision,actor,proof,options)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT DO NOTHING RETURNING revision;

-- name: MatchingChoices :one
SELECT revision FROM ops_choice_sets
WHERE entity_id=$1 AND institution_id=$2 AND subject_id=$3 AND pair=$4 AND revision=$5
 AND actor=$6 AND proof=$7 AND options=$8;
