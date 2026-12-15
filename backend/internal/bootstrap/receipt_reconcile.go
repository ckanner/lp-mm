package bootstrap

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (j *receiptJob) reconcile(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, receiptRecheck, j.digest).Scan(&j.status, &j.remaining, &j.candidate, &j.pending)
}

// Reconcile only the importer's own observations. The view owner resolves
// registry and ledger joins; the importer cannot query balances, entries,
// other customers' orders or any raw destination. This is an advisory match,
// not an authorization for settlement. Every allocation still needs the
// operator's grant, version check and an independently confirmed amount.
const receiptReconciliation = `
 CREATE TABLE IF NOT EXISTS public.lpmm_receipt_checks (
    occurred timestamptz NOT NULL DEFAULT clock_timestamp(),
    digest text NOT NULL REFERENCES public.lpmm_receipt_imports(digest),
    result text NOT NULL CHECK(result IN ('PENDING','MISMATCH','REVERSED','REVIEW',
        'UNMATCHED','AMBIGUOUS','READY','PARTIAL','ALLOCATED','SETTLED')),
    remaining numeric NOT NULL CHECK(remaining>=0),
    candidate bigint CHECK(candidate>0));
 CREATE OR REPLACE VIEW public.lpmm_receipt_matches WITH (security_barrier=true) AS
 SELECT i.digest,
   CASE
     WHEN c.original=0 AND l.proof IS NULL AND NOT EXISTS (
         SELECT FROM cash_evidence e WHERE e.entity_id=c.entity_id AND e.account_key=c.account_key
          AND e.statement_id=c.statement_id AND e.detail_id=c.detail_id) THEN 'PENDING'
     WHEN c.original=0 OR m.journal_id IS DISTINCT FROM c.original OR NOT posted.valid
          OR v.open<0 OR v.open>v.amount THEN 'MISMATCH'
     WHEN c.correction<>0 THEN 'REVERSED'
     WHEN c.reversal<>'' OR used.blocked THEN 'REVIEW'
     WHEN v.open=0 THEN CASE WHEN used.complete THEN 'SETTLED' ELSE 'ALLOCATED' END
     WHEN v.open<v.amount THEN 'PARTIAL'
     WHEN choices.n=1 THEN 'READY' WHEN choices.n>1 THEN 'AMBIGUOUS'
     ELSE 'UNMATCHED'
   END AS result,
   greatest(v.open,0) AS remaining,
   CASE WHEN choices.n=1 THEN choices.id END AS candidate
 FROM lpmm_receipt_imports i
 JOIN ops_cash_state c ON c.entity_id='issuer' AND c.verifier='receipt-source' AND c.event_id=i.proof
 CROSS JOIN LATERAL (SELECT (c.source->>'amount')::numeric AS amount,
    coalesce(c.remaining,c.source->>'amount')::numeric AS open,
    c.source->>'asset' AS asset,c.source->>'direction'='IN' AS inbound) v
 LEFT JOIN ops_movement_legs l ON l.entity_id=c.entity_id AND l.proof=i.proof AND l.leg_id=c.detail_id
 LEFT JOIN ops_movements m ON m.entity_id=l.entity_id AND m.operation_id=l.operation_id
   AND m.kind=c.source->>'purpose' AND m.party=c.institution_id
 CROSS JOIN LATERAL (
   SELECT count(*)=2 AND bool_and(e.currency=v.asset AND e.amount=v.amount
       AND e.account_key=CASE WHEN (e.side='D')=v.inbound THEN c.account_key ELSE c.counter_key END)
       AND count(DISTINCT e.side)=2 AS valid
   FROM entries e WHERE e.entity_id=c.entity_id AND e.journal_id=c.original
 ) posted
 CROSS JOIN LATERAL (
   SELECT bool_and(o.released AND o.received=o.receivable AND o.delivered=o.payable) AS complete,
      bool_or(o.review<>'' OR (NOT o.released AND o.due_us<=extract(epoch FROM statement_timestamp())*1000000)) AS blocked
   FROM settlement_status o
   WHERE o.entity_id=c.entity_id AND o.institution_id=c.institution_id AND o.id IN (
     SELECT a.obligation_id FROM settlement_actions a WHERE a.entity_id=c.entity_id AND a.evidence_id=c.evidence
     GROUP BY a.obligation_id HAVING sum(a.delta)>0)
 ) used
 CROSS JOIN LATERAL (
   SELECT count(*) AS n,min(id) AS id FROM (
      SELECT o.id FROM settlement_status o
      WHERE o.entity_id=c.entity_id AND o.institution_id=c.institution_id AND v.open>0
        AND o.review='' AND NOT o.released AND o.due_us>extract(epoch FROM statement_timestamp())*1000000
        AND CASE WHEN v.inbound THEN o.receive_currency=v.asset AND o.receivable-o.received=v.open
                 ELSE o.pay_currency=v.asset AND o.payable-o.delivered=v.open AND o.received=o.receivable END
      LIMIT 2
   ) matches
 ) choices;
 REVOKE ALL ON lpmm_receipt_checks,lpmm_receipt_matches FROM lpmm_app;
 GRANT SELECT ON lpmm_receipt_matches TO lpmm_receipt;
 GRANT INSERT(digest,result,remaining,candidate), SELECT(result,remaining,candidate) ON lpmm_receipt_checks TO lpmm_receipt;
`

// One database snapshot for the check, its output and the append-only audit.
// No suggestion on a blocked, reversed, inconsistent or unposted receipt.
// This importer accepts one leg. Use the same single-leg token as
// PendingMovementPage, including the issuer, never the proof alias.
const receiptRecheck = `INSERT INTO lpmm_receipt_checks(digest,result,remaining,candidate)
 SELECT digest,result,remaining,CASE WHEN result IN ('READY','PARTIAL') THEN candidate END
 FROM lpmm_receipt_matches WHERE digest=$1
 RETURNING result,trim_scale(remaining)::text,coalesce('S-'||candidate,'-'),
   (SELECT 'P-'||left(encode(sha256(convert_to('pending-movements-v1:'||p.entity_id||':'||p.physical_key,'UTF8')),'hex'),32)
    FROM lpmm_receipt_imports i JOIN ops_movement_proofs p ON p.entity_id='issuer' AND p.proof=i.proof
    WHERE i.digest=$1)`
