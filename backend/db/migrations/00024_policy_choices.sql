-- +goose Up
-- An authorized browser may choose one approved option. It cannot invent a
-- new leverage factor, price ladder, account, venue or custody mapping.
CREATE TABLE ops_choice_sets (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, institution_id text NOT NULL, subject_id text NOT NULL, pair text NOT NULL,
 revision bigint NOT NULL CHECK(revision>1), actor text NOT NULL, proof text NOT NULL,
 options jsonb NOT NULL CHECK(jsonb_typeof(options)='object'),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(entity_id,proof), UNIQUE(entity_id,institution_id,subject_id,pair,revision),
 CHECK ((subject_id='')=(pair=''))
);
CREATE TRIGGER approved_choices_immutable BEFORE UPDATE OR DELETE ON ops_choice_sets
 FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE VIEW ops_resources AS
 WITH approved AS (
   SELECT DISTINCT ON (entity_id,institution_id,subject_id,pair) entity_id,institution_id,subject_id,pair,revision,options
   FROM ops_choice_sets ORDER BY entity_id,institution_id,subject_id,pair,revision DESC
 ), by_pair AS (
   SELECT DISTINCT ON (entity_id,institution_id,subject_id,pair) entity_id,institution_id,subject_id,pair,revision,definition
   FROM trading_policies ORDER BY entity_id,institution_id,subject_id,pair,revision DESC
 ), extra(entity_id,party,subject,section,kind,symbol,version,raw,unit,mode,used,policy,enabled,choices,route,account) AS (
   SELECT b.entity_id,b.institution_id,'','parties','NEAR_LIMIT','',b.revision,b.policy->>'Near',
       b.policy->>'Currency',b.policy->>'Mode',trim_scale(b.used)::text,b.policy,
       NOT (b.policy->>'Frozen')::boolean,'{}'::jsonb,'{}'::jsonb,'' FROM ops_party_state b
   UNION ALL
   SELECT b.entity_id,b.institution_id,'','parties','RATING','',b.revision,b.policy->>'Rating',
       '',b.policy->>'Mode',trim_scale(b.used)::text,b.policy,NOT (b.policy->>'Frozen')::boolean,
       CASE WHEN a.options->>(b.policy->>'Rating')=b.policy->>'Multiplier' THEN a.options ELSE '{}'::jsonb END,'{}'::jsonb,''
   FROM ops_party_state b LEFT JOIN approved a ON a.entity_id=b.entity_id AND a.institution_id=b.institution_id
     AND a.subject_id='' AND a.pair='' AND a.revision<=b.revision
   WHERE b.policy->>'Mode'='DEPOSIT'
   UNION ALL
   SELECT p.entity_id,p.institution_id,p.subject_id,'prices','QUOTE_TEMPLATE',p.pair,p.revision,
     coalesce((SELECT min(x.key) FROM jsonb_each(a.options) x WHERE x.value=p.definition->'Tiers'),''),
     '','','',p.definition,true,coalesce(a.options,'{}'::jsonb),'{}'::jsonb,''
   FROM by_pair p LEFT JOIN approved a ON a.entity_id=p.entity_id AND a.institution_id=p.institution_id
     AND a.subject_id=p.subject_id AND a.pair=p.pair AND a.revision<=p.revision
   UNION ALL
   SELECT p.entity_id,p.institution_id,p.subject_id,'settings','VENUE_ENABLED',p.pair,p.revision,
     (NOT coalesce((r->>'Disabled')::boolean,false))::text,'','','',p.definition,
     NOT coalesce((r->>'Disabled')::boolean,false),'{}'::jsonb,r,r->>'Inventory'
   FROM by_pair p CROSS JOIN LATERAL jsonb_array_elements(
      CASE WHEN jsonb_typeof(p.definition->'Routes')='array' THEN p.definition->'Routes' ELSE '[]'::jsonb END
   ) r
 )
 SELECT c.*,'{}'::jsonb AS choices,'{}'::jsonb AS route,''::text AS account FROM ops_catalogue c
 UNION ALL
 SELECT entity_id,party,subject,section,kind,symbol,version,raw,unit,mode,used,policy,enabled,
  kind||'-'||left(encode(sha256(convert_to(concat_ws('|',entity_id,kind,party,subject,
   CASE WHEN kind='VENUE_ENABLED' THEN concat_ws('@',symbol,route->>'Venue',route->>'Pair',route->>'Account',route->>'Inventory')
        ELSE symbol END),'UTF8')),'hex'),24),choices,route,account
 FROM extra;
-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_choice_sets,ops_commands IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_choice_sets) OR EXISTS(SELECT FROM ops_commands
  WHERE split_part(action,'-',1) IN ('NEAR_LIMIT','RATING','QUOTE_TEMPLATE','VENUE_ENABLED')) THEN
  RAISE EXCEPTION 'approved choices or business decisions exist' USING ERRCODE='LP007';
 END IF;
END $$;
-- +goose StatementEnd
DROP VIEW ops_resources;
DROP TABLE ops_choice_sets;
