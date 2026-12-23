package browser

import (
	"math"
	"strconv"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	defaultMaxRealms       = 64
	defaultMaxPending      = 4096
	defaultMaxMessageBytes = 4 << 20
)

func encodedSize(value any) (int64, error) {
	encoded, err := marshalControl(value)
	return int64(len(encoded)), err
}

// requestSize is the encoded size of input sent as this control method.
func (method methodName) requestSize(input any) (int64, error) {
	encoded, err := marshalControl(input)
	if err != nil {
		return 0, err
	}
	return encodedSize(HTTPEnvelope{Method: string(method), Input: encoded})
}

func (b *Bridge) checkRequest(method methodName, input any) error {
	size, err := method.requestSize(input)
	if err != nil {
		return err
	}
	if size > b.config.MaxMessageBytes {
		return frame.ErrCapacity
	}
	return nil
}

func (b *Bridge) checkResponse(output any) error {
	size, err := encodedSize(output)
	if err != nil {
		return err
	}
	if size > b.config.MaxMessageBytes {
		return frame.ErrCapacity
	}
	return nil
}

func (b *Bridge) checkPlanCapacity(plan LocalPlan) error {
	if err := b.checkRequest(admitPlanMethod, plan); err != nil {
		return err
	}
	ready := ReadyReport{OperationID: plan.ApprovalToken, Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Objects: []PreparedObject{}}
	for _, export := range plan.Unit.Exports {
		object := ObjectRef{ObjectID: plan.ApprovalToken, Export: LocalExport{InstanceID: plan.Execution.ID, ExportDeclaration: export}}
		prepared := PreparedObject{Object: object}
		if export.Contract.Kind == frame.PointKind {
			prepared.MetadataJSON = framevalue.Null
		}
		ready.Objects = append(ready.Objects, prepared)
	}
	if err := b.checkRequest(readyMethod, ready); err != nil {
		return err
	}
	// A publication under the longest operation name needs the largest proof of
	// any scope this execution can own, so every exit it owes stays sendable.
	identity := maximumEncodedName()
	return b.checkRequest(proveMethod, CloseProof{CloseID: identity, Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, ScopeKind: PublicationScope, PublicationOperationID: identity})
}

func (b *Bridge) checkPublicationCapacity(request PublicationRequest) error {
	identity := maximumEncodedName()
	projection := PublicationResult{Decision: Accepted, Publication: &Publication{ID: identity, OperationID: request.OperationID, Revision: strconv.FormatUint(math.MaxUint64, 10), Object: request.Object}}
	return b.checkResponse(projection)
}

// A complete pending projection must remain transportable even when every
// admitted execution changes from a plan to a fence before the next poll.
// Reservations also cover the complete reconnect request and its response.
func (b *Bridge) reserveProjectionLocked(session *realmSession, plan LocalPlan) (int64, error) {
	if session.sealed || b.sessions.get(session.realm) != session {
		return 0, framehost.ErrFenced
	}
	base := Poll{Authority: b.authority, Realm: session.realm, Revision: strconv.FormatUint(math.MaxUint64, 10), Plans: []LocalPlan{}, Fences: []ScopeRef{}}
	pollBytes, err := encodedSize(base)
	if err != nil {
		return 0, err
	}
	reconnectBytes, err := reconnectMethod.requestSize(ReconnectRequest{Authority: b.authority, Realm: session.realm, Executions: []Execution{}})
	if err != nil {
		return 0, err
	}
	responseBytes, err := encodedSize(ReconnectResult{Authority: b.authority, Realm: session.realm, Mode: Revalidated, Executions: []RevalidatedExecution{}})
	if err != nil {
		return 0, err
	}
	headerBytes := max(pollBytes, reconnectBytes, responseBytes)
	var memberBytes int64
	for _, member := range []any{plan, plan.ScopeRef, plan.Execution, RevalidatedExecution{Execution: plan.Execution, ScopeRef: plan.ScopeRef}} {
		size, err := encodedSize(member)
		if err != nil {
			return 0, err
		}
		memberBytes = max(memberBytes, size)
	}
	memberBytes += int64(len(","))
	available := b.config.MaxMessageBytes - headerBytes - session.projectionBytes
	if memberBytes > available {
		return 0, frame.ErrCapacity
	}
	session.projectionBytes += memberBytes
	return memberBytes, nil
}

func (b *Bridge) removeExecutionLocked(entry *browserExecution) {
	session := entry.session
	if session.executions[entry.attempt.ID] != entry {
		return
	}
	delete(session.executions, entry.attempt.ID)
	b.releaseExecutionSlotLocked(session, entry.projectionBytes)
}

func (b *Bridge) releaseExecutionSlotLocked(session *realmSession, projectionBytes int64) {
	b.executionSlots--
	session.projectionBytes -= projectionBytes
	b.reapRealmLocked(session)
}

func maximumEncodedName() string {
	// Each permitted identity byte can occupy at most one JSON Unicode escape.
	return strings.Repeat("<", frame.MaxNameBytes)
}
