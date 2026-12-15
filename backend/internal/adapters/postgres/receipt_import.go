package postgres

import (
	"context"
	"errors"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

const receiptVerifier = "receipt-source"

// The registry guard covers the binding, currency, channel and both account
// dimensions. Recheck the current customer policy and primary clock after
// waiting for a competing importer. No balance or login material is read.
const receiptScope = `-- name: ReceiptScope :one
SELECT EXISTS (
 SELECT FROM registry_bindings b
 JOIN registry_externals e ON (e.entity_id,e.id)=(b.entity_id,b.external_id)
 JOIN ledger_accounts a ON (a.entity_id,a.account_key,a.currency)=(b.entity_id,b.account_key,b.currency)
 JOIN ledger_accounts c ON (c.entity_id,c.currency)=(b.entity_id,b.currency)
 JOIN budget_heads h ON h.entity_id=b.entity_id AND h.institution_id=c.owner_key AND h.asset=''
 JOIN registry_codes legal ON legal.entity_id=b.entity_id AND legal.kind='ENTITY' AND legal.active
 JOIN registry_codes asset ON asset.entity_id=b.entity_id AND asset.kind='CURRENCY' AND asset.code=b.currency AND asset.active
 JOIN registry_codes venue ON venue.entity_id=b.entity_id AND venue.kind='VENUE' AND venue.code=e.provider AND venue.active
 JOIN registry_codes channel ON channel.entity_id=b.entity_id AND channel.kind='CHANNEL'
    AND channel.code=$9 AND channel.channel_type='CHAIN' AND channel.active
 WHERE b.entity_id=$1 AND b.currency=$10 AND b.role='VENUE' AND b.external_id=$2 AND b.account_key=$3
   AND e.kind='CEX' AND e.active AND e.revision::text=$4 AND e.created_at<=$5::timestamptz
   AND a.registry_active AND a.category='VENUE' AND a.owner_key=e.provider AND a.subaccount=e.account_alias
   AND c.registry_active AND c.category='CLIENT' AND c.owner_key=$6 AND c.subaccount='UNALLOCATED' AND c.account_key=$7
   AND ($11::text='RECEIPT' OR EXISTS (
        SELECT FROM registry_recipients r
        WHERE r.entity_id=b.entity_id AND r.owner_kind='CUSTOMER' AND r.party=c.owner_key
          AND r.id=$12 AND r.revision::text=$13 AND r.target_ref=$14 AND r.active
          AND r.currency=b.currency AND r.network=channel.code AND r.channel=channel.code
          AND r.created_at<=$5::timestamptz))
   AND NOT EXISTS(SELECT FROM access_users u WHERE u.entity_id=b.entity_id AND u.principal=$8)
   AND h.policy->'Frozen'='false'::jsonb
   AND (h.policy->>'FromUS')::bigint <= (extract(epoch FROM $5::timestamptz)*1000000)::bigint
   AND $5::timestamptz <= clock_timestamp()
   AND (extract(epoch FROM clock_timestamp())*1000000)::bigint < (h.policy->>'UntilUS')::bigint
)`

// ImportReceipt accepts only the independently signed receipt lane. The
// caller checks the Ed25519 envelope, instance scope and validity window.
// VerifyMovement seals the original reference once and stages both proofs;
// operator review and financial posting remain separate transactions.
func (f *Facts) ImportReceipt(ctx context.Context, v mv.Verification) (Result, error) {
	return f.record(func() (Result, error) {
		if v.Verifier != receiptVerifier || v.Kind != "RECEIPT" && v.Kind != "DELIVERY" || v.Replaces != "" || len(v.Legs) != 1 {
			return Result{}, ErrInvalid
		}
		e := v.Legs[0]
		l := e.Leg
		if _, err := v.Seal(); err != nil || v.Kind == "RECEIPT" && l.Source != "user-credit" || !address.Supported(l.Currency, l.Network) {
			return Result{}, ErrInvalid
		}
		if _, err := f.q.ShareRegistry(ctx, v.Entity); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return Result{}, ErrInvalid
			}
			return Result{}, err
		}
		check := func() error {
			var allowed bool
			err := f.tx.QueryRow(ctx, receiptScope, v.Entity, l.ExternalID, l.LedgerKey, l.ExternalVersion, e.At(), v.Party, e.Counter, v.Verifier,
				l.Network, l.Currency, v.Kind, l.RecipientID, l.RecipientVersion, e.TargetRef).Scan(&allowed)
			if err == nil && !allowed {
				return ErrInvalid
			}
			return err
		}
		if err := check(); err != nil {
			return Result{}, err
		}
		result, err := f.VerifyMovement(ctx, v)
		if err != nil {
			return Result{}, err
		}
		return result, check()
	})
}

// LookupReceipt reports only a committed pair of importer proofs. It also
// works after an account is disabled and does not imply a journal was posted.
func (f *Facts) LookupReceipt(ctx context.Context, entity, verifier, proof string) (bool, error) {
	if !catalog.ValidSubject(entity) || verifier != receiptVerifier || !orders.ValidID(proof) || !mv.ValidProof(proof) {
		return false, ErrInvalid
	}
	const lookup = `-- name: LookupReceipt :one
SELECT EXISTS (
 SELECT FROM ops_movement_proofs p
 JOIN ops_cash_proofs c ON c.entity_id=p.entity_id AND c.verifier=p.verifier AND c.event_id=p.proof
 WHERE p.entity_id=$1 AND p.verifier=$2 AND p.proof=$3 AND p.prior_journal IS NULL
   AND p.body->>'Party'=c.institution_id AND p.body->>'Kind'=c.source->>'purpose'
   AND ((p.body->>'Kind'='RECEIPT' AND p.body#>>'{Legs,0,Leg,source}'='user-credit' AND c.source->>'direction'='IN')
     OR (p.body->>'Kind'='DELIVERY' AND p.body#>>'{Legs,0,Leg,source}'='' AND c.source->>'direction'='OUT'))
   AND (p.body#>>'{Legs,0,Leg,currency}',p.body#>>'{Legs,0,Leg,network}') IN
     (('BTC','BITCOIN'), ('ETH','ETHEREUM'), ('USDT','ETHEREUM'))
   AND p.body#>>'{Legs,0,Leg,currency}'=c.source->>'asset'
   AND p.body#>>'{Legs,0,Leg,ledgerKey}'=c.account_key AND p.body#>>'{Legs,0,Counter}'=c.counter_key
   AND p.body#>>'{Legs,0,Leg,amount}'=(CASE WHEN c.source->>'direction'='OUT' THEN '-' ELSE '' END)||(c.source->>'amount')
   AND c.proof=p.proof AND c.observed_us=p.occurred_us AND c.statement_id='mv-'||p.physical_key
)`
	var found bool
	err := f.tx.QueryRow(ctx, lookup, entity, verifier, proof).Scan(&found)
	return found && err == nil, err
}
