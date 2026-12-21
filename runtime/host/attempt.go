package host

import (
	"errors"

	"github.com/Tangerg/frame/sdk/go"
)

// Attempt is one durable execution request. It pins the exact preparation,
// including the scope generation and instance generation it runs under, so a
// fenced scope or a successor instance cannot reuse its protection.
type Attempt struct {
	ID              string        `json:"id"`
	Epoch           uint64        `json:"epoch"`
	Source          frame.UnitRef `json:"source"`
	Units           []UnitBinding `json:"units"`
	Realm           string        `json:"realm"`
	Profile         frame.Profile `json:"profile"`
	Scope           ScopeID       `json:"scope"`
	ScopeGeneration uint64        `json:"scopeGeneration"`
	Generation      uint64        `json:"generation"`
}

// NewAttempt projects the original preparation onto the request that protects
// its execution; realm names the authority that will own that execution.
func NewAttempt(setup Setup, realm string) Attempt {
	grant := setup.ScopeGrant()
	return Attempt{
		ID: setup.InstanceID(), Epoch: setup.Epoch(), Source: setup.instance.binding.Source, Units: setup.Snapshot().Units,
		Realm: realm, Profile: setup.instance.unit.Profile,
		Scope: grant.WireID(), ScopeGeneration: grant.Generation(), Generation: setup.Generation(),
	}
}

func (a Attempt) Validate() error {
	if !frame.ValidName(a.ID) || !frame.ValidName(a.Realm) || a.Epoch == 0 || a.Profile.Validate() != nil {
		return errors.New("host: invalid execution attempt")
	}
	if a.Scope.Validate() != nil || a.ScopeGeneration == 0 || a.Generation == 0 {
		return errors.New("host: attempt requires its exact scope and generations")
	}
	return a.Binding().Validate()
}

// Binding projects the protected graph from its one execution root.
// Its unit bindings belong to the caller's attempt.
func (a Attempt) Binding() BindingSnapshot {
	return BindingSnapshot{UnitRoots: []frame.UnitRef{a.Source}, Units: a.Units}
}

// LocalExit is the exit proof of an attempt that never started: its driver
// knows that outcome without external evidence.
func (a Attempt) LocalExit(kind, evidence string) ExitProof {
	return ExitProof{AttemptID: a.ID, Realm: a.Realm, ExitID: a.ID, Kind: kind, Evidence: []byte(evidence)}
}

// MaxExitEvidenceBytes bounds the opaque evidence of one exit proof. Every
// other proof field is a bounded name, so any valid proof is storable: an
// execution admitted today can always record the proof that releases it,
// independently of the business request budget.
const MaxExitEvidenceBytes = 1 << 20

// ValidExitEvidence reports whether evidence fits one storable exit proof.
func ValidExitEvidence(evidence []byte) bool {
	return len(evidence) != 0 && len(evidence) <= MaxExitEvidenceBytes
}

// ExitProof is accepted only from a trusted driver after it verifies its actual
// owner's evidence. Timeout, disconnect, a new epoch or an old PID is not proof.
type ExitProof struct {
	AttemptID string `json:"attemptId"`
	Realm     string `json:"realm"`
	ExitID    string `json:"exitId"`
	Kind      string `json:"kind"`
	Evidence  []byte `json:"evidence"`
}

// Valid reports whether every address and the original evidence are storable.
func (p ExitProof) Valid() bool {
	return frame.ValidName(p.AttemptID) && frame.ValidName(p.Realm) && frame.ValidName(p.ExitID) && frame.ValidName(p.Kind) && ValidExitEvidence(p.Evidence)
}

// Proves matches complete evidence to both parts of the execution address.
func (p ExitProof) Proves(attemptID, realm string) bool {
	return p.AttemptID == attemptID && p.Realm == realm && p.Valid()
}

// AttemptState records how far an attempt's protection has been released.
// Exit may be proven before the runner acknowledges it, so handoff must
// survive reconstruction without resurrecting execution protection.
type AttemptState string

const (
	AttemptApproved AttemptState = "approved"
	AttemptHandoff  AttemptState = "handoff"
	AttemptReleased AttemptState = "released"
)

// Pending includes exits awaiting acknowledgement from their original runner.
func (s AttemptState) Pending() bool {
	return s == AttemptApproved || s == AttemptHandoff
}

func (AttemptState) JSONSchemaEnum() []string {
	return []string{string(AttemptApproved), string(AttemptHandoff), string(AttemptReleased)}
}

// AttemptRecord is the durable view of one attempt and its release.
type AttemptRecord struct {
	Attempt      Attempt    `json:"attempt"`
	Proof        *ExitProof `json:"proof,omitempty"`
	Acknowledged bool       `json:"acknowledged"`
}

func (r AttemptRecord) ExitProven() bool {
	return r.Proof != nil && r.Proof.Proves(r.Attempt.ID, r.Attempt.Realm)
}

func (r AttemptRecord) State() AttemptState {
	if !r.ExitProven() {
		return AttemptApproved
	}
	if r.Acknowledged {
		return AttemptReleased
	}
	return AttemptHandoff
}
