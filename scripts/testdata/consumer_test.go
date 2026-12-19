package editor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	frame "github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	"github.com/Tangerg/frame/sdk/go/call"
	"github.com/Tangerg/frame/sdk/go/contractgen"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

var _ func(*browser.Bridge, context.Context, string, browser.ReadyReport) (browser.DecisionResult, error) = (*browser.Bridge).Ready
var _ func(*browser.Bridge, context.Context, string, browser.Withdrawal) (browser.DecisionResult, error) = (*browser.Bridge).Withdraw
var _ interface{ JSONSchemaEnum() []string } = browser.Decision("")
var _ func([]byte) ([]value.StringEnumeration, error) = value.ProjectStringEnums
var _ func(framehost.Host, context.Context, ...framehost.ContractRef) (framehost.Snapshot, error) = framehost.Host.Snapshot
var _ func(framehost.Host, context.Context, framehost.BindingPlan, framehost.UseConfig) (framehost.Use, error) = framehost.Host.Acquire
var _ func(framehost.Host, context.Context, []*framehost.Plugin) error = framehost.Host.Restore
var _ func(sqlite.Store, context.Context, framehost.UseApproval) (framehost.CommitState, error) = sqlite.Store.ApproveUse
var _ func(sqlite.Store, context.Context, framehost.Attempt) (framehost.CommitState, error) = sqlite.Store.RecordAttempt
var _ func(sqlite.Store, context.Context, framehost.Attempt, framehost.ExitProof) error = sqlite.Store.SettleAttempt
var _ func(*browser.Bridge, context.Context, string, string, framehost.BindingPlan, string) (browser.UseGrant, error) = (*browser.Bridge).AcquirePlan
var _ func(frame.Lifetime, error) frame.Close = frame.Lifetime.BeginClose
var _ func(*frame.CloseCauses, ...error) error = (*frame.CloseCauses).Join
var _ func(context.Context) error = frame.ContextError
var _ managed.AttemptStore = sqlite.Store{}
var _ error = frame.ErrConflict
var _ func(context.Context, call.Invocation) (context.Context, error) = call.WithInvocation

type reconstructionDriver struct{ contract framehost.Contract[string] }

func (reconstructionDriver) Profile() framehost.Profile { return "consumer.realm" }
func (reconstructionDriver) RealmBound() bool           { return true }
func (d reconstructionDriver) Prepare(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	return []framehost.ExportValue{framehost.Export("value", d.contract).Value(string(setup.Realm()))}, nil
}
func TestCapturedRealmReconstruction(t *testing.T) {
	descriptor := []byte(`{"protocol":"artifact-reconstruction"}`)
	contract, err := framehost.BindContract[string](framehost.ContractRef{Name: "artifact.reconstruction", Version: "1", Kind: framehost.ServiceKind, Mode: framehost.PortableMode, Digest: value.Hash(descriptor)}, descriptor)
	noError(t, err)
	driver := reconstructionDriver{contract: contract}
	host, err := framehost.New(t.Context(), framehost.Config{Drivers: []framehost.Driver{driver}})
	noError(t, err)
	defer host.Close(context.Background())
	noError(t, host.Register(contract))
	unit := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("artifact-reconstruction")), Units: []framehost.Unit{unit}})
	noError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "original", Plugin: plugin, Enabled: true})
	noError(t, err)
	_, err = host.ActivateIn(t.Context(), "original-realm", installed.Unit("main").Export("value", contract.Ref()))
	noError(t, err)
	for _, realm := range []framehost.RealmID{"original-realm", "another-realm"} {
		snapshot, err := host.SnapshotIn(t.Context(), realm, contract.Ref())
		noError(t, err)
		members, err := snapshot.Candidates(contract.Ref())
		noError(t, err)
		selected, err := framehost.SelectRefs(snapshot, contract.Ref(), "original", members...)
		noError(t, err)
		plan, err := framehost.Capture(snapshot, selected)
		noError(t, err)
		_, err = plan.Snapshot()
		if realm == "original-realm" && err != nil || realm != "original-realm" && !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("artifact lost original Realm provenance: %s, %v", realm, err)
		}
	}
}
func TestPortableContractAndTypedCall(t *testing.T) {
	method, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "replace", Kind: frame.Command})
	noError(t, err)
	capability, err := frame.NewCapability("editor.portable", method.Method())
	noError(t, err)
	implementation, err := method.ImplementCommand(func(_ context.Context, id, input string) (string, error) {
		if id != "original-command" {
			t.Fatal("business identity changed")
		}
		return input, nil
	})
	noError(t, err)
	service, err := frame.Implement(capability, implementation)
	noError(t, err)
	output, err := method.Command(t.Context(), service, "original-command", "original-input")
	if err != nil || output != "original-input" {
		t.Fatalf("typed call=%q: %v", output, err)
	}
	contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
	noError(t, err)
	host, err := framehost.New(t.Context(), framehost.Config{})
	noError(t, err)
	defer host.Close(t.Context())
	noError(t, host.Register(contract))
	retained, err := host.Capability(contract.Ref())
	if err != nil || retained.Identity() != capability.Identity() {
		t.Fatalf("admitted contract changed: %v", err)
	}
	directory := t.TempDir()
	source := filepath.Join(directory, "capability.json")
	noError(t, os.WriteFile(source, contract.Descriptor(), 0600))
	noError(t, contractgen.Generate(contractgen.GenerateConfig{Source: source, TypeScriptDirectory: directory, Go: []contractgen.GoOutput{{Path: filepath.Join(directory, "types.go"), Package: "editor"}}}))
}
func TestPlugin(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	noError(t, err)
	service, err := framehost.NewContract[string]("editor.title", "1")
	noError(t, err)
	noError(t, host.Register(service))
	output := framehost.Export("title", service)
	unit := framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "outline", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{output.Declaration()},
		},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{output.Value("Frame")}, nil
		},
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("outline-v1")), Units: []framehost.Unit{unit}})
	noError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "outline", Plugin: plugin, Enabled: true})
	noError(t, err)
	root := framehost.ExportRef{InstallationID: installed.ID, Release: installed.Release, UnitID: "outline", Export: "title", Contract: service.Ref()}
	plan, err := host.Plan(t.Context(), root)
	noError(t, err)
	grant, err := host.Admission().OpenScope(t.Context(), "document")
	noError(t, err)
	use, err := host.Acquire(t.Context(), plan, framehost.UseConfig{Owner: frame.NewLifetime(t.Context()), Scope: grant})
	noError(t, err)
	err = framehost.BorrowExport(t.Context(), use, root, func(ctx context.Context, title string) error {
		if title != "Frame" {
			t.Fatalf("title=%q", title)
		}
		return nil
	})
	noError(t, err)
	_, err = use.Close(t.Context())
	noError(t, err)
	_, err = host.Close(t.Context())
	noError(t, err)
}
func TestDurableAuthority(t *testing.T) {
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "frame.db"), Admission: admission})
	noError(t, err)
	original := store
	defer original.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: &store})
	noError(t, err)
	defer host.Close(t.Context())
	store = sqlite.Store{}
	if host.Durable() == framehost.Durable(store) || host.Durable() != framehost.Durable(original) {
		t.Fatal("caller replacement changed the original authority")
	}
	if _, err = original.Owner("missing"); err == nil {
		t.Fatal("undeclared owner admitted")
	}
}
func TestRestorationUsesOriginalCommittedAuthority(t *testing.T) {
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "restoration.db"), Admission: framehost.NewAdmission()})
	noError(t, err)
	defer store.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	noError(t, err)
	defer host.Close(context.Background())
	prepared := make(chan string, 1)
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("restoration-original-authority")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			prepared <- string(setup.Configuration())
			return nil, nil
		},
	}}})
	noError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Configuration: []byte("original"), Enabled: true})
	noError(t, err)
	previous, err := store.Installations(t.Context())
	noError(t, err)
	noError(t, host.Replace(t.Context(), installed.ID, plugin, []byte("committed update"), nil))
	if len(previous) != 1 || string(previous[0].Configuration) != "original" {
		t.Fatal("previous read did not retain the old configuration")
	}
	noError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	_, err = host.ActivateUnit(t.Context(), "", installed.Unit("main"))
	noError(t, err)
	if got := <-prepared; got != "committed update" {
		t.Fatalf("restoration executed superseded configuration: %q", got)
	}
	current, found := host.Installation(installed.ID)
	if !found || string(current.Configuration) != "committed update" {
		t.Fatalf("restoration advanced a competing record: %+v", current)
	}
}
func TestDistributionAuthority(t *testing.T) {
	store, err := distribution.Open(distribution.Config{
		Directory: t.TempDir(), Admission: framehost.NewAdmission(),
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, value.Digest) (bool, error) { return false, nil },
	})
	noError(t, err)
	original := store
	defer original.Close(context.Background())
	_, err = distribution.NewResourceDriver(store)
	noError(t, err)
	noError(t, store.Close(t.Context()))
	if _, err = original.Path(value.Hash([]byte("release"))); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("copy reopened the original directory: %v", err)
	}
	store = distribution.Store{}
	if _, err = distribution.NewResourceDriver(store); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("unissued directory admitted: %v", err)
	}
	noError(t, store.Close(t.Context()))
}

func noError(t *testing.T, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}
