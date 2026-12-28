// Package browser runs plugin units in browser documents. The Runtime in a
// document prepares the plans that the Host approved and never chooses a
// provider.
package browser

import (
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// ExitScope names what exits as one: an execution with all its Uses, or one Use
// with the Uses delegated through it. The Runtime needs Admit before it runs
// anything in a scope, and states the scope's exit once.
type ExitScope struct {
	ExecutionID string `json:"executionId"`
	UseID       string `json:"useId,omitempty"`
}

type RemoteImport struct {
	Source frame.ExportRef `json:"source"`
	Token  string          `json:"token"`
}

// Import is one approved slot with exactly one source. Local names an object
// that this Runtime has prepared. Absent is the contract of an optional slot
// that has no provider.
type Import struct {
	Slot   string             `json:"slot"`
	Local  string             `json:"local,omitempty"`
	Remote *RemoteImport      `json:"remote,omitempty"`
	Absent *frame.ContractRef `json:"absent,omitempty"`
}

type Artifact struct {
	Path   string            `json:"path"`
	Digest framevalue.Digest `json:"digest"`
}

type PlannedUnit struct {
	Source            frame.UnitRef             `json:"source"`
	ConfigurationJSON string                    `json:"configurationJson"`
	Module            Artifact                  `json:"module"`
	Imports           []Import                  `json:"imports"`
	Exports           []frame.ExportDeclaration `json:"exports"`
}

type LocalPlan struct {
	ExecutionID string      `json:"executionId"`
	Unit        PlannedUnit `json:"unit"`
}

// PollRequest asks for the projection. With After, the Host waits a bounded
// time for a revision other than After.
type PollRequest struct {
	After string `json:"after,omitzero"`
}

// Poll is everything that is pending, not a list of events, so a lost
// response loses nothing. Revision changes when a plan or fence is added and
// when the Realm is sealed. A fence asks for the exit of exactly the scope
// that it names. A sealed Realm starts nothing new and stays sealed.
type Poll struct {
	Realm    framehost.RealmID `json:"realm"`
	Revision string            `json:"revision"`
	Sealed   bool              `json:"sealed"`
	Plans    []LocalPlan       `json:"plans"`
	Fences   []ExitScope       `json:"fences"`
}

// ReadyReport names the object behind every declared export of an execution.
type ReadyReport struct {
	ExecutionID string           `json:"executionId"`
	Objects     []PreparedObject `json:"objects"`
}

type PreparedObject struct {
	Export       string `json:"export"`
	ObjectID     string `json:"objectId"`
	MetadataJSON string `json:"metadataJson,omitzero"`
}

type Candidate struct {
	PublicationID string          `json:"publicationId"`
	Source        frame.ExportRef `json:"source"`
	MetadataJSON  string          `json:"metadataJson"`
}

// PointRead names the revision of a Point that a choice was made from.
type PointRead struct {
	Point    frame.ContractRef `json:"point"`
	Revision string            `json:"revision"`
}

// Snapshot is one consistent read of some Points. It reserves nothing: the Host
// refuses an acquisition when one of its Reads is no longer current.
type Snapshot struct {
	Reads      []PointRead `json:"reads"`
	Candidates []Candidate `json:"candidates"`
}

type Selection struct {
	Point          frame.ContractRef `json:"point"`
	Rule           string            `json:"rule"`
	PublicationIDs []string          `json:"publicationIds"`
}

// CommandID names one creation that a Runtime asks for: a Use or a
// publication. A slot holds one command at a time. The next one takes a
// higher Turn, counted from one, and the Host then refuses every late copy of
// the earlier ones. Reuse a slot only when its command needs neither a repeat
// nor a withdrawal any more.
type CommandID struct {
	Slot uint16 `json:"slot"`
	Turn uint32 `json:"turn"`
}

// AcquireRequest asks for one Use of the selected publications. Reads names
// every Point that the choice looked at, also those it selected nothing from.
// The exit of Owner also ends the Use.
type AcquireRequest struct {
	Command    CommandID   `json:"command"`
	Owner      ExitScope   `json:"owner"`
	Reads      []PointRead `json:"reads"`
	Selections []Selection `json:"selections"`
}

// AcquiredUse names one Use and its objects in selection order. The Runtime
// needs Admit before it touches the objects.
type AcquiredUse struct {
	ID      string    `json:"id"`
	Owner   ExitScope `json:"owner"`
	Objects []string  `json:"objects"`
}

func (u AcquiredUse) Scope() ExitScope {
	return ExitScope{ExecutionID: u.Owner.ExecutionID, UseID: u.ID}
}

// PublicationRequest adds a member to a Point that the unit declares.
type PublicationRequest struct {
	Command      CommandID               `json:"command"`
	ExecutionID  string                  `json:"executionId"`
	Export       frame.ExportDeclaration `json:"export"`
	ObjectID     string                  `json:"objectId"`
	MetadataJSON string                  `json:"metadataJson"`
}

// RouteGrant names the Use that carries a native event between two of its
// members. No control method returns it: the application must deliver it.
type RouteGrant struct {
	Contract frame.ContractRef `json:"contract"`
	Use      ExitScope         `json:"use"`
}
