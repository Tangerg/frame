package host

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Snapshot is a consistent read of the members of some contracts. A plan from
// Capture is refused once those members have changed.
type Snapshot struct{ *catalogSnapshot }

func (s Snapshot) Valid() bool { return s.catalogSnapshot != nil }

type catalogSnapshot struct {
	owner  *frame.LifetimeDomain
	points map[frame.ContractRef]contractMembers
	realm  RealmID
}

// Candidate is one member with its metadata. Every Candidates call decodes the
// metadata again, so a selection rule may change it.
type Candidate[M, V any] struct {
	CandidateRef
	Metadata M
}

// CandidateRef names one member of a Snapshot. Only a selection from the same
// Snapshot accepts it.
type CandidateRef struct {
	snapshot *catalogSnapshot
	member   *catalogMember
}

func (c CandidateRef) ID() string                    { return lo.FromPtr(c.member).id }
func (c CandidateRef) Source() frame.ExportRef       { return lo.FromPtr(c.member).source }
func (c CandidateRef) InstanceID() string            { return lo.FromPtr(c.member).instanceID }
func (c CandidateRef) MetadataJSON() framevalue.JSON { return lo.FromPtr(c.member).metadata }

type SelectionRef struct {
	snapshot *catalogSnapshot
	rule     *selectionRule
	members  []*catalogMember
}

type Selection[M, V any] struct{ value SelectionRef }

func (s Selection[M, V]) Ref() SelectionRef { return s.value }

// Snapshot reads what a consumer in realm can choose from. realm is empty for a
// consumer outside every realm.
func (h *hostState) Snapshot(ctx context.Context, realm RealmID, points ...frame.ContractRef) (Snapshot, error) {
	if err := frame.ContextError(ctx); err != nil {
		return Snapshot{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return Snapshot{}, errHostClosed
	}
	return h.snapshotLocked(realm, points)
}

func (h *hostState) snapshotLocked(realm RealmID, points []frame.ContractRef) (Snapshot, error) {
	result := &catalogSnapshot{owner: h.domain, points: make(map[frame.ContractRef]contractMembers, len(points)), realm: realm}
	for _, point := range points {
		if h.contracts.lookup(point) == nil {
			return Snapshot{}, fmt.Errorf("%w: point %s is not registered", frame.ErrContractMismatch, point)
		}
		if _, duplicate := result.points[point]; duplicate {
			return Snapshot{}, fmt.Errorf("%w: point %s is requested twice", frame.ErrInvalid, point)
		}
		published := h.catalog.contracts[point]
		if point.Mode == frame.NativeMode {
			published.members = lo.Filter(published.members, func(member *catalogMember, _ int) bool { return member.realm == realm })
		}
		result.points[point] = published
	}
	return Snapshot{result}, nil
}

func (s *catalogSnapshot) point(contract frame.ContractRef) (contractMembers, error) {
	if s == nil {
		return contractMembers{}, errNoSnapshot
	}
	point, found := s.points[contract]
	if !found {
		return contractMembers{}, fmt.Errorf("%w: the snapshot does not include point %s", frame.ErrContractMismatch, contract)
	}
	return point, nil
}

func (s *catalogSnapshot) Candidates(contract frame.ContractRef) ([]CandidateRef, error) {
	point, err := s.point(contract)
	if err != nil {
		return nil, err
	}
	return lo.Map(point.members, func(member *catalogMember, _ int) CandidateRef { return CandidateRef{snapshot: s, member: member} }), nil
}

func (s *catalogSnapshot) Revision(contract frame.ContractRef) (uint64, error) {
	point, err := s.point(contract)
	return point.revision, err
}

func Candidates[M, V any](snapshot Snapshot, point frame.Point[M, V]) ([]Candidate[M, V], error) {
	if point.Ref() == (frame.ContractRef{}) {
		return nil, errNoPoint
	}
	captured, err := snapshot.point(point.Ref())
	if err != nil {
		return nil, err
	}
	result := make([]Candidate[M, V], len(captured.members))
	for i, member := range captured.members {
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
		return SelectionRef{}, errNoSnapshot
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
		members:  make([]*catalogMember, len(candidates)),
	}
	chosen := make(map[*catalogMember]bool, len(candidates))
	for i, candidate := range candidates {
		if candidate.snapshot != snapshot.catalogSnapshot || candidate.member.source.Contract != contract {
			return SelectionRef{}, fmt.Errorf("%w: a candidate comes from another snapshot or point", frame.ErrContractMismatch)
		}
		if chosen[candidate.member] {
			return SelectionRef{}, fmt.Errorf("%w: export %s is selected twice", frame.ErrInvalid, candidate.member.source)
		}
		chosen[candidate.member] = true
		selection.members[i] = candidate.member
	}
	return selection, nil
}

func Select[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, candidates ...Candidate[M, V]) (Selection[M, V], error) {
	if point.Ref() == (frame.ContractRef{}) {
		return Selection[M, V]{}, errNoPoint
	}
	refs := lo.Map(candidates, func(candidate Candidate[M, V], _ int) CandidateRef { return candidate.CandidateRef })
	ref, err := SelectRefs(snapshot, point.Ref(), rule, refs...)
	return Selection[M, V]{value: ref}, err
}

func SelectOne[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, choose func([]Candidate[M, V]) (Candidate[M, V], error)) (Selection[M, V], error) {
	if choose == nil {
		return Selection[M, V]{}, errNoCallback
	}
	return SelectMany(snapshot, point, rule, func(candidates []Candidate[M, V]) ([]Candidate[M, V], error) {
		chosen, err := choose(candidates)
		return []Candidate[M, V]{chosen}, err
	})
}

func SelectMany[M, V any](snapshot Snapshot, point frame.Point[M, V], rule string, choose func([]Candidate[M, V]) ([]Candidate[M, V], error)) (Selection[M, V], error) {
	if choose == nil {
		return Selection[M, V]{}, errNoCallback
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
