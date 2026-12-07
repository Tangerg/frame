package retirement

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// View is one installation's retirement diagnostics.
type View struct {
	Installation     framehost.InstallationID       `json:"installation"`
	ExpectedRelease  value.Digest                   `json:"expectedRelease,omitzero"`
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
	Dependency framehost.ReleaseRef      `json:"dependency"`
	Binding    framehost.BindingSnapshot `json:"binding"`
}

type Instance struct {
	ID                string                  `json:"id"`
	Generation        uint64                  `json:"generation"`
	Source            framehost.UnitRef       `json:"source"`
	Realm             framehost.RealmID       `json:"realm,omitempty"`
	State             framehost.InstanceState `json:"state"`
	ConsumerInstances []string                `json:"consumerInstances,omitempty"`
	Uses              []string                `json:"uses,omitempty"`
	Close             *frame.CloseOutcome     `json:"close,omitempty"`
	Failure           string                  `json:"failure,omitempty"`
}

type ImportFailure struct {
	Consumer  framehost.UnitRef           `json:"consumer"`
	Import    framehost.ImportRequirement `json:"import"`
	Providers []framehost.ExportRef       `json:"providers"`
}

type Execution struct {
	ID             string                 `json:"id"`
	Generation     uint64                 `json:"generation"`
	Source         framehost.UnitRef      `json:"source"`
	Realm          string                 `json:"realm"`
	Profile        framehost.Profile      `json:"profile"`
	State          framehost.AttemptState `json:"state"`
	RecordedProofs []RecordedProof        `json:"recordedProofs,omitempty"`
	Exit           *Exit                  `json:"exit,omitempty"`
}

type RecordedProof struct {
	Scope string `json:"scope"`
	ID    string `json:"id"`
}

type Exit struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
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
	ParentID    string              `json:"parentId,omitempty"`
	ExecutionID string              `json:"executionId,omitempty"`
	Instances   []string            `json:"instances"`
	HostRelease *frame.ReleaseProof `json:"hostRelease,omitempty"`
	RealmExit   *Exit               `json:"realmExit,omitempty"`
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

// Subject names the installation release under observation and the original
// instances and Realms that participated in it.
type Subject struct {
	Expected          framehost.ReleaseRef
	OriginalInstances []string
	Realms            []framehost.RealmID
	Refusal           error
}

// Observe never fails: each source that cannot be read adds an
// ObservationError, and the remaining sources still contribute.
func Observe(ctx context.Context, h framehost.Host, subject Subject) View {
	view := View{Installation: subject.Expected.InstallationID, ExpectedRelease: subject.Expected.Release}
	view.observeRefusal(subject.Refusal)
	realms := lo.SliceToMap(subject.Realms, func(realm framehost.RealmID) (framehost.RealmID, bool) { return realm, true })
	instances := view.observeInstances(h.Observations(), subject.OriginalInstances, realms)
	held, err := h.Admission().Retained(ctx, subject.Expected.InstallationID)
	view.Retained = held
	if err != nil {
		view.Errors = append(view.Errors, ObservationError{RetentionSource, Detail(err)})
	}
	protection, err := observeProtection(ctx, h.Durable())
	if err != nil {
		view.Errors = append(view.Errors, ObservationError{ProtectionSource, Detail(err)})
	}
	// A durable execution can outlive its Host instance; its Uses still belong
	// to this view through the execution it was matched by.
	related := maps.Clone(instances)
	maps.Copy(related, view.observeExecutions(protection, instances, realms))
	view.observeUses(h, protection.Uses, related)
	return view
}

type protectionReader interface {
	ObserveProtection(context.Context) (sqlite.ProtectionObservation, error)
}

func observeProtection(ctx context.Context, authority framehost.Durable) (sqlite.ProtectionObservation, error) {
	if authority == nil {
		return sqlite.ProtectionObservation{}, nil
	}
	if reader, ok := authority.(protectionReader); ok {
		return reader.ObserveProtection(ctx)
	}
	return sqlite.ProtectionObservation{}, errors.New("retirement: durable authority does not provide protection observations")
}

func (s *View) observeRefusal(err error) {
	if use, found := errors.AsType[*framehost.InstallationUseConflict](err); found {
		s.UseConflict = &UseConflict{use.UseID(), use.Dependency(), use.Binding()}
	}
	if business, found := errors.AsType[*framehost.RetainedDependencyConflict](err); found {
		s.RetainedConflict = new(business.Retention())
	}
	if binding, found := errors.AsType[framehost.ImportFailure](err); found {
		s.ImportFailure = &ImportFailure{binding.Consumer(), binding.Import(), binding.Providers()}
	}
}

func (s *View) observeInstances(observations []framehost.InstanceObservation, originals []string, realms map[framehost.RealmID]bool) map[string]bool {
	ids := make(map[string]bool)
	byID := make(map[string]framehost.InstanceObservation, len(observations))
	pending := slices.Clone(originals)
	for _, observed := range observations {
		byID[observed.ID] = observed
		if realms[observed.Realm] ||
			(observed.Source.InstallationID == s.Installation && observed.Source.Release == s.ExpectedRelease) {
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
			s.Instances = append(s.Instances, Instance{
				ID: observed.ID, Generation: observed.Generation, Source: observed.Source, Realm: observed.Realm,
				State: observed.State, ConsumerInstances: observed.ConsumerInstances, Uses: observed.Uses,
				Close: observed.Close, Failure: Detail(observed.Failure),
			})
		}
	}
	return ids
}

func (s *View) observeExecutions(observation sqlite.ProtectionObservation, instances map[string]bool, realms map[framehost.RealmID]bool) map[string]bool {
	executions := make(map[string]bool)
	proofs := lo.GroupByMap(observation.Proofs, func(proof sqlite.RecordedExitProof) (string, RecordedProof) {
		return proof.AttemptID, RecordedProof{Scope: proof.Scope, ID: proof.ProofID}
	})
	for _, record := range observation.Attempts {
		attempt := record.Attempt
		original := instances[attempt.ID] || realms[framehost.RealmID(attempt.Realm)]
		if !original && (!record.State().Pending() || !s.inBinding(attempt.Binding())) {
			continue
		}
		executions[attempt.ID] = true
		s.Executions = append(s.Executions, Execution{
			ID: attempt.ID, Generation: attempt.Generation, Source: attempt.Source, Realm: attempt.Realm,
			Profile: attempt.Profile, State: record.State(), RecordedProofs: proofs[attempt.ID], Exit: executionExit(record.Proof),
		})
	}
	return executions
}

func (s *View) observeUses(h framehost.Host, records []sqlite.UseRecord, related map[string]bool) {
	uses := make(map[string]*UseProtection)
	if s.UseConflict != nil {
		uses[s.UseConflict.ID] = nil
	}
	for _, instance := range s.Instances {
		for _, id := range instance.Uses {
			uses[id] = nil
		}
	}
	for _, record := range records {
		approval := record.Approval
		_, original := uses[approval.ID]
		holdsRelease := !record.Released() && s.inBinding(approval.Binding)
		if !original && !holdsRelease && !related[approval.ExecutionID] &&
			!slices.ContainsFunc(approval.Instances, func(id string) bool { return related[id] }) {
			continue
		}
		protection := &UseProtection{ParentID: approval.ParentID, ExecutionID: approval.ExecutionID, Instances: approval.Instances}
		if record.Proof != nil {
			protection.HostRelease, protection.RealmExit = record.Proof.Host, executionExit(record.Proof.Realm)
		}
		uses[approval.ID] = protection
	}
	for _, id := range slices.Sorted(maps.Keys(uses)) {
		use := Use{ID: id, Protection: uses[id]}
		if observed, found := h.ObserveUse(id); found {
			use.Host = &UseActivity{Close: observed.Close, SettlementError: Detail(observed.SettlementError)}
		}
		if use.Host != nil || use.Protection != nil {
			s.Uses = append(s.Uses, use)
		}
	}
}

// An unsettled record can be the last witness after Host retirement or restart.
func (s *View) inBinding(binding framehost.BindingSnapshot) bool {
	return slices.Contains(binding.Dependencies(), framehost.ReleaseRef{InstallationID: s.Installation, Release: s.ExpectedRelease})
}

func executionExit(proof *framehost.ExitProof) *Exit {
	if proof == nil {
		return nil
	}
	return &Exit{ID: proof.ExitID, Kind: proof.Kind}
}

// Detail bounds a diagnostic error for display.
func Detail(err error) string {
	if err == nil {
		return ""
	}
	return frame.BoundedDiagnostic(fmt.Sprint(err))
}
