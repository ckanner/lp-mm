package registry

import (
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func (q Query) Valid() bool {
	if q.ID != "" && !recon.ValidRef(q.ID) || q.Kind != "" && !catalog.ValidSubject(q.Kind) || q.Status != "" && q.Status != "ACTIVE" && q.Status != "DISABLED" ||
		q.Search != "" && (q.Resource != "externals" || !safeText(q.Search)) || q.Currency != "" && !currency.MatchString(q.Currency) {
		return false
	}
	if q.Resource == "recipients" {
		return q.Kind == "" && (q.Party == "" || catalog.ValidSubject(q.Party)) && (q.Channel == "" || catalog.ValidSubject(q.Channel)) &&
			(q.OwnerKind == "" || q.OwnerKind == "CUSTOMER" || q.OwnerKind == "OWN" && q.Party == "")
	}
	return slices.Contains([]string{"dictionaries", "accounts", "externals"}, q.Resource) && q.OwnerKind == "" && q.Party == "" && q.Channel == "" &&
		(q.Currency == "" || q.Resource == "accounts")
}

func (q Query) Scope() string {
	q.Cursor = ""
	return digest(q)
}

func (m Movement) Valid() bool {
	if !orders.ValidID(m.OperationID) || !orders.ValidID(m.LegID) || !orders.ValidID(m.ExternalID) || m.ExternalRevision <= 0 ||
		!recon.ValidRef(m.LedgerKey) || !owner(m.OwnerKind, m.Party) || !catalog.ValidSubject(m.Channel) ||
		m.At.Location() != time.UTC || m.At.UnixMicro() <= 0 || m.At.Nanosecond()%1000 != 0 {
		return false
	}
	scale, e := amount.FiatScale(m.Currency)
	bank := e == nil
	if bank {
		if m.Network != "" {
			return false
		}
	} else {
		if m.Channel != m.Network || !address.Supported(m.Currency, m.Network) {
			return false
		}
		scale = map[string]int{"BTC": 8, "USDT": 6, "ETH": 18}[m.Currency]
	}
	n, e := amount.ParsePositive(m.Amount, scale)
	if e != nil || n.String() != m.Amount {
		return false
	}
	if m.Direction == "INBOUND" {
		return m.RecipientID == "" && m.RecipientRevision == 0 && m.Proof == "" && m.RevealID == ""
	}
	if m.Direction != "OUTBOUND" || !orders.ValidID(m.RecipientID) || m.RecipientRevision <= 0 || !reference.MatchString(m.Proof) {
		return false
	}
	if bank {
		return orders.ValidID(m.RevealID) && m.Session != "" && len(m.Session) <= 256
	}
	return m.RevealID == ""
}

// Batch checks request identity before any locks or one-shot disclosures.
func Batch(req []Movement) bool {
	if len(req) < 1 || len(req) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, m := range req {
		if !m.Valid() || seen[m.LegID] || m.OperationID != req[0].OperationID || m.Session != req[0].Session {
			return false
		}
		seen[m.LegID] = true
	}
	return true
}
