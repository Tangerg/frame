package editor

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	workerStartedVariable = "FRAME_INSTALLED_GO_WORKER_STARTED"
	managedMethod         = "editor.read"
	managedInstallation   = "editor"
	managedUnit           = "reader"
	managedExport         = "read"
	waitForCancellation   = "wait for cancellation"
)

func managedCapability(t *testing.T) frame.Capability {
	t.Helper()
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: managedMethod, Kind: frame.Query, Target: managedInstallation, Description: "Read exact editor text."})
	if err != nil {
		t.Fatal(err)
	}
	capability, err := frame.NewCapability(managedMethod, method)
	if err != nil {
		t.Fatal(err)
	}
	return capability
}

func TestInstalledManagedGoWorker(t *testing.T) {
	started := os.Getenv(workerStartedVariable)
	if started == "" {
		return
	}
	waiting, err := framevalue.EncodeJSON(waitForCancellation)
	if err != nil {
		t.Fatal(err)
	}
	contract := managedCapability(t)
	method, ok := contract.Method(managedMethod)
	if !ok {
		t.Fatal("managed method is missing")
	}
	err = process.ServeStdio(context.Background(), process.Unit{
		ID: managedUnit, Exports: map[string]frame.Capability{managedExport: contract},
		Prepare: func(context.Context, process.Setup) (process.Prepared, error) {
			read, err := frame.Implement(contract, method.Handle(func(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
				if invocation.Input() != waiting {
					return invocation.Input(), nil
				}
				if err := os.WriteFile(started, nil, 0o600); err != nil {
					return framevalue.JSON{}, err
				}
				<-ctx.Done()
				return framevalue.JSON{}, frame.ContextError(ctx)
			}))
			return process.Prepared{Exports: map[string]frame.Service{managedExport: read}}, err
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
