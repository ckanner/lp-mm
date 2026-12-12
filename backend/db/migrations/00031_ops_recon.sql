-- +goose Up
-- Persist the full transaction identity, including the epoch, on new
-- receipts. Their recorded_at can predate a cut even when the transaction
-- was still in flight at that cut. Never assign new identities to old rows.
ALTER TABLE ops_receipts ADD COLUMN recon_xid xid8;
ALTER TABLE ops_receipts ALTER COLUMN recon_xid SET DEFAULT pg_current_xact_id();

-- Payments installs exact leg and reversal bindings in 00033. Until then
-- the new receipt shape has no trusted evidence in this schema.
CREATE OR REPLACE VIEW ops_recon_movement_proofs AS
 SELECT NULL::text AS entity_id,NULL::bigint AS journal_id,NULL::text AS account_key,
   NULL::text AS currency,NULL::text AS proof,NULL::bigint AS occurred_us WHERE false;

-- Server-side import of a signed scope. No console command can bless an
-- empty bank register or assign its own tolerance. Changes never rewrite cuts.
CREATE TABLE ops_recon_scopes (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, zone text NOT NULL, business_day date NOT NULL, verifier text NOT NULL,
 proof text NOT NULL CHECK (proof !~ '[0-9]{8}'), no_banks boolean NOT NULL, limits jsonb NOT NULL CHECK(jsonb_typeof(limits)='array'),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(entity_id,proof),UNIQUE(entity_id,zone,business_day)
);
-- Read only the statement's original snapshot. Old cuts remain untouched.
-- Retain unbound bank ledgers and unbound external accounts as unknowns.
-- Never place bank names, numbers or protected values in the captured JSON.
-- +goose StatementBegin
CREATE FUNCTION ops_recon_capture_banks() RETURNS trigger LANGUAGE plpgsql STABLE AS $$
DECLARE
  bank_snapshot jsonb;
BEGIN
  WITH bindings AS (
    SELECT e.id,e.entity_id,e.provider,e.account_alias,b.account_key,b.currency
    FROM registry_externals e LEFT JOIN registry_bindings b
     ON b.entity_id=e.entity_id AND b.external_id=e.id AND b.role='BANK'
    WHERE e.entity_id=NEW.entity_id AND e.kind='BANK' AND e.active
  ), ledger AS (
    SELECT id,entity_id,account_key,owner_key,subaccount,currency,balance
    FROM ledger_accounts WHERE entity_id=NEW.entity_id AND category='BANK' AND registry_active
  ), banks AS (
    SELECT coalesce(a.id,-row_number() OVER (ORDER BY b.id)) AS "ID",
     coalesce(a.account_key,'') AS "Account",coalesce(a.currency,b.currency,'') AS "Asset",
     coalesce(a.owner_key,b.provider,'') AS "Venue",coalesce(b.id,'') AS "Reference",
     coalesce(trim_scale(a.balance)::text,'') AS "Balance",
     coalesce(a.owner_key=b.provider AND a.subaccount=b.account_alias,false) AS "Bound"
    FROM ledger a FULL JOIN bindings b USING(entity_id,account_key,currency)
  )
  SELECT jsonb_build_object(
    'Accounts',coalesce((SELECT jsonb_agg(to_jsonb(b) ORDER BY b."ID") FROM banks b),'[]'::jsonb),
    'Scope',coalesce((SELECT jsonb_build_object('Proof',s.proof,'NoBanks',s.no_banks,'Limits',s.limits)
     FROM ops_recon_scopes s WHERE s.entity_id=NEW.entity_id AND s.zone=NEW.zone
      AND s.business_day=(statement_timestamp() AT TIME ZONE s.zone)::date AND s.recorded_at<=statement_timestamp()
    ),'{}'::jsonb)
  ) INTO bank_snapshot;
  NEW.material := NEW.material || jsonb_build_object('BankSnapshot',bank_snapshot);
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER ops_recon_snapshot BEFORE INSERT ON recon_cuts FOR EACH ROW EXECUTE FUNCTION ops_recon_capture_banks();

-- An observation belongs to the captured bank account and time. Recomputing
-- another run from this cut sees it too. Each correction is a fresh revision.
CREATE TABLE ops_recon_banks (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, cut_id bigint NOT NULL, account_key text NOT NULL, currency text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0), amount numeric NOT NULL CHECK(valid_magnitude(abs(amount))),
 proof text NOT NULL CHECK (proof !~ '[0-9]{8}'), actor text NOT NULL, reason text NOT NULL CHECK (reason !~ '[0-9]{8}'), operation_id text NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(entity_id,cut_id) REFERENCES recon_cuts(entity_id,id),
 FOREIGN KEY(entity_id,account_key,currency) REFERENCES ledger_accounts(entity_id,account_key,currency),
 UNIQUE(entity_id,operation_id), UNIQUE(entity_id,proof),
 UNIQUE(entity_id,cut_id,account_key,currency,revision),
 CHECK(CASE WHEN currency='JPY' THEN amount=trunc(amount)
       WHEN currency IN ('USD','GBP','EUR','CAD','CHF','AUD','HKD','SGD') THEN amount=trunc(amount,2)
       ELSE false END)
);
-- Independent statement/time corrections cover one existing difference.
-- No posting is required when the discrepancy was solely external.
CREATE TABLE ops_recon_corrections (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, entity_id text NOT NULL,
 run_id bigint NOT NULL, finding_key text NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 proof text NOT NULL CHECK (proof !~ '[0-9]{8}'), verifier text NOT NULL, binding text NOT NULL CHECK(length(binding)=64),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(entity_id,run_id) REFERENCES recon_runs(entity_id,id),
 UNIQUE(entity_id,proof)
);
CREATE TABLE ops_recon_explanations (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, entity_id text NOT NULL,
 run_id bigint NOT NULL, finding_key text NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 proof text NOT NULL CHECK (proof !~ '[0-9]{8}'), actor text NOT NULL, reason text NOT NULL CHECK (reason !~ '[0-9]{8}'), operation_id text NOT NULL,
 journal_id bigint, recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(entity_id,run_id) REFERENCES recon_runs(entity_id,id),
 FOREIGN KEY(entity_id,journal_id) REFERENCES journals(entity_id,id),
 UNIQUE(entity_id,operation_id), UNIQUE(entity_id,run_id,finding_key,revision,proof)
);
-- Keep the original explanation for audit. A reversed posting no longer
-- explains the item, which can be rechecked against fresh evidence. Writes
-- serialize on the cut and run; at most one active proof per source version.
CREATE VIEW ops_live_recon_explanations AS
 SELECT x.* FROM ops_recon_explanations x WHERE NOT EXISTS (
  SELECT FROM journals r WHERE r.entity_id=x.entity_id AND r.reverses_journal_id=x.journal_id);
CREATE TRIGGER ops_recon_scope_immutable BEFORE UPDATE OR DELETE ON ops_recon_scopes FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER ops_recon_bank_immutable BEFORE UPDATE OR DELETE ON ops_recon_banks FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER ops_recon_correction_immutable BEFORE UPDATE OR DELETE ON ops_recon_corrections FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER ops_recon_explanation_immutable BEFORE UPDATE OR DELETE ON ops_recon_explanations FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE ops_recon_scopes,ops_recon_banks,ops_recon_corrections,ops_recon_explanations,ops_receipts IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM ops_recon_scopes) OR EXISTS(SELECT FROM ops_recon_banks)
   OR EXISTS(SELECT FROM ops_recon_corrections) OR EXISTS(SELECT FROM ops_recon_explanations)
   OR EXISTS(SELECT FROM ops_receipts p WHERE p.recon_xid IS NOT NULL AND
          (p.receipt#>>'{journal,id}' IS NOT NULL OR p.receipt#>>'{current,journalId}' IS NOT NULL))
 THEN RAISE EXCEPTION 'reconciliation evidence must be retained' USING ERRCODE='LP007'; END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER ops_recon_snapshot ON recon_cuts;
DROP FUNCTION ops_recon_capture_banks();
DROP VIEW ops_recon_movement_proofs,ops_live_recon_explanations;
ALTER TABLE ops_receipts DROP COLUMN recon_xid;
DROP TABLE ops_recon_scopes,ops_recon_banks,ops_recon_corrections,ops_recon_explanations;
