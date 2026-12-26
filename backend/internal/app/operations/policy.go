package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// PolicyProposal is what one person proposes about a series of the wallet policies. The
// expected version is the one that the page has shown, zero while there is none.
type PolicyProposal struct {
	OperationID     string               `json:"operationId"`
	Kind            string               `json:"kind"`
	Key             string               `json:"key"`
	ExpectedVersion string               `json:"expectedVersion"`
	Content         walletpolicy.Columns `json:"content"`
	Reason          string               `json:"reason"`
}

// PolicyDecision is what somebody says about a proposal. Another person's agreement
// publishes it. Refusing one's own proposal takes it back.
type PolicyDecision struct {
	OperationID string `json:"operationId"`
	ProposalID  string `json:"-"`
	Consent     string `json:"consent"`
	Reason      string `json:"reason"`
}

// PolicyStop takes effect at once and needs one person. It does not say what the page has
// shown: a stop does not fail because somebody else was quicker.
type PolicyStop struct {
	OperationID string `json:"operationId"`
	Kind        string `json:"kind"`
	Key         string `json:"key"`
	Reason      string `json:"reason"`
}

func (c PolicyProposal) CommandID() string { return c.OperationID }
func (c PolicyDecision) CommandID() string { return c.OperationID }
func (c PolicyStop) CommandID() string     { return c.OperationID }

const (
	policyPrefix  = "WALLET_POLICY_"
	PolicyPropose = policyPrefix + "PROPOSE"
	PolicyApprove = policyPrefix + "APPROVE"
	PolicyReject  = policyPrefix + "REJECT"
	PolicyHalt    = policyPrefix + "STOP"
)

// What became of a command about a policy. Nothing changes by a stop of what is
// stopped already, or of what has no version.
const (
	PolicyProposed  = "PROPOSED"
	PolicyPublished = "PUBLISHED"
	PolicyRejected  = "REJECTED"
	PolicyStale     = "STALE" // Overtaken, or ended by a stop.
	PolicyUnchanged = "UNCHANGED"
)

// Why a command about a policy was refused.
const (
	PolicySame    = "POLICY_SAME"      // It says what applies already.
	PolicyDecided = "ALREADY_DECIDED"  // Somebody has decided about the proposal.
	PolicyLate    = "PROPOSAL_EXPIRED" // Nobody has decided in time.
	PolicyRefused = "POLICY_REFUSED"   // The database has refused what this program thought right.
	PolicyHeld    = "STOP_NOT_TAKEN"   // A stop has waited too long. Everything goes on as before.
)

func policyIntent(entity, operation, action, reason string, parts ...any) WalletIntent {
	fixed, _ := json.Marshal([]any{entity, parts, reason}) // Texts always fit.
	sum := sha256.Sum256(fixed)
	return WalletIntent{operation, action, reason, hex.EncodeToString(sum[:])}
}

// Intent is the command as the common records know it. The reason is for everybody who
// may read them.
func (c PolicyProposal) Intent(entity string) WalletIntent {
	return policyIntent(entity, c.OperationID, PolicyPropose, c.Reason, c.Kind, c.Key, c.ExpectedVersion, c.Content)
}

func (c PolicyDecision) Intent(entity string) WalletIntent {
	action := PolicyReject
	if c.Consent == Agree {
		action = PolicyApprove
	}
	return policyIntent(entity, c.OperationID, action, c.Reason, c.ProposalID)
}

func (c PolicyStop) Intent(entity string) WalletIntent {
	return policyIntent(entity, c.OperationID, PolicyHalt, c.Reason, c.Kind, c.Key)
}

// WalletGrant is the right that belongs to an action on the wallet, also for reading its
// receipt again. Other actions have none of these.
func WalletGrant(action string) string {
	switch {
	case strings.HasPrefix(action, ReviewPrefix), strings.HasPrefix(action, recoveryPrefix), strings.HasPrefix(action, viewPrefix):
		return id.WalletCompliance
	case action == PolicyHalt:
		return id.WalletStops
	case strings.HasPrefix(action, policyPrefix):
		return id.WalletPolicies
	}
	return ""
}

// ReadsPolicies says who sees what applies and what is proposed: whoever acts under a
// policy, and whoever changes or stops one.
func (s Operator) ReadsPolicies() bool {
	return s.Valid() && s.Has(id.WalletPayoutsRead) || s.CanWrite(id.WalletPayouts) || s.CanWrite(id.WalletPolicies) || s.CanWrite(id.WalletStops)
}

// ProposalStates is where a proposal stands. Being withdrawn or too
// late is never recorded, and being overtaken only where a stop has done it.
var ProposalStates = []string{PolicyProposed, PolicyPublished, PolicyRejected, "WITHDRAWN", PolicyStale, "EXPIRED"}

// WalletPolicyPage has every series, also those that nobody has published.
type WalletPolicyPage struct {
	AsOf  string         `json:"asOf"`
	Items []WalletPolicy `json:"items"`
}

// WalletPolicy is the version that applies. Without one the version is zero and there is
// no content: no number is made up. A series that can be stopped is stopped then.
type WalletPolicy struct {
	Kind        string               `json:"kind"`
	Key         string               `json:"key"`
	Version     string               `json:"version"`
	Content     walletpolicy.Columns `json:"content"`
	Stoppable   bool                 `json:"stoppable"`
	Stopped     bool                 `json:"stopped"`
	ProposalID  string               `json:"proposalId"`
	Reason      string               `json:"reason"`
	RequestedBy string               `json:"requestedBy"`
	ApprovedBy  string               `json:"approvedBy"`
	PublishedAt *string              `json:"publishedAt"`
}

// WalletProposalPage is one page of the proposals, the newest first. The published ones
// are the history of the versions.
type WalletProposalPage struct {
	AsOf       string           `json:"asOf"`
	Items      []WalletProposal `json:"items"`
	NextCursor string           `json:"nextCursor"`
}

// WalletProposal says what this person can do about it at the moment.
type WalletProposal struct {
	ProposalID       string               `json:"proposalId"`
	Kind             string               `json:"kind"`
	Key              string               `json:"key"`
	ExpectedVersion  string               `json:"expectedVersion"`
	CurrentVersion   string               `json:"currentVersion"`
	PublishedVersion string               `json:"publishedVersion"`
	Content          walletpolicy.Columns `json:"content"`
	Stop             bool                 `json:"stop"`
	Reason           string               `json:"reason"`
	Status           string               `json:"status"`
	RequestedBy      string               `json:"requestedBy"`
	RequestedAt      string               `json:"requestedAt"`
	ExpiresAt        string               `json:"expiresAt"`
	DecidedBy        string               `json:"decidedBy"`
	DecidedAt        *string              `json:"decidedAt"`
	DecisionReason   string               `json:"decisionReason"`
	Actions          []string             `json:"actions"`
}
