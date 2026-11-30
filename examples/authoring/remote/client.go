package remoteauthor

import (
	"context"
	"errors"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/remote"
	"github.com/Tangerg/frame/value"
)

type Client struct {
	host      framehost.Host
	scope     framehost.ScopeGrant
	export    framehost.ExportRef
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
	attribution, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("author.remote.attribution/1")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: attributionUnit, Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: labelExport, Contract: contracts.labels.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Provide(labelExport, contracts.labels, labelService)}, nil
		},
	}}})
	if err != nil {
		return nil, err
	}
	installed, err := h.Install(ctx, framehost.InstallationConfig{ID: framehost.InstallationID(attributionUnit), Plugin: attribution, Enabled: true})
	if err != nil {
		return nil, err
	}
	provider := installed.Unit(attributionUnit).Export(labelExport, contracts.labels.Ref())
	worker, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("author.remote.inspector/1")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: inspectorUnit, Profile: remote.Profile, Imports: []framehost.ImportDeclaration{{Slot: attributionSlot, Contract: contracts.labels.Ref()}}, Exports: []framehost.ExportDeclaration{{Name: inspectionExport, Contract: contracts.reports.Ref()}}, Fixed: []framehost.SlotProviders{{Slot: attributionSlot, Providers: []framehost.ExportRef{provider}}},
	}}}})
	if err != nil {
		return nil, err
	}
	target := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: framehost.InstallationID(inspectorUnit), Release: worker.Revision()}, UnitID: inspectorUnit}
	const (
		prepareTimeout = 10 * time.Second
		maxFrameBytes  = 1 << 20
	)
	driver, err := remote.New(remote.Config{Targets: []remote.Target{{Unit: target, Address: address, TLS: credentials}}, MaxFrameBytes: maxFrameBytes, PrepareTimeout: prepareTimeout})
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

func (c *Client) Inspect(ctx context.Context, text string) (Report, error) {
	plan, err := c.host.Plan(ctx, c.export)
	if err != nil {
		return Report{}, err
	}
	var report Report
	err = c.host.WithUse(ctx, c.scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, c.export, func(ctx context.Context, service frame.Service) error {
			var err error
			report, err = c.contracts.inspect.Query(ctx, service, text)
			return err
		})
	})
	return report, err
}

func (c *Client) Close(ctx context.Context) error {
	outcome, err := c.host.Close(ctx)
	if !outcome.Released {
		return errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return err
}
