package host

import (
	"context"
	"errors"
	"sync"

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
	return frame.ValidName(p.AttemptID) && frame.ValidName(p.Realm) && frame.ValidName(p.ExitID) && frame.ValidName(p.Kind) &&
		len(p.Evidence) != 0 && len(p.Evidence) <= MaxExitEvidenceBytes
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

// AttemptStore persists what a driver needs before it may start an execution
// that can outlive this Host. SettleAttempt also concludes an approval whose
// commit was never acknowledged.
type AttemptStore interface {
	RecordAttempt(context.Context, Attempt) (CommitState, error)
	SettleAttempt(context.Context, Attempt, ExitProof) error
}

// AttemptProtection is the durable protection of one attempt. Nothing may run
// before Approve succeeds, and only a proven exit may settle it.
type AttemptProtection struct {
	store   AttemptStore
	attempt Attempt

	// mu spans each write, so a settlement sees how the approval concluded even
	// when a panic interrupted it.
	mu    sync.Mutex
	state CommitState
}

func NewAttemptProtection(store AttemptStore, attempt Attempt) *AttemptProtection {
	return &AttemptProtection{store: store, attempt: attempt, state: NotCommitted}
}

func (p *AttemptProtection) Approve(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state = CommitIndeterminate
	state, err := p.store.RecordAttempt(ctx, p.attempt)
	p.state = state
	return err
}

// Settle releases the attempt. An approval that never committed left nothing
// to release.
func (p *AttemptProtection) Settle(ctx context.Context, proof ExitProof) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == NotCommitted {
		return nil
	}
	return p.store.SettleAttempt(ctx, p.attempt, proof)
}
