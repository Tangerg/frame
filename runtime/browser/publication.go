package browser

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Ready takes the one report of an execution and hands its exports to the Host,
// which alone publishes them. Repeating the accepted report changes nothing.
func (b *Bridge) Ready(ctx context.Context, token string, report ReadyReport) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	digest, err := requestDigest(report)
	if err != nil {
		return err
	}
	entry, _, live := b.liveScope(session, ExitScope{ExecutionID: report.ExecutionID})
	if !live {
		return framehost.ErrStaleBinding
	}
	b.mu.Lock()
	accepted, err := entry.reportedLocked(digest)
	b.mu.Unlock()
	if accepted || err != nil {
		return err
	}
	exports, err := b.preparedExports(entry.plan.Unit.Exports, report.Objects)
	if err != nil {
		return err
	}
	// Decoding metadata can outlast the scope that approved this execution.
	if err := entry.setup.ValidateCurrent(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if accepted, err := entry.reportedLocked(digest); accepted || err != nil {
		return err
	}
	entry.ready = digest
	entry.prepared <- exports
	return nil
}

// An accepted report stays answered after its execution stops serving.
func (e *browserExecution) reportedLocked(digest framevalue.Digest) (accepted bool, err error) {
	switch {
	case e.ready == digest:
		return true, nil
	case !e.ready.IsZero():
		return false, frame.ErrConflict
	case !e.serves():
		return false, framehost.ErrStaleBinding
	}
	return false, nil
}

const undeclaredExports = mismatch("prepared exports differ from the approved declarations")

func (b *Bridge) preparedExports(declared []frame.ExportDeclaration, objects []PreparedObject) ([]frame.ExportValue, error) {
	if len(objects) != len(declared) {
		return nil, undeclaredExports
	}
	prepared := lo.KeyBy(objects, func(object PreparedObject) string { return object.Export })
	exports := make([]frame.ExportValue, 0, len(declared))
	for _, declaration := range declared {
		object, found := prepared[declaration.Name]
		if !found {
			return nil, undeclaredExports
		}
		export, err := b.exportObject(declaration, object.ObjectID, object.MetadataJSON)
		if err != nil {
			return nil, err
		}
		exports = append(exports, export)
	}
	return exports, nil
}

func (b *Bridge) exportObject(declaration frame.ExportDeclaration, objectID, metadataJSON string) (frame.ExportValue, error) {
	export := frame.ExportValue{ExportDeclaration: declaration, Value: Object{ID: objectID}}
	if err := b.ValidateExport(export); err != nil {
		return frame.ExportValue{}, err
	}
	if (declaration.Contract.Kind == frame.PointKind) != (metadataJSON != "") {
		return frame.ExportValue{}, mismatch("point exports, and no others, carry metadata")
	}
	if metadataJSON == "" {
		return export, nil
	}
	metadata, err := b.config.Host.PrepareMetadata(declaration.Contract, []byte(metadataJSON))
	if err != nil {
		return frame.ExportValue{}, fmt.Errorf("%w: %w", mismatch("invalid point metadata"), err)
	}
	export.Metadata = metadata
	return export, nil
}

// Publish adds a member to a Point that the execution's Unit declares. The
// object names the publication, and the Host decides whether it still serves.
func (b *Bridge) Publish(ctx context.Context, token string, request PublicationRequest) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	entry, _, live := b.liveScope(session, ExitScope{ExecutionID: request.ExecutionID})
	if !live {
		return framehost.ErrStaleBinding
	}
	_, err = entry.publications.once(ctx, request.ObjectID, request, func() (framehost.Publication, error) {
		export, err := b.exportObject(request.Export, request.ObjectID, request.MetadataJSON)
		if err != nil {
			return framehost.Publication{}, err
		}
		prepared, err := b.config.Host.PreparePublication(ctx, request.ExecutionID, export)
		if err != nil {
			return framehost.Publication{}, err
		}
		return b.config.Host.Publish(ctx, prepared)
	})
	return err
}

// Withdraw ends a publication, including one whose reply is still on its way.
// An execution takes its publications with it, so an unknown name is withdrawn.
func (b *Bridge) Withdraw(ctx context.Context, token string, request Withdrawal) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	entry, _, live := b.liveScope(session, ExitScope{ExecutionID: request.ExecutionID})
	if !live {
		return nil
	}
	publication, published, err := entry.publications.created(ctx, request.ObjectID)
	if err != nil || !published {
		return err
	}
	if err := b.config.Host.Withdraw(ctx, publication.ID); err != nil && !errors.Is(err, framehost.ErrUnavailable) {
		return err
	}
	entry.publications.forget(request.ObjectID)
	return nil
}
