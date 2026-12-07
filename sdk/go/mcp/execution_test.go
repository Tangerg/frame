package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

type fixtureSource struct{ program managed.Program }

func (s fixtureSource) Program(context.Context, framehost.UnitBinding) (managed.Program, error) {
	return s.program, nil
}

// Exercise the installed declaration, approved binding, durable launch and final exit proof.
func checkExecution(t *testing.T, protocol process.Protocol, capability *frame.Capability, source func(*testing.T, string) managed.Program, want error, check func(context.Context, frame.Service, string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "fm-")
	testcheck.NoError(t, err)
	defer os.RemoveAll(dir)
	supervisor, err := managed.OpenLocal(nil)
	testcheck.NoError(t, err)
	defer func() {
		if err := supervisor.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(dir, "state.db"), Admission: admission})
	testcheck.NoError(t, err)
	defer store.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer func() {
		if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
			t.Errorf("host close: %+v %v", outcome, err)
		}
	}()
	cfg := managed.Config{Supervisor: supervisor, Host: host, Source: fixtureSource{source(t, dir)}, CloseTimeout: 3 * time.Second, MaxFrameBytes: 1 << 20, Protocol: protocol}
	driver, err := managed.New(cfg)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(driver))
	contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
	testcheck.NoError(t, err)
	ref := contract.Ref()
	testcheck.NoError(t, host.Register(contract))
	unit := framehost.UnitDeclaration{ID: "main", Profile: protocol.Profile(), Exports: []framehost.ExportDeclaration{{Name: "service", Contract: ref}}}
	release, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("process integration fixture")), Units: []framehost.Unit{{Declaration: unit}}})
	testcheck.NoError(t, err)
	if _, err := host.Install(ctx, framehost.InstallationConfig{ID: "installed", Plugin: release, Configuration: []byte("{}"), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	export := framehost.ExportRef{InstallationID: "installed", Release: release.Revision(), UnitID: "main", Export: "service", Contract: ref}
	plan, err := host.Plan(ctx, export)
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(ctx)
	scope, err := host.Admission().OpenScope(ctx, "test")
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	if !errors.Is(err, want) {
		t.Fatalf("acquire = %v, want %v", err, want)
	}
	if err == nil {
		other := cfg
		other.Protocol = nil
		neutral, err := managed.New(other)
		testcheck.NoError(t, err)
		if err := neutral.Recover(ctx); err != nil {
			t.Fatalf("neutral recovery touched another profile's live attempt: %v", err)
		}
		testcheck.NoError(t, framehost.BorrowExport[frame.Service](ctx, use, export, func(ctx context.Context, svc frame.Service) error {
			check(ctx, svc, dir)
			return nil
		}))
		if _, err := use.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := use.Close(ctx); err != nil {
			t.Fatalf("repeat close: %v", err)
		}
	}
	if _, err := owner.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("retire host: %+v %v", outcome, err)
	}
	records, err := store.Attempts(ctx)
	if err != nil || len(records) != 1 || records[0].Attempt.Profile != protocol.Profile() || !records[0].ExitProven() || records[0].Proof == nil {
		t.Fatalf("original attempt: %+v %v", records, err)
	}
	exit, err := supervisor.Observe(ctx, records[0].Attempt)
	if err != nil || exit.State != managed.ProcessExited || exit.Exit == nil || exit.Exit.ExitID != records[0].Proof.ExitID {
		t.Fatalf("actual process exit: %+v %v", exit, err)
	}
}
