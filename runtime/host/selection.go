package host

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Snapshot is a consistent read of the catalog for selected contracts. Its
// members are projections; Capture rechecks each against the live catalog.
// Copies retain the original read and candidate provenance.
type Snapshot struct{ *catalogSnapshot }

// Valid reports whether the handle names a catalog read; the zero Snapshot does not.
func (s Snapshot) Valid() bool { return s.catalogSnapshot != nil }

type catalogSnapshot struct {
	owner  *frame.LifetimeDomain
	points map[frame.ContractRef]pointSnapshot
	realm  RealmID
}

type pointSnapshot struct {
	revision uint64
	members  []snapshotMember
}

type snapshotMember struct {
	boundMember
	metadata framevalue.JSON
	// Candidates retain frozen routing data without retaining the execution.
	units []UnitBinding
}

type boundMember struct {
	id                  string
	source              frame.ExportRef
	instanceID          string
	reconstructionError error
}

// Candidate is one snapshot member with its metadata decoded for this read, so
// a selection rule reads metadata as data. Every Candidates call decodes
// afresh: a rule may reorder or change these values without affecting another
// read of the same publication.
type Candidate[M, V any] struct {
	CandidateRef
	Metadata M
}

// CandidateRef names one member of the original snapshot read; selection
// accepts it only together with that same read.
type CandidateRef struct {
	snapshot *catalogSnapshot
	member   *snapshotMember
}

func (c CandidateRef) ID() string                    { return lo.FromPtr(c.member).id }
func (c CandidateRef) Source() frame.ExportRef       { return lo.FromPtr(c.member).source }
func (c CandidateRef) InstanceID() string            { return lo.FromPtr(c.member).instanceID }
func (c CandidateRef) MetadataJSON() framevalue.JSON { return lo.FromPtr(c.member).metadata }

type SelectionRef struct {
	snapshot *catalogSnapshot
	rule     *selectionRule
	members  []*snapshotMember
}

type Selection[M, V any] struct{ value SelectionRef }

func (s Selection[M, V]) Ref() SelectionRef { return s.value }

func (h *hostState) Snapshot(ctx context.Context, points ...frame.ContractRef) (Snapshot, error) {
	return h.SnapshotIn(ctx, "", points...)
}

func (h *hostState) SnapshotIn(ctx context.Context, realm RealmID, points ...frame.ContractRef) (Snapshot, error) {
	if err := frame.ContextError(ctx); err != nil {
		return Snapshot{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return Snapshot{}, frame.ErrClosed
	}
	return h.snapshotLocked(realm, points)
}

// snapshotLocked reads native members only from the requested realm; a
// portable member can be called from any realm.
func (h *hostState) snapshotLocked(realm RealmID, points []frame.ContractRef) (Snapshot, error) {
	result := &catalogSnapshot{owner: h.domain, points: make(map[frame.ContractRef]pointSnapshot, len(points)), realm: realm}
	for _, point := range points {
		if h.contracts.lookup(point) == nil {
			return Snapshot{}, frame.ErrContractMismatch
		}
		if _, duplicate := result.points[point]; duplicate {
			return Snapshot{}, fmt.Errorf("%w: duplicate snapshot contract", frame.ErrInvalid)
		}
		published := h.catalog.members(point)
		members := make([]snapshotMember, 0, len(published))
		for _, value := range published {
			if point.Mode == frame.NativeMode && value.instance.realm != realm {
				continue
			}
			members = append(members, value.snapshotIn(realm))
		}
		result.points[point] = pointSnapshot{revision: h.catalog.revision(point), members: members}
	}
	return Snapshot{result}, nil
}

func (s *catalogSnapshot) point(contract frame.ContractRef) (pointSnapshot, error) {
	if s == nil {
		return pointSnapshot{}, frame.ErrInvalid
	}
	point, found := s.points[contract]
	if !found {
		return pointSnapshot{}, frame.ErrContractMismatch
	}
	return point, nil
}

func (s *catalogSnapshot) Candidates(contract frame.ContractRef) ([]CandidateRef, error) {
	point, err := s.point(contract)
	if err != nil {
		return nil, err
	}
	refs := make([]CandidateRef, len(point.members))
	for i := range point.members {
		refs[i] = CandidateRef{snapshot: s, member: &point.members[i]}
	}
	return refs, nil
}

func (s *catalogSnapshot) Revision(contract frame.ContractRef) (uint64, error) {
	point, err := s.point(contract)
	return point.revision, err
}

func Candidates[M, V any](snapshot Snapshot, point frame.Point[M, V]) ([]Candidate[M, V], error) {
	if point.Ref() == (frame.ContractRef{}) {
		return nil, frame.ErrInvalid
	}
	captured, err := snapshot.point(point.Ref())
	if err != nil {
		return nil, err
	}
	result := make([]Candidate[M, V], len(captured.members))
	for i := range captured.members {
		member := &captured.members[i]
		metadata, err := readMetadata[M](member.metadata)
		if err != nil {
			return nil, err
		}
		result[i] = Candidate[M, V]{CandidateRef: CandidateRef{snapshot: snapshot.catalogSnapshot, member: member}, Metadata: metadata}
	}
	return result, nil
}

func SelectRefs(snapshot Snapshot, contract frame.ContractRef, rule string, candidates ...CandidateRef) (SelectionRef, error) {
	if !snapshot.Valid() {
		return SelectionRef{}, frame.ErrInvalid
	}
	if err := frame.ValidateName("selection rule", rule); err != nil {
		return SelectionRef{}, err
	}
	if _, err := snapshot.point(contract); err != nil {
		return SelectionRef{}, err
	}
	selection := SelectionRef{
		snapshot: snapshot.catalogSnapshot,
		rule:     &selectionRule{Contract: contract, Rule: rule, Count: len(candidates)},
		members:  make([]*snapshotMember, len(candidates)),
	}
	chosen := make(map[*snapshotMember]bool, len(candidates))
	for i, candidate := range candidates {
		if candidate.snapshot != snapshot.catalogSnapshot || candidate.member.source.Contract != contract {
			return SelectionRef{}, frame.ErrContractMismatch
		}
		if chosen[candidate.member] {
			return SelectionRef{}, frame.ErrInvalid
		}
		chosen[candidate.member] = true
		selection.members[i] = candidate.member
	}
	return selection, nil
}

func Select[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, candidates ...Candidate[M, V]) (Selection[M, V], error) {
	if point.Ref() == (frame.ContractRef{}) {
		return Selection[M, V]{}, frame.ErrInvalid
	}
	refs := lo.Map(candidates, func(candidate Candidate[M, V], _ int) CandidateRef { return candidate.CandidateRef })
	ref, err := SelectRefs(snapshot, point.Ref(), rule, refs...)
	return Selection[M, V]{value: ref}, err
}

func SelectOne[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, choose func([]Candidate[M, V]) (Candidate[M, V], error)) (Selection[M, V], error) {
	if choose == nil {
		return Selection[M, V]{}, frame.ErrInvalid
	}
	return SelectMany(snapshot, point, rule, func(candidates []Candidate[M, V]) ([]Candidate[M, V], error) {
		chosen, err := choose(candidates)
		return []Candidate[M, V]{chosen}, err
	})
}

func SelectMany[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, choose func([]Candidate[M, V]) ([]Candidate[M, V], error)) (Selection[M, V], error) {
	if choose == nil {
		return Selection[M, V]{}, frame.ErrInvalid
	}
	candidates, err := Candidates(snapshot, point)
	if err != nil {
		return Selection[M, V]{}, err
	}
	chosen, err := choose(candidates)
	if err != nil {
		return Selection[M, V]{}, err
	}
	return Select(snapshot, point, rule, chosen...)
}
