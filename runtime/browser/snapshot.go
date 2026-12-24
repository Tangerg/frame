package browser

import (
	"context"
	"strconv"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// Snapshot reads Points that BridgeConfig.Points allows.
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
			return framehost.Snapshot{}, tell(frame.ErrContractMismatch, "pages cannot read the point %s; BridgeConfig.Points does not contain it", point)
		}
	}
	return b.config.Host.Snapshot(ctx, realm, points...)
}

func readPoint(catalog framehost.Snapshot, point frame.ContractRef) (PointRead, []framehost.CandidateRef, error) {
	revision, err := catalog.Revision(point)
	if err != nil {
		return PointRead{}, nil, err
	}
	members, err := catalog.Candidates(point)
	return PointRead{Point: point, Revision: strconv.FormatUint(revision, 10)}, members, err
}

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
			return framehost.BindingPlan{}, tell(framehost.ErrStaleBinding, "the point %s has changed; read it again and choose again", read.Point)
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
				return framehost.BindingPlan{}, tell(frame.ErrInvalid, "%.64q is not a member of the points that the request has read", id)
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
