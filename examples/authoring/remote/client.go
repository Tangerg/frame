package remoteauthor

import (
	"context"
	"errors"
	"fmt"
	"time"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/remote"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

type Client struct {
	host      framehost.Host
	scope     framehost.ScopeGrant
	export    frame.ExportRef
	contracts *Contracts
}

func Open(ctx context.Context, address string, credentials remote.ClientTLS, label string) (_ *Client, err error) {
	contracts, err := NewContracts()
	if err != nil {
		return nil, err
	}
	h, err := framehost.New(ctx, framehost.Config{})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_, closeErr := h.Close(context.Background())
			err = errors.Join(err, closeErr)
		}
	}()
	if err := h.Register(contracts.reports, contracts.labels); err != nil {
		return nil, err
	}
	labelService, err := contracts.attribution(label)
	if err != nil {
		return nil, err
	}
	labelSlot := frame.Export(labelExport, contracts.labels)
	attribution, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("author.remote.attribution/1")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{
			ID: attributionUnit, Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{labelSlot.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{labelSlot.Value(labelService)}, nil
		},
	}}})
	if err != nil {
		return nil, err
	}
	installed, err := h.Install(ctx, framehost.InstallationConfig{ID: frame.InstallationID(attributionUnit), Plugin: attribution, Enabled: true})
	if err != nil {
		return nil, err
	}
	provider := installed.Unit(attributionUnit).Export(labelExport, contracts.labels.Ref())
	worker, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("author.remote.inspector/1")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: inspectorUnit, Profile: remote.Profile, Imports: []frame.ImportDeclaration{{Slot: attributionSlot, Contract: contracts.labels.Ref(), Fixed: []frame.ExportRef{provider}}}, Exports: []frame.ExportDeclaration{{Name: inspectionExport, Contract: contracts.reports.Ref()}},
	}}}})
	if err != nil {
		return nil, err
	}
	target := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: frame.InstallationID(inspectorUnit), Release: worker.Revision()}, UnitID: inspectorUnit}
	const prepareTimeout = 10 * time.Second
	driver, err := remote.New(remote.Config{Targets: []remote.Target{{Unit: target, Address: address, TLS: credentials}}, MaxFrameBytes: wire.MaxFrameBytes(), PrepareTimeout: prepareTimeout})
	if err != nil {
		return nil, err
	}
	if err := h.RegisterDriver(driver); err != nil {
		return nil, err
	}
	if _, err := h.Install(ctx, framehost.InstallationConfig{ID: target.InstallationID, Plugin: worker, Enabled: true}); err != nil {
		return nil, err
	}
	scope, err := h.Admission().OpenScope(ctx, "text-inspection")
	if err != nil {
		return nil, err
	}
	return &Client{h, scope, target.Export(inspectionExport, contracts.reports.Ref()), contracts}, nil
}

const reconnectDelay = 100 * time.Millisecond

func (c *Client) Inspect(ctx context.Context, text string) (Report, error) {
	var report Report
	err := inspectWithReconnect(ctx, func() (admitted bool, err error) {
		plan, err := c.host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{c.export}})
		if err != nil {
			return false, err
		}
		err = c.host.WithUse(ctx, c.scope, plan, func(use framehost.Use) error {
			admitted = true
			return framehost.BorrowExport(ctx, use, c.export, func(ctx context.Context, service frame.Service) error {
				var queryErr error
				report, queryErr = c.contracts.inspect.Query(ctx, service, text)
				return queryErr
			})
		})
		return admitted, err
	})
	return report, err
}

func inspectWithReconnect(ctx context.Context, inspect func() (bool, error)) error {
	admitted, err := inspect()
	if admitted || !errors.Is(err, remote.ErrEndpointUnavailable) {
		return err
	}
	select {
	case <-ctx.Done():
		return frame.ContextError(ctx)
	case <-time.After(reconnectDelay):
	}
	_, err = inspect()
	return err
}

func (c *Client) Close(ctx context.Context) error {
	outcome, err := c.host.Close(ctx)
	if !outcome.Released {
		return fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return err
}
