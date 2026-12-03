package browser

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/sqlite"
	framevalue "github.com/Tangerg/frame/value"
)

// emptyConfiguration is the public configuration of a unit whose installation
// projects nothing to the browser.
const emptyConfiguration = `{}`

const executionResourcePrefix = "browser execution "

// readyProblem tells the Runtime why its report was refused. It names a
// protocol condition and never carries application diagnostics.
type readyProblem string

func (p readyProblem) Error() string { return string(p) }

const (
	problemWrongAuthority       readyProblem = "wrong execution authority"
	problemExecutionUnavailable readyProblem = "execution unavailable"
	problemInvalidObjectSource  readyProblem = "invalid object source"
	problemDuplicateExport      readyProblem = "duplicate export name"
	problemDuplicateObject      readyProblem = "duplicate prepared object"
	problemInexactPoint         readyProblem = "metadata does not identify an exact prepared point"
	problemDuplicateMetadata    readyProblem = "duplicate prepared metadata"
	problemUndeclaredExports    readyProblem = "actual exports differ from approved declarations"
	problemInvalidPointMetadata readyProblem = "invalid point metadata"
	problemUndeclaredMember     readyProblem = "undeclared prepared contribution"
	problemMissingMetadata      readyProblem = "missing prepared metadata"
	problemInvalidMemberData    readyProblem = "invalid prepared metadata"
	problemExecutionReleased    readyProblem = "execution already released"
)

func rejectedDecision(problem string) DecisionResult {
	return DecisionResult{Decision: Rejected, Problem: problem}
}

func (p readyProblem) decision() DecisionResult { return rejectedDecision(string(p)) }

func (b *Bridge) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if !b.config.Host.OwnsSetup(setup) {
		return nil, framehost.ErrFenced
	}
	session, err := b.reservePreparation(setup)
	if err != nil {
		return nil, err
	}
	reserved := true
	defer func() {
		if reserved {
			b.mu.Lock()
			b.executions.cancel()
			b.mu.Unlock()
		}
	}()
	plan, err := b.localPlan(ctx, session.realm, setup)
	if err != nil {
		return nil, err
	}
	if err := b.checkPlanCapacity(plan); err != nil {
		return nil, err
	}
	b.mu.Lock()
	projectionBytes, err := b.reserveProjectionLocked(session, plan)
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	projectionHeld := true
	defer func() {
		if projectionHeld {
			b.mu.Lock()
			session.projectionBytes -= projectionBytes
			b.reapRealmLocked(session.realm)
			b.mu.Unlock()
		}
	}()
	attempt := sqlite.NewAttempt(setup, string(session.realm.HostRealm()))
	entry := &browserExecution{plan: plan, attempt: attempt, setup: setup, prepared: make(chan []framehost.ExportValue, 1), approvalDone: make(chan struct{}), projectionBytes: projectionBytes}
	resource, err := setup.Own(frame.Resource{Name: executionResourcePrefix + attempt.ID, Cancel: func(error) { b.fence(entry) }, Close: func(wait context.Context) (frame.ReleaseState, error) {
		return b.closeExecution(wait, entry)
	}})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	entry.reserveExit(resource)
	reserved = false
	b.executions.commit(plan.Execution.ID, entry)
	projectionHeld = false
	b.mu.Unlock()
	// The original entry owns non-delivery before storage can commit. This
	// barrier also opens on panic, so retirement cannot lose its owner.
	approvalErr := func() error {
		defer close(entry.approvalDone)
		state, err := b.config.Store.RecordAttempt(ctx, attempt)
		b.mu.Lock()
		entry.recordApproval(state)
		session.wakePollers()
		if err != nil || state != framehost.Committed || session.sealed || ctx.Err() != nil {
			b.fenceLocked(entry)
		}
		b.mu.Unlock()
		return err
	}()
	b.mu.Lock()
	revoked := entry.isFenced()
	b.mu.Unlock()
	if revoked {
		_, err := b.closeExecution(context.WithoutCancel(ctx), entry)
		if approvalErr != nil {
			return nil, errors.Join(approvalErr, err)
		}
		return nil, errors.Join(framehost.ErrFenced, err)
	}
	select {
	case exports := <-entry.prepared:
		return exports, nil
	case <-ctx.Done():
		b.fence(entry)
		return nil, frame.ContextError(ctx)
	}
}

// reservePreparation counts a Setup against MaxPending before any I/O.
func (b *Bridge) reservePreparation(setup framehost.Setup) (*realmSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions.get(setup.Realm())
	if session == nil || session.sealed {
		return nil, framehost.ErrFenced
	}
	return session, b.executions.reserve()
}

func (b *Bridge) localPlan(ctx context.Context, realm Realm, setup framehost.Setup) (LocalPlan, error) {
	unit, err := b.plannedUnit(ctx, setup)
	if err != nil {
		return LocalPlan{}, err
	}
	grant := setup.ScopeGrant()
	return LocalPlan{
		Protocol:      Protocol,
		ApprovalToken: rand.Text(),
		Authority:     b.authority,
		Realm:         realm,
		Execution:     Execution{ID: setup.InstanceID(), Generation: strconv.FormatUint(setup.Generation(), 10)},
		ScopeRef:      ScopeRef{ScopeID: string(grant.WireID()), ScopeGeneration: strconv.FormatUint(grant.Generation(), 10)},
		Units:         []PlannedUnit{unit},
	}, nil
}

func (b *Bridge) plannedUnit(ctx context.Context, setup framehost.Setup) (PlannedUnit, error) {
	module, err := b.config.Source.Module(ctx, setup.Binding())
	if err != nil {
		return PlannedUnit{}, err
	}
	if module.Path == "" || module.Digest.Validate() != nil {
		return PlannedUnit{}, frame.ErrInvalid
	}
	configuration, err := b.publicConfiguration(ctx, setup)
	if err != nil {
		return PlannedUnit{}, err
	}
	binding := setup.Binding()
	unit := PlannedUnit{
		Instance:          Instance{ID: setup.InstanceID(), Generation: strconv.FormatUint(setup.Generation(), 10), Source: binding.Source, Configuration: binding.Configuration},
		ConfigurationJSON: configuration,
		Profile:           framehost.BrowserJS,
		Module:            module,
		Imports:           []Import{},
		Exports:           setup.Unit().Exports,
	}
	for _, bound := range binding.Imports {
		imported, err := b.plannedImport(ctx, setup, bound.ImportDeclaration)
		if err != nil {
			return PlannedUnit{}, err
		}
		unit.Imports = append(unit.Imports, imported)
	}
	return unit, nil
}

func (b *Bridge) publicConfiguration(ctx context.Context, setup framehost.Setup) (string, error) {
	if b.config.PublicConfiguration == nil {
		return emptyConfiguration, nil
	}
	configuration, err := b.config.PublicConfiguration(ctx, setup)
	if err != nil {
		return "", err
	}
	if len(configuration) == 0 {
		return emptyConfiguration, nil
	}
	if _, err := framevalue.ParseJSON(configuration); err != nil {
		return "", err
	}
	return string(configuration), nil
}

// plannedImport projects one approved import: an object of this Realm, a
// Portable transport bound by RemoteSource, or an accepted absence.
func (b *Bridge) plannedImport(ctx context.Context, setup framehost.Setup, declaration framehost.ImportDeclaration) (Import, error) {
	values, err := setup.Imports(declaration.Slot)
	if err != nil {
		return Import{}, err
	}
	imported := Import{Slot: declaration.Slot, Contract: declaration.Contract, Kind: AbsentImportKind}
	switch len(values) {
	case 0:
		return imported, nil
	case 1:
	default:
		return Import{}, fmt.Errorf("%w: browser import slot requires one exact value", frame.ErrContractMismatch)
	}
	if object, ok := values[0].Value.(Object); ok {
		local := object.Reference.Export
		imported.Kind, imported.Local = LocalImportKind, &local
		return imported, nil
	}
	if declaration.Contract.Mode != framehost.PortableMode || b.config.Remote == nil {
		return Import{}, frame.ErrContractMismatch
	}
	remote, err := b.config.Remote.Import(ctx, setup, values[0])
	if err != nil {
		return Import{}, err
	}
	if remote.Source != values[0].Source || remote.Token == "" {
		return Import{}, frame.ErrContractMismatch
	}
	imported.Kind, imported.Remote = RemoteImportKind, &remote
	return imported, nil
}

func (b *Bridge) releaseUnadmitted(ctx context.Context, entry *browserExecution) error {
	attempt := entry.attempt
	switch entry.approvalCommit {
	case framehost.NotCommitted:
		return nil
	case framehost.CommitIndeterminate:
		return b.config.Store.SettleAttempt(ctx, attempt, unadmittedExitProof(attempt))
	}
	return b.config.Store.ReleaseAttempt(ctx, attempt.ID, unadmittedExitProof(attempt))
}

// closeExecution settles an execution the Runtime never admitted. An admitted
// execution stays unconfirmed until the Runtime proves its exit.
func (b *Bridge) closeExecution(ctx context.Context, entry *browserExecution) (frame.ReleaseState, error) {
	b.fence(entry)
	select {
	case <-entry.approvalDone:
	case <-ctx.Done():
		select {
		case <-entry.approvalDone:
		default:
			return frame.ResourceUnconfirmed, frame.ContextError(ctx)
		}
	}
	b.mu.Lock()
	admitted, owned := entry.runtimeOwnsExit(), entry.resource
	registered := b.executions.get(entry.attempt.ID) == entry
	b.mu.Unlock()
	switch {
	case !registered && !owned.Valid():
		return frame.ResourceUnconfirmed, nil
	case !registered:
		return frame.ResourceReleased, nil
	case admitted:
		return frame.ResourceUnconfirmed, nil
	}
	if err := b.releaseUnadmitted(ctx, entry); err != nil {
		return frame.ResourceUnconfirmed, err
	}
	if err := owned.ConfirmReleased(nil); err != nil {
		return frame.ResourceUnconfirmed, err
	}
	b.mu.Lock()
	b.removeExecutionLocked(entry)
	b.reapRealmLocked(entry.plan.Realm)
	b.mu.Unlock()
	return frame.ResourceReleased, nil
}

func (b *Bridge) fence(entry *browserExecution) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fenceLocked(entry)
}

func (b *Bridge) fenceLocked(entry *browserExecution) {
	if entry.isFenced() {
		return
	}
	entry.fence()
	if session := b.sessions.get(entry.plan.Realm.HostRealm()); session != nil {
		session.wakePollers()
	}
}

// pollWaitLimit is how long a waiting Poll may hold its HTTP request before it
// returns an empty projection.
const pollWaitLimit = 15 * time.Second

// Poll reads a complete pending projection. A waiting reader holds no bridge
// lock while idle. Returning an empty snapshot periodically bounds an HTTP
// observation even if no plan or fence is published.
func (b *Bridge) Poll(ctx context.Context, token string, request PollRequest) (Poll, error) {
	session, err := b.anySession(token)
	if err != nil {
		return Poll{}, err
	}
	var timeout <-chan time.Time
	if request.Wait {
		timer := time.NewTimer(pollWaitLimit)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		if err := frame.ContextError(ctx); err != nil {
			return Poll{}, err
		}
		b.mu.Lock()
		result := b.pendingLocked(session)
		if !request.Wait || session.sealed || len(result.Plans) != 0 || len(result.Fences) != 0 {
			b.mu.Unlock()
			if err := b.checkResponse(result); err != nil {
				return Poll{}, err
			}
			return result, nil
		}
		if session.changes == nil {
			session.changes = make(chan struct{})
		}
		changes := session.changes
		b.mu.Unlock()
		select {
		case <-changes:
		case <-timeout:
			request.Wait = false
		case <-ctx.Done():
			return Poll{}, frame.ContextError(ctx)
		}
	}
}

func (b *Bridge) pendingLocked(session *realmSession) Poll {
	result := Poll{Authority: b.authority, Realm: session.realm, Plans: []LocalPlan{}, Fences: []ScopeRef{}}
	fences := make(map[ScopeRef]bool)
	for _, entry := range b.executions.all() {
		if entry.plan.Realm == session.realm && entry.isFenced() && entry.runtimeOwnsExit() {
			fences[entry.plan.ScopeRef] = true
		}
	}
	for _, entry := range b.executions.all() {
		if fences[entry.plan.ScopeRef] || session.sealed {
			continue
		}
		if entry.plan.Realm == session.realm && !entry.isFenced() && entry.approved() && !entry.hasReady() {
			result.Plans = append(result.Plans, copyWire(entry.plan))
		}
	}
	for fence := range fences {
		result.Fences = append(result.Fences, fence)
	}
	slices.SortFunc(result.Plans, func(a, b LocalPlan) int { return cmp.Compare(a.Execution.ID, b.Execution.ID) })
	slices.SortFunc(result.Fences, func(a, b ScopeRef) int {
		return cmp.Or(cmp.Compare(a.ScopeID, b.ScopeID), cmp.Compare(a.ScopeGeneration, b.ScopeGeneration))
	})
	return result
}

func (b *Bridge) validateCurrentPlan(ctx context.Context, token string, plan LocalPlan) error {
	session, err := b.liveSession(token)
	if err != nil {
		return err
	}
	b.mu.Lock()
	entry := b.executions.get(plan.Execution.ID)
	valid := entry.serves(session.realm, plan.Execution) && sameWire(entry.plan, plan)
	b.mu.Unlock()
	if !valid {
		return framehost.ErrStaleBinding
	}
	return entry.setup.ValidateCurrent(ctx)
}

// Ready observes a prepared execution. Only the Core Host publishes its
// exports, and a retry of the accepted report observes that same acceptance.
func (b *Bridge) Ready(ctx context.Context, token string, report ReadyReport) (DecisionResult, error) {
	if err := b.checkRequest(readyMethod, report); err != nil {
		return DecisionResult{}, err
	}
	session, err := b.anySession(token)
	if err != nil {
		return DecisionResult{}, err
	}
	if report.Authority != b.authority || report.Realm != session.realm || report.OperationID == "" {
		return problemWrongAuthority.decision(), nil
	}
	digest, err := requestDigest(report)
	if err != nil {
		return DecisionResult{}, err
	}
	b.mu.Lock()
	entry := b.executions.get(report.Execution.ID)
	if result, replay, err := entry.replayReady(report.OperationID, digest); replay {
		b.mu.Unlock()
		return result, err
	}
	if session.sealed || !entry.runtimeOwnsExit() || !entry.serves(session.realm, report.Execution) {
		b.mu.Unlock()
		return problemExecutionUnavailable.decision(), nil
	}
	b.mu.Unlock()
	if err := b.validateCurrentPlan(ctx, token, entry.plan); err != nil {
		return DecisionResult{}, err
	}
	exports, err := b.readyExports(entry.unit(), report)
	if problem, rejected := errors.AsType[readyProblem](err); rejected {
		return problem.decision(), nil
	}
	if err != nil {
		return DecisionResult{}, err
	}
	if err := b.validateCurrentPlan(ctx, token, entry.plan); err != nil {
		return DecisionResult{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if result, replay, err := entry.replayReady(report.OperationID, digest); replay {
		return result, err
	}
	if session.sealed {
		return problemExecutionReleased.decision(), nil
	}
	result, accepted, err := entry.acceptReady(report.OperationID, digest)
	if accepted {
		entry.prepared <- exports
	}
	return result, err
}

// readyExports admits the reported objects against the approved unit: every
// declared export exactly once, plus dynamic members of declared Points, each
// with metadata that names its exact prepared object.
func (b *Bridge) readyExports(unit PlannedUnit, report ReadyReport) ([]framehost.ExportValue, error) {
	objects, err := unit.readyObjects(report.Objects)
	if err != nil {
		return nil, err
	}
	metadata, err := objects.metadata(report.Contributions)
	if err != nil {
		return nil, err
	}
	exports := make([]framehost.ExportValue, 0, len(report.Objects))
	for _, declaration := range unit.Exports {
		reference, exists := objects.byExport[declaration.Name]
		if !exists || reference.Export.Contract != declaration.Contract {
			return nil, problemUndeclaredExports
		}
		var value any
		if declaration.Contract.Kind == framehost.PointKind {
			encoded, exists := metadata[reference.ObjectID]
			if !exists {
				encoded = framevalue.Null
			}
			prepared, err := b.config.Host.PrepareMetadata(declaration.Contract, []byte(encoded))
			if err != nil {
				return nil, problemInvalidPointMetadata
			}
			value = prepared
		}
		exports = append(exports, framehost.ExportValue{Name: declaration.Name, Contract: declaration.Contract, Metadata: value, Value: Object{Reference: reference}})
		delete(objects.byExport, declaration.Name)
	}
	// Dynamic setup contributions require a declared Point and are returned in
	// the same prepared batch. They acquire visibility only in the Core owner.
	for _, reference := range objects.byExport {
		if reference.Export.Contract.Kind != framehost.PointKind || !unit.declaresContract(reference.Export.Contract) {
			return nil, problemUndeclaredMember
		}
		encoded, exists := metadata[reference.ObjectID]
		if !exists {
			return nil, problemMissingMetadata
		}
		prepared, err := b.config.Host.PrepareMetadata(reference.Export.Contract, []byte(encoded))
		if err != nil {
			return nil, problemInvalidMemberData
		}
		exports = append(exports, framehost.ExportValue{Name: reference.Export.Name, Contract: reference.Export.Contract, Metadata: prepared, Value: Object{Reference: reference}})
	}
	return exports, nil
}

func (unit PlannedUnit) declaresContract(contract framehost.ContractRef) bool {
	return slices.ContainsFunc(unit.Exports, func(declaration framehost.ExportDeclaration) bool { return declaration.Contract == contract })
}

type readyObjectIndex struct {
	byExport map[string]ObjectRef
	byID     map[string]ObjectRef
}

func (unit PlannedUnit) readyObjects(references []ObjectRef) (readyObjectIndex, error) {
	index := readyObjectIndex{byExport: make(map[string]ObjectRef, len(references)), byID: make(map[string]ObjectRef, len(references))}
	for _, reference := range references {
		if !reference.validIn(unit.Instance.ID) {
			return readyObjectIndex{}, problemInvalidObjectSource
		}
		if _, exists := index.byExport[reference.Export.Name]; exists {
			return readyObjectIndex{}, problemDuplicateExport
		}
		if _, exists := index.byID[reference.ObjectID]; exists {
			return readyObjectIndex{}, problemDuplicateObject
		}
		index.byExport[reference.Export.Name] = reference
		index.byID[reference.ObjectID] = reference
	}
	return index, nil
}

func (objects readyObjectIndex) metadata(contributions []PreparedContribution) (map[string]string, error) {
	metadata := make(map[string]string, len(contributions))
	for _, contribution := range contributions {
		reference, exists := objects.byID[contribution.Object.ObjectID]
		if !exists || reference != contribution.Object || reference.Export.Contract.Kind != framehost.PointKind {
			return nil, problemInexactPoint
		}
		if _, exists := metadata[reference.ObjectID]; exists {
			return nil, problemDuplicateMetadata
		}
		metadata[reference.ObjectID] = contribution.MetadataJSON
	}
	return metadata, nil
}
