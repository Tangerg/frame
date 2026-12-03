package remote_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/remote"
	"github.com/Tangerg/frame/value"
)

func TestArchivedTargetsAreIndependentAcrossConfigurationChanges(t *testing.T) {
	ctx := waitContext(t)
	contracts := makeContracts(t)
	const unitID = "worker"
	const output = "remote"
	type fixture struct {
		target  remote.Target
		network *listener
	}
	serve := func(ref framehost.UnitRef, label string) fixture {
		t.Helper()
		certs := makeCertificates(t)
		server := certs.serverAdapter(t)
		unit := process.Unit{
			ID: unitID, Exports: map[string]*frame.Capability{output: contracts.api},
			Prepare: func(context.Context, process.Setup) (process.Prepared, error) {
				service := frame.Handler(func(context.Context, frame.Invocation) (value.JSON, error) {
					return value.EncodeJSON(label)
				})
				return process.Prepared{Exports: map[string]frame.Service{output: service}}, nil
			},
		}
		network := listen(t, func(ctx context.Context, channel net.Conn) error { return server.Serve(ctx, channel, unit) })
		return fixture{target: remote.Target{Unit: ref, Address: network.address, TLS: certs.clientTLS()}, network: network}
	}
	var archive bytes.Buffer
	release, err := distribution.Build(ctx, t.TempDir(), distribution.Manifest{
		Package: "remote.workers", Version: "1", Contracts: []framehost.ContractRef{contracts.ref.Ref()},
		Units: []distribution.Unit{{ID: unitID, Profile: remote.Profile, Exports: []distribution.Export{{ExportDeclaration: framehost.ExportDeclaration{Name: output, Contract: contracts.ref.Ref()}}}}},
	}, &archive)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "workers.zip")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	first := serve(framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: "east", Release: release.Digest}, UnitID: unitID}, "east")
	second := serve(framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: "west", Release: release.Digest}, UnitID: unitID}, "west")
	replacement := serve(second.target.Unit, "west after rotation")
	mismatched := second.target
	mismatched.TLS = first.target.TLS
	driver, err := remote.New(remote.Config{
		Targets: []remote.Target{first.target, mismatched}, MaxFrameBytes: 1 << 20, PrepareTimeout: prepareTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	gate := framehost.NewAdmission()
	authority, err := distribution.Open(distribution.Config{
		Directory: t.TempDir(), Admission: gate,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, value.Digest) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := waitContext(t)
		if err := authority.Remove(ctx, release.Digest); err != nil {
			t.Error(err)
		}
		if err := authority.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	lease, err := authority.ImportArchive(ctx, archivePath, new(value.Hash(archive.Bytes())), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: gate, Drivers: []framehost.Driver{driver}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.Close(waitContext(t)); err != nil {
			t.Error(err)
		}
	})
	if err := host.Register(contracts.ref); err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Install(ctx, host, distribution.Installation{ID: "absent", Enabled: true}); !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("unconfigured exact target was installed: %v", err)
	}
	local := release.Manifest.Units[0]
	local.Resources = []string{"local-entry"}
	if err := driver.ValidateArchiveUnit(first.target.Unit.ReleaseRef, local); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("remote archive accepted a local entry: %v", err)
	}
	for _, app := range []fixture{first, second} {
		installed, err := lease.Install(ctx, host, distribution.Installation{ID: app.target.Unit.InstallationID, Enabled: true})
		if err != nil || installed.Unit(unitID) != app.target.Unit {
			t.Fatalf("archive changed its installation identity: %+v, %v", installed, err)
		}
		if app.network.count.Load() != 0 {
			t.Fatal("archive installation opened a connection")
		}
	}
	scope, err := gate.OpenScope(ctx, "approved-targets")
	if err != nil {
		t.Fatal(err)
	}
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if _, err := owner.Close(waitContext(t)); err != nil {
			t.Error(err)
		}
	})
	acquire := func(target remote.Target) (framehost.Use, error) {
		plan, err := host.Plan(ctx, target.Unit.Export(output, contracts.ref.Ref()))
		if err != nil {
			return framehost.Use{}, err
		}
		return host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	}
	query := func(target remote.Target, use framehost.Use, want string) {
		t.Helper()
		err := framehost.BorrowExport(ctx, use, target.Unit.Export(output, contracts.ref.Ref()), func(ctx context.Context, service frame.Service) error {
			got, err := contracts.query.Query(ctx, service, "target")
			if err == nil && got != want {
				t.Errorf("query reached %q instead of %q", got, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := acquire(second.target); err == nil || errors.Is(err, remote.ErrEndpointUnavailable) {
		t.Fatalf("first target's credentials admitted the second target: %v", err)
	}
	if err := host.WaitRetired(ctx, second.target.Unit.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := driver.SetTargets([]remote.Target{first.target, second.target}); err != nil {
		t.Fatal(err)
	}
	east, err := acquire(first.target)
	if err != nil {
		t.Fatal(err)
	}
	west, err := acquire(second.target)
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.SetTargets([]remote.Target{first.target, replacement.target}); err != nil {
		t.Fatal(err)
	}
	if err := driver.SetTargets([]remote.Target{first.target, first.target}); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("duplicate targets advanced configuration: %v", err)
	}
	query(first.target, east, "east")
	query(second.target, west, "west")
	if _, err := west.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.Retire(ctx, second.target.Unit.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := host.WaitRetired(ctx, second.target.Unit.InstallationID); err != nil {
		t.Fatal(err)
	}
	fresh, err := acquire(second.target)
	if err != nil {
		t.Fatal(err)
	}
	query(second.target, fresh, "west after rotation")
	query(first.target, east, "east")
	if first.network.count.Load() != 1 || replacement.network.count.Load() != 1 {
		t.Fatal("rotation reopened the unaffected session")
	}
}

func TestOnlyTCPConnectionFailureIsClassifiedAsEndpointUnavailable(t *testing.T) {
	certs, contracts := makeCertificates(t), makeContracts(t)
	conn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := conn.Addr().String()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	unavailable := newApplication(t, contracts, address, certs.clientTLS(), prepareTimeout, frame.Handler(echo))
	if _, err := unavailable.prepare(waitContext(t)); !errors.Is(err, remote.ErrEndpointUnavailable) {
		t.Fatalf("TCP refusal lost its availability category: %v", err)
	}
	server := certs.serverAdapter(t)
	service := listen(t, func(ctx context.Context, conn net.Conn) error {
		return server.Serve(ctx, conn, contracts.unit(func(context.Context, process.Setup) (process.Prepared, error) {
			return process.Prepared{}, errors.New("unexpected preparation")
		}))
	})
	wrong := certs.clientTLS()
	wrong.ServerName = "other.test"
	denied := newApplication(t, contracts, service.address, wrong, prepareTimeout, frame.Handler(echo))
	_, err = denied.prepare(waitContext(t))
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) || errors.Is(err, remote.ErrEndpointUnavailable) {
		t.Fatalf("identity refusal became a connection availability error: %v", err)
	}
}
