package host

import (
	"context"
	"errors"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// Attempt is one stored request to execute a prepared unit. Its generations tie
// it to one preparation: a fenced scope or a later instance cannot use it.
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

// NewAttempt describes the execution of setup. realm names the authority that
// will own the execution.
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
		return errors.New("host: an attempt needs an ID, a realm, an epoch and a profile")
	}
	if a.Scope.Validate() != nil || a.ScopeGeneration == 0 || a.Generation == 0 {
		return errors.New("host: an attempt needs a scope, its generation and the generation of its instance")
	}
	return a.Binding().Validate()
}

// Binding shares its Units with the attempt.
func (a Attempt) Binding() BindingSnapshot {
	return BindingSnapshot{UnitRoots: []frame.UnitRef{a.Source}, Units: a.Units}
}

// LocalExit is the proof for an attempt that never started. Its driver knows
// that without external evidence.
func (a Attempt) LocalExit(kind, evidence string) ExitProof {
	return ExitProof{AttemptID: a.ID, Realm: a.Realm, Kind: kind, Evidence: []byte(evidence)}
}

const MaxExitEvidenceBytes = 1 << 20

// ExitProof must come from the driver that verified the exit. A timeout, a lost
// connection, a new epoch or an old PID proves nothing.
type ExitProof struct {
	AttemptID string `json:"attemptId"`
	Realm     string `json:"realm"`
	Kind      string `json:"kind"`
	Evidence  []byte `json:"evidence"`
}

func (p ExitProof) Valid() bool {
	return frame.ValidName(p.AttemptID) && frame.ValidName(p.Realm) && frame.ValidName(p.Kind) &&
		len(p.Evidence) != 0 && len(p.Evidence) <= MaxExitEvidenceBytes
}

func (p ExitProof) Proves(attemptID, realm string) bool {
	return p.AttemptID == attemptID && p.Realm == realm && p.Valid()
}

// AttemptState is a handoff while the exit is proven but the runner has not
// acknowledged it.
type AttemptState string

const (
	AttemptApproved AttemptState = "approved"
	AttemptHandoff  AttemptState = "handoff"
	AttemptReleased AttemptState = "released"
)

// Pending includes a handoff.
func (s AttemptState) Pending() bool {
	return s == AttemptApproved || s == AttemptHandoff
}

func (AttemptState) JSONSchemaEnum() []string {
	return []string{string(AttemptApproved), string(AttemptHandoff), string(AttemptReleased)}
}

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

// AttemptStore persists an attempt before its execution may start.
// SettleAttempt must also settle an attempt for which RecordAttempt never
// reported a result.
type AttemptStore interface {
	RecordAttempt(context.Context, Attempt) (CommitState, error)
	SettleAttempt(context.Context, Attempt, ExitProof) error
}

// AttemptProtection protects one attempt durably. Nothing may run before
// Approve succeeds, and only a proven exit may settle it.
type AttemptProtection struct {
	store   AttemptStore
	attempt Attempt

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

// Settle does nothing when the approval never committed.
func (p *AttemptProtection) Settle(ctx context.Context, proof ExitProof) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == NotCommitted {
		return nil
	}
	return p.store.SettleAttempt(ctx, p.attempt, proof)
}
