package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

type statusView struct {
	Installation     framehost.InstallationID       `json:"installation"`
	ExpectedRelease  value.Digest                   `json:"expectedRelease,omitzero"`
	UseConflict      *useConflictView               `json:"useConflict,omitempty"`
	RetainedConflict *framehost.RetainedDependency  `json:"retainedConflict,omitempty"`
	ImportFailure    *framehost.ImportFailure       `json:"importFailure,omitempty"`
	Instances        []instanceView                 `json:"instances,omitempty"`
	Retained         []framehost.RetainedDependency `json:"retained,omitempty"`
	Realms           []realmView                    `json:"realms,omitempty"`
	Executions       []executionView                `json:"executions,omitempty"`
	Uses             []useSettlementView            `json:"uses,omitempty"`
	Errors           []observationError             `json:"errors,omitempty"`
}

type useConflictView struct {
	ID         string                    `json:"id"`
	Dependency framehost.ReleaseRef      `json:"dependency"`
	Binding    framehost.BindingSnapshot `json:"binding"`
}

type instanceView struct {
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

type realmView struct {
	ID       framehost.RealmID `json:"id"`
	PID      int               `json:"pid"`
	Requests []realmRequest    `json:"requests,omitempty"`
	Wait     *childWaitView    `json:"wait,omitempty"`
}

type childWaitView struct {
	ObservedAt time.Time `json:"observedAt"`
	ExitCode   *int      `json:"exitCode,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type executionView struct {
	ID             string              `json:"id"`
	Generation     uint64              `json:"generation"`
	Source         framehost.UnitRef   `json:"source"`
	Realm          string              `json:"realm"`
	Profile        framehost.Profile   `json:"profile"`
	State          sqlite.AttemptState `json:"state"`
	RecordedProofs []recordedProofView `json:"recordedProofs,omitempty"`
	Exit           *executionExitView  `json:"exit,omitempty"`
}

type recordedProofView struct {
	Scope string `json:"scope"`
	ID    string `json:"id"`
}

type executionExitView struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type useSettlementView struct {
	ID          string              `json:"id"`
	ParentID    string              `json:"parentId,omitempty"`
	ExecutionID string              `json:"executionId,omitempty"`
	Instances   []string            `json:"instances"`
	HostRelease *frame.ReleaseProof `json:"hostRelease,omitempty"`
	RealmExit   *executionExitView  `json:"realmExit,omitempty"`
}

type observationSource string

const (
	retentionSource  observationSource = "retention"
	protectionSource observationSource = "protection"
)

type observationError struct {
	Source observationSource `json:"source"`
	Detail string            `json:"detail"`
}

func (d *development) status(ctx context.Context) event {
	observedAt := time.Now().UTC()
	d.mu.Lock()
	operation, current := d.operation, d.realm
	d.mu.Unlock()
	if operation == nil {
		return event{Kind: "error", Error: "no development operation"}
	}
	view := operation.snapshot()
	diagnostics := statusView{Installation: installationID, ExpectedRelease: operation.expected.Release}
	if view.Complete {
		diagnostics.observeRefusal(operation.err)
	}

	realms := make(map[framehost.RealmID]bool)
	for _, realm := range []*realmProcess{operation.original, current} {
		if realm == nil {
			continue
		}
		id := realm.credentials.Realm.HostRealm()
		if !realms[id] {
			realms[id] = true
			diagnostics.Realms = append(diagnostics.Realms, realm.observation())
		}
	}
	ids := diagnostics.observeInstances(d.host.Observations(), view.OriginalInstances, realms)
	held, err := d.host.Admission().Retained(ctx, installationID)
	diagnostics.Retained = held
	if err != nil {
		diagnostics.Errors = append(diagnostics.Errors, observationError{retentionSource, diagnosticText(err)})
	}
	protection, err := d.store.ObserveProtection(ctx)
	if err != nil {
		diagnostics.Errors = append(diagnostics.Errors, observationError{protectionSource, diagnosticText(err)})
	} else {
		diagnostics.observeProtection(protection, ids, realms)
	}
	return event{Kind: "status", Operation: &view, ObservedAt: observedAt, Diagnostics: &diagnostics}
}

func (s *statusView) observeRefusal(err error) {
	if use, found := errors.AsType[*framehost.InstallationUseConflict](err); found {
		s.UseConflict = &useConflictView{use.UseID(), use.Dependency(), use.Binding()}
	}
	if business, found := errors.AsType[*framehost.RetainedDependencyConflict](err); found {
		s.RetainedConflict = new(business.Retention())
	}
	if binding, found := errors.AsType[framehost.ImportFailure](err); found {
		s.ImportFailure = &binding
	}
}

func (s *statusView) observeInstances(observations []framehost.InstanceObservation, originals []string, realms map[framehost.RealmID]bool) map[string]bool {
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
			s.Instances = append(s.Instances, instanceView{
				ID: observed.ID, Generation: observed.Generation, Source: observed.Source, Realm: observed.Realm,
				State: observed.State, ConsumerInstances: observed.ConsumerInstances, Uses: observed.Uses,
				Close: observed.Close, Failure: diagnosticText(observed.Failure),
			})
		}
	}
	return ids
}

func (s *statusView) observeProtection(observation sqlite.ProtectionObservation, ids map[string]bool, realms map[framehost.RealmID]bool) {
	proofs := make(map[string][]recordedProofView)
	for _, proof := range observation.Proofs {
		proofs[proof.AttemptID] = append(proofs[proof.AttemptID], recordedProofView{Scope: proof.Scope, ID: proof.ProofID})
	}
	for _, record := range observation.Attempts {
		attempt := record.Attempt
		if !ids[attempt.ID] && !realms[framehost.RealmID(attempt.Realm)] {
			continue
		}
		ids[attempt.ID] = true
		s.Executions = append(s.Executions, executionView{
			ID: attempt.ID, Generation: attempt.Generation, Source: attempt.Source, Realm: attempt.Realm,
			Profile: attempt.Profile, State: record.State, RecordedProofs: proofs[attempt.ID], Exit: executionExit(record.Proof),
		})
	}
	for _, record := range observation.Uses {
		approval := record.Approval
		if !ids[approval.ExecutionID] && !slices.ContainsFunc(approval.Instances, func(id string) bool { return ids[id] }) &&
			(s.UseConflict == nil || s.UseConflict.ID != approval.ID) {
			continue
		}
		use := useSettlementView{ID: approval.ID, ParentID: approval.ParentID, ExecutionID: approval.ExecutionID, Instances: approval.Instances}
		if record.Proof != nil {
			use.HostRelease, use.RealmExit = record.Proof.Host, executionExit(record.Proof.Realm)
		}
		s.Uses = append(s.Uses, use)
	}
}

func executionExit(proof *sqlite.ExitProof) *executionExitView {
	if proof == nil {
		return nil
	}
	return &executionExitView{ID: proof.ExitID, Kind: proof.Kind}
}

func (p *realmProcess) observation() realmView {
	observed := realmView{ID: p.credentials.Realm.HostRealm(), PID: p.pid}
	p.mu.Lock()
	for id, request := range p.pending {
		observed.Requests = append(observed.Requests, realmRequest{ID: id, Method: request.method})
	}
	p.mu.Unlock()
	slices.SortFunc(observed.Requests, func(a, b realmRequest) int { return cmp.Compare(a.ID, b.ID) })
	select {
	case <-p.waited:
		observed.Wait = &childWaitView{ObservedAt: p.waitedAt, Error: diagnosticText(p.waitError)}
		if p.process != nil {
			observed.Wait.ExitCode = new(p.process.ExitCode())
		}
	default:
	}
	return observed
}

func diagnosticText(err error) string {
	if err == nil {
		return ""
	}
	return frame.BoundedDiagnostic(fmt.Sprint(err))
}
