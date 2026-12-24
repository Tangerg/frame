package browser

import (
	"context"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Ready hands the exports of an execution to the Host. An execution has one
// report, which can be repeated.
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
		return errNotRunning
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
	if err := entry.setup.ValidateCurrent(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if accepted, err := entry.reportedLocked(digest); accepted || err != nil {
		return err
	}
	entry.reportDigest = digest
	entry.prepared <- exports
	return nil
}

func (e *browserExecution) reportedLocked(digest framevalue.Digest) (accepted bool, err error) {
	switch {
	case e.reportDigest == digest:
		return true, nil
	case !e.reportDigest.IsZero():
		return false, tell(frame.ErrConflict, "the execution has already reported other exports")
	case !e.serves():
		return false, errNotRunning
	}
	return false, nil
}

var errOtherExports = tell(frame.ErrContractMismatch, "the reported exports are not the exports that the unit declares")

func (b *Bridge) preparedExports(declared []frame.ExportDeclaration, objects []PreparedObject) ([]frame.ExportValue, error) {
	if len(objects) != len(declared) {
		return nil, errOtherExports
	}
	prepared := lo.KeyBy(objects, func(object PreparedObject) string { return object.Export })
	exports := make([]frame.ExportValue, 0, len(declared))
	for _, declaration := range declared {
		object, found := prepared[declaration.Name]
		if !found {
			return nil, errOtherExports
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
		return frame.ExportValue{}, tell(frame.ErrContractMismatch, "the export %q: a member of a point needs metadata, and nothing else can have it", declaration.Name)
	}
	if metadataJSON == "" {
		return export, nil
	}
	metadata, err := b.config.Host.PrepareMetadata(declaration.Contract, []byte(metadataJSON))
	if err != nil {
		return frame.ExportValue{}, tell(frame.ErrContractMismatch, "the export %q: %v", declaration.Name, err)
	}
	export.Metadata = metadata
	return export, nil
}

func (b *Bridge) Publish(ctx context.Context, token string, request PublicationRequest) error {
	_, err := b.perform(ctx, token, request.Command, request, func(ctx context.Context, session *realmSession) (creation, error) {
		if _, _, live := b.liveScope(session, ExitScope{ExecutionID: request.ExecutionID}); !live {
			return nil, errNotRunning
		}
		export, err := b.exportObject(request.Export, request.ObjectID, request.MetadataJSON)
		if err != nil {
			return nil, err
		}
		prepared, err := b.config.Host.PreparePublication(ctx, request.ExecutionID, export)
		if err != nil {
			return nil, err
		}
		published, err := b.config.Host.Publish(ctx, prepared)
		if err != nil {
			return nil, err
		}
		return publication{host: b.config.Host, id: published.ID}, nil
	})
	return err
}

type publication struct {
	host framehost.Host
	id   string
}

func (p publication) withdraw(ctx context.Context) error {
	err := p.host.Withdraw(ctx, p.id)
	if errors.Is(err, framehost.ErrUnavailable) {
		return nil
	}
	return err
}
