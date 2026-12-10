// Package browser defines the Go-owned browser execution protocol. A Runtime
// materializes approved plans; these messages never delegate provider selection.
package browser

import (
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type Authority struct {
	ID    string `json:"id"`
	Epoch string `json:"epoch"`
}

type Execution struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
}

type LocalExport struct {
	InstanceID string                `json:"instanceId"`
	Name       string                `json:"name"`
	Contract   framehost.ContractRef `json:"contract"`
}

type RemoteImport struct {
	Source framehost.ExportRef `json:"source"`
	Token  string              `json:"token"`
}

// An approved slot carries exactly one source. An absent optional slot retains
// the contract the Host approved without a provider.
type Import struct {
	Slot   string                 `json:"slot"`
	Local  *LocalExport           `json:"local,omitempty"`
	Remote *RemoteImport          `json:"remote,omitempty"`
	Absent *framehost.ContractRef `json:"absent,omitempty"`
}

type Artifact struct {
	Path   string       `json:"path"`
	Digest value.Digest `json:"digest"`
}

type PlannedUnit struct {
	Source            framehost.UnitRef             `json:"source"`
	ConfigurationJSON string                        `json:"configurationJson"`
	Module            Artifact                      `json:"module"`
	Imports           []Import                      `json:"imports"`
	Exports           []framehost.ExportDeclaration `json:"exports"`
}

type LocalPlan struct {
	Protocol      string            `json:"protocol"`
	ApprovalToken string            `json:"approvalToken"`
	Authority     Authority         `json:"authority"`
	Realm         framehost.RealmID `json:"realm"`
	Execution     Execution         `json:"execution"`
	ScopeRef
	Unit PlannedUnit `json:"unit"`
}

func (p LocalPlan) clone() LocalPlan {
	p.Unit.Exports = append([]framehost.ExportDeclaration{}, p.Unit.Exports...)
	p.Unit.Imports = slices.Clone(p.Unit.Imports)
	for index := range p.Unit.Imports {
		payload := &p.Unit.Imports[index]
		switch {
		case payload.Local != nil:
			payload.Local = new(*payload.Local)
		case payload.Remote != nil:
			payload.Remote = new(*payload.Remote)
		case payload.Absent != nil:
			payload.Absent = new(*payload.Absent)
		}
	}
	return p
}

type PlanAdmissionDecision string

const (
	PlanAdmitted        PlanAdmissionDecision = "admitted"
	PlanCleanupRequired PlanAdmissionDecision = "cleanupRequired"
	PlanNotAdmitted     PlanAdmissionDecision = "notAdmitted"
	PlanSettled         PlanAdmissionDecision = "settled"
)

// An uncertain admission keeps its original local owner. Only the exact
// original attempt can establish whether that owner owes an execution proof.
type PlanAdmission struct {
	Authority Authority             `json:"authority"`
	Realm     framehost.RealmID     `json:"realm"`
	Execution Execution             `json:"execution"`
	Decision  PlanAdmissionDecision `json:"decision"`
}

// ScopeRef names one scope generation. Plans, grants and proofs carry the
// generation that admitted them; a poll lists the generations now fenced.
type ScopeRef struct {
	ScopeID         string `json:"scopeId"`
	ScopeGeneration string `json:"scopeGeneration"`
}

// PollRequest reads the current projection. After names the Revision a caller
// has already observed; the Host then holds the read for a bounded time until
// the projection advances past it.
type PollRequest struct {
	After string `json:"after,omitzero"`
}

// Poll is a complete pending projection, not an event log. A missed response
// cannot lose a plan or fence; their original owners remove settled entries.
// Revision advances whenever the projection gains a plan or fence or its Realm
// seals, so a caller holding a projection waits only for work it has not seen.
type Poll struct {
	Authority Authority         `json:"authority"`
	Realm     framehost.RealmID `json:"realm"`
	Revision  string            `json:"revision"`
	Plans     []LocalPlan       `json:"plans"`
	Fences    []ScopeRef        `json:"fences"`
}

type ObjectRef struct {
	Export   LocalExport `json:"export"`
	ObjectID string      `json:"objectId"`
}

type ReadyReport struct {
	OperationID string            `json:"operationId"`
	Authority   Authority         `json:"authority"`
	Realm       framehost.RealmID `json:"realm"`
	Execution   Execution         `json:"execution"`
	Objects     []PreparedObject  `json:"objects"`
}

type PreparedObject struct {
	Object       ObjectRef `json:"object"`
	MetadataJSON string    `json:"metadataJson,omitzero"`
}

type UseGrant struct {
	OperationID   string            `json:"operationId"`
	ParentUseID   string            `json:"parentUseId,omitempty"`
	ID            string            `json:"id"`
	ApprovalToken string            `json:"approvalToken"`
	Authority     Authority         `json:"authority"`
	Realm         framehost.RealmID `json:"realm"`
	Execution     Execution         `json:"execution"`
	ScopeRef
	Objects []ObjectRef `json:"objects"`
}

type Candidate struct {
	PublicationID string              `json:"publicationId"`
	Source        framehost.ExportRef `json:"source"`
	MetadataJSON  string              `json:"metadataJson"`
	Token         string              `json:"token"`
}

type PointSnapshot struct {
	Point      framehost.ContractRef `json:"point"`
	Revision   string                `json:"revision"`
	Candidates []Candidate           `json:"candidates"`
}

type SnapshotRequest struct {
	OperationID string   `json:"operationId"`
	Points      []string `json:"points"`
}

type Snapshot struct {
	ID        string          `json:"id"`
	Authority Authority       `json:"authority"`
	Points    []PointSnapshot `json:"points"`
}

func (s Snapshot) clone() Snapshot {
	s.Points = slices.Clone(s.Points)
	for index := range s.Points {
		s.Points[index].Candidates = slices.Clone(s.Points[index].Candidates)
	}
	return s
}

type Selection struct {
	Point      framehost.ContractRef `json:"point"`
	Candidates []string              `json:"candidates"`
	Rule       string                `json:"rule"`
}

type AcquireRequest struct {
	OperationID string      `json:"operationId"`
	SnapshotID  string      `json:"snapshotId"`
	Execution   Execution   `json:"execution"`
	Selections  []Selection `json:"selections"`
	ParentUseID string      `json:"parentUseId,omitempty"`
}

type PublicationRequest struct {
	OperationID  string            `json:"operationId"`
	Authority    Authority         `json:"authority"`
	Realm        framehost.RealmID `json:"realm"`
	Execution    Execution         `json:"execution"`
	Object       ObjectRef         `json:"object"`
	MetadataJSON string            `json:"metadataJson"`
}

type Publication struct {
	ID          string    `json:"id"`
	OperationID string    `json:"operationId"`
	Revision    string    `json:"revision"`
	Object      ObjectRef `json:"object"`
}

type Decision string

const (
	Accepted Decision = "accepted"
	Rejected Decision = "rejected"
	Unknown  Decision = "unknown"
)

type DecisionResult struct {
	Decision Decision `json:"decision"`
	Problem  string   `json:"problem,omitempty"`
}

type PublicationResult struct {
	Decision    Decision     `json:"decision"`
	Publication *Publication `json:"publication,omitempty"`
	Problem     string       `json:"problem,omitempty"`
}

type Withdrawal struct {
	Authority   Authority `json:"authority"`
	OperationID string    `json:"operationId"`
}

type RouteGrant struct {
	ID  string   `json:"id"`
	Use UseGrant `json:"use"`
}

type CloseProof struct {
	CloseID   string            `json:"closeId"`
	Authority Authority         `json:"authority"`
	Realm     framehost.RealmID `json:"realm"`
	Execution Execution         `json:"execution"`
	ScopeRef
	ScopeKind              CloseScopeKind     `json:"scopeKind"`
	UseID                  string             `json:"useId,omitempty"`
	PublicationOperationID string             `json:"publicationOperationId,omitempty"`
	Instances              []string           `json:"instances"`
	Status                 frame.ReleaseState `json:"status"`
}

type ProofAcknowledgement struct {
	CloseID   string    `json:"closeId"`
	Recorded  bool      `json:"recorded"`
	Authority Authority `json:"authority"`
}

type ReconnectRequest struct {
	Authority  Authority         `json:"authority"`
	Realm      framehost.RealmID `json:"realm"`
	Executions []Execution       `json:"executions"`
}

type ReconnectMode string

const (
	Revalidated ReconnectMode = "revalidated"
	CleanupOnly ReconnectMode = "cleanupOnly"
)

type ReconnectResult struct {
	Authority  Authority              `json:"authority"`
	Realm      framehost.RealmID      `json:"realm"`
	Mode       ReconnectMode          `json:"mode"`
	Executions []RevalidatedExecution `json:"executions"`
}

type RevalidatedExecution struct {
	Execution Execution `json:"execution"`
	ScopeRef
}

type CloseScopeKind string

const (
	ExecutionScope   CloseScopeKind = "execution"
	UseScope         CloseScopeKind = "use"
	PublicationScope CloseScopeKind = "publication"
)

func (Decision) JSONSchemaEnum() []string {
	return []string{string(Accepted), string(Rejected), string(Unknown)}
}
func (PlanAdmissionDecision) JSONSchemaEnum() []string {
	return []string{string(PlanAdmitted), string(PlanCleanupRequired), string(PlanNotAdmitted), string(PlanSettled)}
}
func (ReconnectMode) JSONSchemaEnum() []string {
	return []string{string(Revalidated), string(CleanupOnly)}
}
func (CloseScopeKind) JSONSchemaEnum() []string {
	return []string{string(ExecutionScope), string(UseScope), string(PublicationScope)}
}
