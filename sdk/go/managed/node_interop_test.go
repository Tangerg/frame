//go:build frame_interop

package managed_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type upstream struct {
	started      chan struct{}
	stopped      chan struct{}
	streamJoined chan struct{}
	waitCalls    atomic.Int32
	commandCalls atomic.Int32
}

func (u *upstream) Invoke(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
	switch invocation.Member() {
	case "probe":
		return invocation.Input(), nil
	case "replace":
		if invocation.CommandID() != "original-command" || invocation.Kind() != frame.Command {
			return framevalue.JSON{}, errors.New("relay lost original command identity")
		}
		u.commandCalls.Add(1)
		return invocation.Input(), nil
	case "wait":
		if u.waitCalls.Add(1) != 1 {
			return framevalue.JSON{}, errors.New("duplicate wait")
		}
		close(u.started)
		<-ctx.Done()
		close(u.stopped)
		return framevalue.JSON{}, context.Cause(ctx)
	default:
		return framevalue.JSON{}, frame.ErrContractMismatch
	}
}
func (u *upstream) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Emit) (framevalue.JSON, error) {
	if invocation.Member() != "read" {
		return framevalue.JSON{}, frame.ErrContractMismatch
	}
	if u.streamJoined != nil {
		defer func() { u.streamJoined <- struct{}{} }()
	}
	for _, value := range []string{"first", "second"} {
		chunk, err := framevalue.EncodeJSON(value)
		if err != nil {
			return framevalue.JSON{}, err
		}
		if err := emit(ctx, chunk); err != nil {
			return framevalue.JSON{}, err
		}
	}
	return invocation.Input(), nil
}

type nodeEnvironment struct {
	host     framehost.Host
	store    sqlite.Store
	original *upstream
	export   framehost.ExportRef
	plan     framehost.BindingPlan
	grant    framehost.ScopeGrant
}

func newNodeEnvironment(t testing.TB, ctx context.Context) nodeEnvironment {
	t.Helper()
	supervisor, err := managed.OpenLocal(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := supervisor.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.EvalSymlinks(node)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(node)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := filepath.Abs("../../../scripts/testdata/duplex.mjs")
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := os.ReadFile(filepath.Join(filepath.Dir(entry), "duplex.json"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := framehost.New(ctx, framehost.Config{Authority: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, err := h.Close(c)
		if err != nil {
			t.Error(err)
		}
	})
	driver, err := managed.New(managed.Config{Supervisor: supervisor, Host: h, MaxFrameBytes: 1 << 20, CloseTimeout: 5 * time.Second, Source: &source{program: managed.Program{Command: node, ExecutableDigest: framevalue.Hash(data), Args: []string{entry}, Directory: filepath.Dir(entry)}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	c, err := frame.ParseCapability(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := framehost.NewPortableContract[frame.Service]("1", c)
	if err != nil {
		t.Fatal(err)
	}
	ref := contract.Ref()
	if err = h.Register(contract); err != nil {
		t.Fatal(err)
	}
	original := &upstream{started: make(chan struct{}), stopped: make(chan struct{})}
	source := installTestUnit(t, ctx, h, "source", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "upstream", Contract: ref}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Export("upstream", contract).Value(frame.Service(original))}, nil
	}})
	provider := framehost.ExportRef{InstallationID: source.InstallationID, UnitID: source.UnitID, Release: source.Release, Export: "upstream", Contract: ref}
	worker := installTestUnit(t, ctx, h, "node", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "worker", Profile: framehost.LocalProcess, Imports: []framehost.ImportDeclaration{{Slot: "upstream", Contract: ref, Fixed: []framehost.ExportRef{provider}}}, Exports: []framehost.ExportDeclaration{{Name: "relay", Contract: ref}}}})
	export := framehost.ExportRef{InstallationID: worker.InstallationID, UnitID: worker.UnitID, Release: worker.Release, Export: "relay", Contract: ref}
	plan, err := h.Plan(ctx, export)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := h.Admission().OpenScope(ctx, "document")
	if err != nil {
		t.Fatal(err)
	}
	return nodeEnvironment{host: h, store: store, original: original, export: export, plan: plan, grant: grant}
}

func TestNodeRelaysStreamingAndCancelsOriginalGoCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	env := newNodeEnvironment(t, ctx)
	original := env.original
	err := env.host.WithUse(ctx, env.grant, env.plan, func(use framehost.Use) error {
		return framehost.BorrowExport[frame.Service](ctx, use, env.export, func(ctx context.Context, relay frame.Service) error {
			input, _ := framevalue.EncodeJSON("done")
			var seen []string
			final, err := relay.(frame.StreamingService).Stream(ctx, queryInvocation(t, "read", input), func(_ context.Context, chunk framevalue.JSON) error {
				seen = append(seen, chunk.String())
				return nil
			})
			if err != nil {
				return err
			}
			if final != input || !slices.Equal(seen, []string{`"first"`, `"second"`}) {
				return errors.New("nested stream altered chunk order or final value")
			}
			command, err := frame.NewCommandInvocation("original-command", "replace", input)
			if err != nil {
				return err
			}
			result, err := relay.Invoke(ctx, command)
			if err != nil || result != input || original.commandCalls.Load() != 1 {
				return errors.Join(errors.New("command relay changed its identity or outcome"), err)
			}
			child, cancel := context.WithCancel(ctx)
			defer cancel()
			wait := queryInvocation(t, "wait", input)
			response := make(chan error, 1)
			go func() { _, err := relay.Invoke(child, wait); response <- err }()
			select {
			case <-original.started:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			cancel()
			select {
			case err := <-response:
				if !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
					return errors.New("cancelled invocation lost original uncertain outcome")
				}
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			select {
			case <-original.stopped:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			value, err := relay.Invoke(ctx, queryInvocation(t, "probe", input))
			if err != nil {
				return err
			}
			if value != input || original.waitCalls.Load() != 1 {
				return errors.New("cancellation replayed work or disconnected an independent request")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = env.host.Disable(ctx, env.export.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err = env.host.WaitRetired(ctx, env.export.InstallationID); err != nil {
		t.Fatal(err)
	}
	attempts, err := env.store.Attempts(ctx)
	if err != nil || len(attempts) != 1 || attempts[0].State() != framehost.AttemptReleased {
		t.Fatalf("unsettled original execution: %v %v", attempts, err)
	}
}

func queryInvocation(t testing.TB, member string, input framevalue.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewQueryInvocation(member, input)
	if err != nil {
		t.Fatal(err)
	}
	return invocation
}
