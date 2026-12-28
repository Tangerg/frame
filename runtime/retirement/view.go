package retirement

import (
	"context"
	"errors"
	"maps"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type View struct {
	Installation     frame.InstallationID           `json:"installation"`
	ExpectedRelease  framevalue.Digest              `json:"expectedRelease,omitzero"`
	UseConflict      *UseConflict                   `json:"useConflict,omitempty"`
	RetainedConflict *framehost.RetainedDependency  `json:"retainedConflict,omitempty"`
	ImportFailure    *ImportFailure                 `json:"importFailure,omitempty"`
	Instances        []Instance                     `json:"instances,omitempty"`
	Retained         []framehost.RetainedDependency `json:"retained,omitempty"`
	Executions       []Execution                    `json:"executions,omitempty"`
	Uses             []Use                          `json:"uses,omitempty"`
	Errors           []ObservationError             `json:"errors,omitempty"`
}

type UseConflict struct {
	ID         string                    `json:"id"`
	Dependency frame.ReleaseRef          `json:"dependency"`
	Binding    framehost.BindingSnapshot `json:"binding"`
}

type Instance struct {
	ID                string                  `json:"id"`
	Generation        uint64                  `json:"generation"`
	Source            frame.UnitRef           `json:"source"`
	Realm             framehost.RealmID       `json:"realm,omitempty"`
	State             framehost.InstanceState `json:"state"`
	ConsumerInstances []string                `json:"consumerInstances,omitempty"`
	Uses              []string                `json:"uses,omitempty"`
	Close             *frame.CloseOutcome     `json:"close,omitempty"`
	Failure           string                  `json:"failure,omitempty"`
}

type ImportFailure struct {
	Consumer  frame.UnitRef           `json:"consumer"`
	Import    frame.ImportRequirement `json:"import"`
	Providers []frame.ExportRef       `json:"providers"`
}

type Execution struct {
	ID         string                 `json:"id"`
	Generation uint64                 `json:"generation"`
	Source     frame.UnitRef          `json:"source"`
	Realm      string                 `json:"realm"`
	Profile    frame.Profile          `json:"profile"`
	State      framehost.AttemptState `json:"state"`
	ExitKind   string                 `json:"exitKind,omitempty"`
}

type Use struct {
	ID         string         `json:"id"`
	Host       *UseActivity   `json:"host,omitempty"`
	Protection *UseProtection `json:"protection,omitempty"`
}

type UseActivity struct {
	Close           *frame.CloseOutcome `json:"close,omitempty"`
	SettlementError string              `json:"settlementError,omitempty"`
}

type UseProtection struct {
	ParentID      string              `json:"parentId,omitempty"`
	ExecutionID   string              `json:"executionId,omitempty"`
	Instances     []string            `json:"instances"`
	HostRelease   *frame.ReleaseProof `json:"hostRelease,omitempty"`
	RealmExitKind string              `json:"realmExitKind,omitempty"`
}

type Source string

const (
	RetentionSource  Source = "retention"
	ProtectionSource Source = "protection"
)

func (Source) JSONSchemaEnum() []string {
	return []string{string(RetentionSource), string(ProtectionSource)}
}

type ObservationError struct {
	Source Source `json:"source"`
	Detail string `json:"detail"`
}

// Subject selects the instances that Observe reports: those of the Expected
// release, the OriginalInstances and those in Realms, together with their
// consumers. Refusal is the error that refused the retirement, if any.
type Subject struct {
	Expected          frame.ReleaseRef
	OriginalInstances []string
	Realms            []framehost.RealmID
	Refusal           error
}

// Observe reports as much as it can read. A source that cannot be read adds an
// ObservationError.
func Observe(ctx context.Context, h framehost.Host, subject Subject) View {
	view := View{Installation: subject.Expected.InstallationID, ExpectedRelease: subject.Expected.Release}
	view.observeRefusal(subject.Refusal)
	instances := view.observeInstances(h.Observations(), subject.OriginalInstances, subject.Realms)
	uses := view.originalUses()
	held, err := h.Admission().Retained(ctx, subject.Expected.InstallationID)
	view.Retained = held
	if err != nil {
		view.Errors = append(view.Errors, ObservationError{RetentionSource, frame.Diagnostic(err)})
	}
	protection, err := observeProtection(ctx, h.Durable(), sqlite.ProtectionScope{
		Release: subject.Expected, Instances: instances, Realms: subject.Realms, Uses: slices.Collect(maps.Keys(uses)),
	})
	if err != nil {
		view.Errors = append(view.Errors, ObservationError{ProtectionSource, frame.Diagnostic(err)})
	}
	view.observeExecutions(protection.Attempts)
	view.observeUses(h, protection.Uses, uses)
	return view
}

type protectionReader interface {
	ObserveProtection(context.Context, sqlite.ProtectionScope) (sqlite.ProtectionObservation, error)
}

func observeProtection(ctx context.Context, authority framehost.Durable, scope sqlite.ProtectionScope) (sqlite.ProtectionObservation, error) {
	if authority == nil {
		return sqlite.ProtectionObservation{}, nil
	}
	if reader, ok := authority.(protectionReader); ok {
		return reader.ObserveProtection(ctx, scope)
	}
	return sqlite.ProtectionObservation{}, errors.New("retirement: the Authority of the Host has no method ObserveProtection")
}

func (v *View) observeRefusal(err error) {
	if use, found := errors.AsType[*framehost.InstallationUseConflict](err); found {
		v.UseConflict = &UseConflict{use.UseID(), use.Dependency(), use.Binding()}
	}
	if business, found := errors.AsType[*framehost.RetainedDependencyConflict](err); found {
		v.RetainedConflict = new(business.Retention())
	}
	if binding, found := errors.AsType[framehost.ImportFailure](err); found {
		v.ImportFailure = &ImportFailure{binding.Consumer(), binding.Import(), binding.Providers()}
	}
}

func (v *View) observeInstances(observations []framehost.InstanceObservation, originals []string, realms []framehost.RealmID) []string {
	ids := make(map[string]bool)
	byID := make(map[string]framehost.InstanceObservation, len(observations))
	pending := slices.Clone(originals)
	for _, observed := range observations {
		byID[observed.ID] = observed
		if slices.Contains(realms, observed.Realm) ||
			(observed.Source.InstallationID == v.Installation && observed.Source.Release == v.ExpectedRelease) {
			pending = append(pending, observed.ID)
		}
	}
	for index := 0; index < len(pending); index++ {
		id := pending[index]
		if !ids[id] {
			ids[id] = true
			pending = append(pending, byID[id].ConsumerInstances...)
		}
	}
	for _, observed := range observations {
		if ids[observed.ID] {
			v.Instances = append(v.Instances, Instance{
				ID: observed.ID, Generation: observed.Generation, Source: observed.Source, Realm: observed.Realm,
				State: observed.State, ConsumerInstances: observed.ConsumerInstances, Uses: observed.Uses,
				Close: observed.Close, Failure: frame.Diagnostic(observed.Failure),
			})
		}
	}
	return slices.Collect(maps.Keys(ids))
}

func (v *View) observeExecutions(records []framehost.AttemptRecord) {
	for _, record := range records {
		attempt := record.Attempt
		v.Executions = append(v.Executions, Execution{
			ID: attempt.ID, Generation: attempt.Generation, Source: attempt.Source, Realm: attempt.Realm,
			Profile: attempt.Profile, State: record.State(), ExitKind: exitKind(record.Proof),
		})
	}
}

func (v *View) originalUses() map[string]*UseProtection {
	uses := make(map[string]*UseProtection)
	if v.UseConflict != nil {
		uses[v.UseConflict.ID] = nil
	}
	for _, instance := range v.Instances {
		for _, id := range instance.Uses {
			uses[id] = nil
		}
	}
	return uses
}

func (v *View) observeUses(h framehost.Host, records []sqlite.UseRecord, uses map[string]*UseProtection) {
	for _, record := range records {
		approval := record.Approval
		protection := &UseProtection{ParentID: approval.ParentID, ExecutionID: approval.ExecutionID, Instances: approval.Instances}
		if record.Proof != nil {
			protection.HostRelease, protection.RealmExitKind = record.Proof.Host, exitKind(record.Proof.Realm)
		}
		uses[approval.ID] = protection
	}
	for _, id := range slices.Sorted(maps.Keys(uses)) {
		use := Use{ID: id, Protection: uses[id]}
		if observed, found := h.ObserveUse(id); found {
			use.Host = &UseActivity{Close: observed.Close, SettlementError: frame.Diagnostic(observed.SettlementError)}
		}
		if use.Host != nil || use.Protection != nil {
			v.Uses = append(v.Uses, use)
		}
	}
}

func exitKind(proof *framehost.ExitProof) string {
	if proof == nil {
		return ""
	}
	return proof.Kind
}
