package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

type buildOutputGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

type unstartedBrowserDriver struct{}

func (unstartedBrowserDriver) Profile() framehost.Profile { return framehost.BrowserJS }
func (unstartedBrowserDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	return nil, errors.New("no-op or refused update attempted browser preparation")
}

func (g *buildOutputGate) Write(data []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	return len(data), nil
}

func candidateFixture(t *testing.T) (string, string, candidate) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, "dist"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		packageFile: `{"units":[{"id":"converter","imports":[],"exports":[]}]}`,
		moduleFile:  "export const units = [];\n",
		clientFile:  "export const client = {};\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, "dist", name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	npm := filepath.Join(directory, "build")
	if err := os.WriteFile(npm, []byte("#!/bin/sh\nprintf 'built\\n'\ncp dist/* \"$6\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	captured, err := captureCandidate(filepath.Join(directory, "dist"))
	if err != nil {
		t.Fatal(err)
	}
	return directory, npm, captured
}

func TestReloadKeepsOriginalExpectedAndOperationAfterObserverCancellation(t *testing.T) {
	directory, npm, captured := candidateFixture(t)
	host, err := framehost.New(t.Context(), framehost.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.RegisterDriver(unstartedBrowserDriver{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	expected, err := host.Install(t.Context(), framehost.InstallationConfig{ID: installationID, Plugin: captured.plugin, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var providerCloses atomic.Int32
	provider, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("shared-provider")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "shared", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup("shared provider", func() error { providerCloses.Add(1); return nil })
			return nil, err
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	providerRecord, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "shared-provider", Plugin: provider, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := host.Admission().OpenScope(t.Context(), "shared-consumer")
	if err != nil {
		t.Fatal(err)
	}
	running, err := host.StartUnit(t.Context(), scope, providerRecord.Unit("shared"))
	if err != nil {
		t.Fatal(err)
	}
	gate := &buildOutputGate{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(release)
	if err := os.WriteFile(filepath.Join(directory, "dist", moduleFile), []byte("export const units = [1];\n"), 0600); err != nil {
		t.Fatal(err)
	}
	originalRealm := &realmProcess{readError: errors.New("unexpected retirement dispatch")}
	d := &development{host: host, owner: t.Context(), realm: originalRealm,
		source: &moduleSource{content: make(map[value.Digest]moduleContent)},
		build:  authorBuild{directory: directory, state: t.TempDir(), npm: npm, diagnostics: gate}, emit: func(event) {}}
	operation, started, err := d.reload()
	if err != nil || !started {
		t.Fatal(err)
	}
	<-gate.entered
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	waiting, err := operation.wait(canceled)
	if !errors.Is(err, context.Canceled) || waiting.Complete {
		t.Fatalf("observer cancellation became completion: view=%+v error=%v", waiting, err)
	}
	joined, started, err := d.reload()
	if err != nil || started || joined != operation {
		t.Fatalf("pending update was redispatched: operation=%p joined=%p error=%v", operation, joined, err)
	}
	// An independent owner changed configuration while this build was in flight.
	changed := []byte("new application configuration")
	if err := host.Update(t.Context(), expected, framehost.InstallationConfig{ID: installationID, Plugin: captured.plugin, Configuration: changed, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	release()
	result, err := operation.wait(t.Context())
	if !errors.Is(err, framehost.ErrStaleBinding) || result.Phase != commitFailed || result.ID != waiting.ID {
		t.Fatalf("reload replaced its original expected record: view=%+v error=%v", result, err)
	}
	if d.realm != originalRealm || originalRealm.closing != nil {
		t.Fatal("rejected commit attempted to retire the original Realm")
	}
	current, ok := host.Installation(installationID)
	if !ok || string(current.Configuration) != string(changed) {
		t.Fatalf("stale update overwrote the independent configuration: %+v", current)
	}
	if providerCloses.Load() != 0 {
		t.Fatal("candidate refusal retired another installation's provider")
	}
	for _, observation := range host.Observations() {
		if observation.ID == running.ID() && observation.State != framehost.Ready {
			t.Fatalf("shared provider was withdrawn: %+v", observation)
		}
	}
	if err := running.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCandidateAndServedModuleRemainImmutableAfterOutputChanges(t *testing.T) {
	directory, _, captured := candidateFixture(t)
	original := string(captured.module.body)
	if err := os.WriteFile(filepath.Join(directory, "dist", moduleFile), []byte("changed after capture"), 0600); err != nil {
		t.Fatal(err)
	}
	if string(captured.module.body) != original || captured.module.digest != value.Hash([]byte(original)) {
		t.Fatal("build output changed an already captured candidate")
	}
	source := &moduleSource{content: make(map[value.Digest]moduleContent)}
	source.add(captured)
	artifact, err := source.Module(t.Context(), framehost.UnitBinding{Source: framehost.UnitRef{InstallationID: installationID, Release: captured.plugin.Revision(), UnitID: "converter"}})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	source.ServeHTTP(response, httptest.NewRequest("GET", artifact.Path, nil))
	if response.Code != 200 || response.Body.String() != original {
		t.Fatal("an immutable artifact URL served replacement build output")
	}
}

func TestRealmCloseRetainsAcknowledgedExit(t *testing.T) {
	_, _, captured := candidateFixture(t)
	script := filepath.Join(t.TempDir(), "realm")
	code := `read -r bootstrap
read -r request
printf '%s\n' '{"id":1,"method":"close"}'
exit 7
`
	if err := os.WriteFile(script, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	realm, err := startRealm("/bin/sh", script, captured, bootstrap{}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		released, err := realm.close(t.Context())
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !released || !ok || exit.ExitCode() != 7 {
			t.Fatalf("original retirement returned released=%v, err=%v", released, err)
		}
	}
	if _, err := os.Stat(captured.directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired child retained its private build directory: %v", err)
	}
}
