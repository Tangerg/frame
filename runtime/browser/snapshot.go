package browser

import (
	"context"
	"strconv"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// Snapshot reads the configured Points a Realm may choose from.
func (b *Bridge) Snapshot(ctx context.Context, token string, points []frame.ContractRef) (Snapshot, error) {
	session, err := b.liveSession(token)
	if err != nil {
		return Snapshot{}, err
	}
	catalog, err := b.readCatalog(ctx, session.realm, points)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{Reads: []PointRead{}, Candidates: []Candidate{}}
	for _, point := range points {
		read, members, err := readPoint(catalog, point)
		if err != nil {
			return Snapshot{}, err
		}
		snapshot.Reads = append(snapshot.Reads, read)
		for _, member := range members {
			snapshot.Candidates = append(snapshot.Candidates, Candidate{PublicationID: member.ID(), Source: member.Source(), MetadataJSON: member.MetadataJSON().String()})
		}
	}
	return snapshot, b.checkResponse(snapshot)
}

func (b *Bridge) readCatalog(ctx context.Context, realm framehost.RealmID, points []frame.ContractRef) (framehost.Snapshot, error) {
	for _, point := range points {
		if !lo.HasKey(b.points, point) {
			return framehost.Snapshot{}, frame.ErrContractMismatch
		}
	}
	return b.config.Host.SnapshotIn(ctx, realm, points...)
}

func readPoint(catalog framehost.Snapshot, point frame.ContractRef) (PointRead, []framehost.CandidateRef, error) {
	revision, err := catalog.Revision(point)
	if err != nil {
		return PointRead{}, nil, err
	}
	members, err := catalog.Candidates(point)
	return PointRead{Point: point, Revision: strconv.FormatUint(revision, 10)}, members, err
}

// capture freezes the choice a Realm made from its reads. A Point that has moved
// refuses the whole choice, because its rules never saw the current members.
func (b *Bridge) capture(ctx context.Context, realm framehost.RealmID, request AcquireRequest) (framehost.BindingPlan, error) {
	points := lo.Map(request.Reads, func(read PointRead, _ int) frame.ContractRef { return read.Point })
	catalog, err := b.readCatalog(ctx, realm, points)
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	published := make(map[string]framehost.CandidateRef)
	for _, read := range request.Reads {
		current, members, err := readPoint(catalog, read.Point)
		if err != nil {
			return framehost.BindingPlan{}, err
		}
		if current != read {
			return framehost.BindingPlan{}, framehost.ErrStaleBinding
		}
		for _, member := range members {
			published[member.ID()] = member
		}
	}
	selections := make([]framehost.SelectionRef, 0, len(request.Selections))
	for _, choice := range request.Selections {
		chosen := make([]framehost.CandidateRef, 0, len(choice.PublicationIDs))
		for _, id := range choice.PublicationIDs {
			member, found := published[id]
			if !found {
				return framehost.BindingPlan{}, framehost.ErrStaleBinding
			}
			chosen = append(chosen, member)
		}
		selection, err := framehost.SelectRefs(catalog, choice.Point, choice.Rule, chosen...)
		if err != nil {
			return framehost.BindingPlan{}, err
		}
		selections = append(selections, selection)
	}
	return framehost.Capture(catalog, selections...)
}
