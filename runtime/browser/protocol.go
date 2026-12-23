// Package browser defines the Go-owned browser execution protocol. A Runtime
// materializes approved plans; these messages never delegate provider selection.
// They name what the other side already holds and copy none of its facts.
package browser

import (
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// ExitScope names what exits as one: an execution with all its Uses, or one Use
// with the Uses delegated through it. A Runtime is admitted to a scope before it
// runs anything there, and states the scope's exit once.
type ExitScope struct {
	ExecutionID string `json:"executionId"`
	UseID       string `json:"useId,omitempty"`
}

type RemoteImport struct {
	Source frame.ExportRef `json:"source"`
	Token  string          `json:"token"`
}

// An approved slot carries exactly one source. Local names an object that this
// Runtime has already prepared. An absent optional slot retains the contract the
// Host approved without a provider.
type Import struct {
	Slot   string             `json:"slot"`
	Local  string             `json:"local,omitempty"`
	Remote *RemoteImport      `json:"remote,omitempty"`
	Absent *frame.ContractRef `json:"absent,omitempty"`
}

type Artifact struct {
	Path   string       `json:"path"`
	Digest value.Digest `json:"digest"`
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
// A fence asks for the exit of exactly the scope it names. A Realm is Sealed for
// good, including once an earlier Host opened it, and then admits only cleanup.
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

// PointRead names the membership of one Point that a choice was made from.
type PointRead struct {
	Point    frame.ContractRef `json:"point"`
	Revision string            `json:"revision"`
}

// Snapshot is one consistent read of the requested Points. It reserves nothing:
// an acquisition repeats its Reads, and the Host refuses them once one has moved.
type Snapshot struct {
	Reads      []PointRead `json:"reads"`
	Candidates []Candidate `json:"candidates"`
}

type Selection struct {
	Point          frame.ContractRef `json:"point"`
	Rule           string            `json:"rule"`
	PublicationIDs []string          `json:"publicationIds"`
}

// CommandID names one creation that a Runtime asks its Host for: a Use or a
// publication. A slot holds one command at a time, and the next one in it takes
// a higher Turn, counted from one. The last Turn of a slot therefore refuses
// every copy of an earlier request, however late it arrives. A Runtime moves a
// slot on once it will neither repeat nor withdraw the command in it. The range
// of Slot bounds what the Host remembers of one Realm.
type CommandID struct {
	Slot uint16 `json:"slot"`
	Turn uint32 `json:"turn"`
}

// AcquireRequest asks for one Use of the selected publications. Reads covers
// every Point the choice looked at, including those it selected nothing from.
// The exit of Owner also ends the Use.
type AcquireRequest struct {
	Command    CommandID   `json:"command"`
	Owner      ExitScope   `json:"owner"`
	Reads      []PointRead `json:"reads"`
	Selections []Selection `json:"selections"`
}

// AcquiredUse names one Use and its objects in selection order. It carries no
// authority: a Runtime may touch the objects only once it is admitted to the Use.
type AcquiredUse struct {
	ID      string    `json:"id"`
	Owner   ExitScope `json:"owner"`
	Objects []string  `json:"objects"`
}

// Scope names this Use for admission, delegation and exit.
func (u AcquiredUse) Scope() ExitScope {
	return ExitScope{ExecutionID: u.Owner.ExecutionID, UseID: u.ID}
}

// PublicationRequest offers one more member of a Point the Unit declares.
type PublicationRequest struct {
	Command      CommandID               `json:"command"`
	ExecutionID  string                  `json:"executionId"`
	Export       frame.ExportDeclaration `json:"export"`
	ObjectID     string                  `json:"objectId"`
	MetadataJSON string                  `json:"metadataJson"`
}

// RouteGrant names the Use that carries a native event between two of its
// members. The application delivers it; no control method returns one.
type RouteGrant struct {
	Contract frame.ContractRef `json:"contract"`
	Use      ExitScope         `json:"use"`
}
