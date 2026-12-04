package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go/browser"
	browserauthor "github.com/Tangerg/frame/sdk/go/browser/author"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
		"manifest.json": `{"package":"test","version":"dev","artifacts":[{"path":"plugin.mjs"}],"units":[{"id":"converter","profile":"browser-js","module":{"entry":"plugin.mjs"}}]}`,
		"plugin.mjs":    "export const units = [];\n",
		clientFile:      "export const client = {};\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, "dist", name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	npm := filepath.Join(directory, "build")
	if err := os.WriteFile(npm, []byte("#!/bin/sh\nprintf 'built\\n'\ncp dist/* \"$6\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	captured, err := captureCandidate(t.Context(), filepath.Join(directory, "dist"))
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
	expected, err := host.Install(t.Context(), framehost.InstallationConfig{ID: installationID, Plugin: captured.artifact.Plugin(), Enabled: true})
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
	if err := os.WriteFile(filepath.Join(directory, "dist", "plugin.mjs"), []byte("export const units = [1];\n"), 0600); err != nil {
		t.Fatal(err)
	}
	originalRealm := &realmProcess{readError: errors.New("unexpected retirement dispatch")}
	d := &development{host: host, owner: t.Context(), realm: originalRealm,
		build: authorBuild{directory: directory, state: t.TempDir(), npm: npm, diagnostics: gate}, emit: func(event) {}}
	observed := value.Hash([]byte("original source"))
	operation, err := d.reload(observedReload{revision: observed, run: (*development).reloadBrowser}, requestedReload)
	if err != nil {
		t.Fatal(err)
	}
	<-gate.entered
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err = operation.waitReported(canceled)
	waiting, _ := operation.snapshot()
	if !errors.Is(err, context.Canceled) || waiting.Complete {
		t.Fatalf("observer cancellation became completion: view=%+v error=%v", waiting, err)
	}
	joined, err := d.reload(observedReload{revision: value.Hash([]byte("changed source")), run: (*development).reloadBrowser}, watchedReload)
	if err != nil || joined != operation {
		t.Fatalf("pending update was redispatched: operation=%p joined=%p error=%v", operation, joined, err)
	}
	// An independent owner changed configuration while this build was in flight.
	changed := []byte("new application configuration")
	if _, err := host.Update(t.Context(), expected, framehost.InstallationConfig{ID: installationID, Plugin: captured.artifact.Plugin(), Configuration: changed, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	release()
	if err := operation.waitReported(t.Context()); err != nil {
		t.Fatal(err)
	}
	result, err := operation.snapshot()
	if !errors.Is(err, framehost.ErrStaleBinding) || result.Phase != commitFailed || result.ID != waiting.ID || result.ObservedInputs != observed {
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

func TestRealmServesCapturedModuleAndClientAfterBuildCleanup(t *testing.T) {
	directory, npm, _ := candidateFixture(t)
	build := authorBuild{directory: directory, state: t.TempDir(), npm: npm, diagnostics: io.Discard}
	captured, err := build.build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if remaining, err := os.ReadDir(build.state); err != nil || len(remaining) != 0 {
		t.Fatalf("build changed ownership of its temporary output: %v, %v", remaining, err)
	}
	module := filepath.Join(directory, "dist", "plugin.mjs")
	original, err := os.ReadFile(module)
	if err != nil {
		t.Fatal(err)
	}
	client := filepath.Join(directory, "dist", clientFile)
	originalClient, err := os.ReadFile(client)
	if err != nil {
		t.Fatal(err)
	}
	release := captured.artifact.Release()
	plugin := captured.artifact.Plugin()
	*plugin = framehost.Plugin{}
	for _, path := range []string{module, client} {
		if err := os.WriteFile(path, []byte("changed after capture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if captured.artifact.Plugin().Revision() != release {
		t.Fatal("an installation copy changed the captured release")
	}
	d := &development{realm: &realmProcess{candidate: captured}}
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return d.currentCandidate().artifact })
	binding := framehost.UnitBinding{Source: framehost.UnitRef{InstallationID: installationID, Release: release, UnitID: "converter"}}
	artifact, err := modules.Module(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	modules.Mount(mux)
	mux.HandleFunc(http.MethodGet+" "+clientPathPrefix, d.serveClient)
	if artifact.Digest != value.Hash(original) || captured.clientDigest != value.Hash(originalClient) {
		t.Fatal("a reported digest diverged from the captured bytes")
	}
	for _, asset := range []struct{ path, bytes string }{{artifact.Path, string(original)}, {captured.clientPath(), string(originalClient)}} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset.path, nil))
		if response.Code != http.StatusOK || response.Body.String() != asset.bytes {
			t.Fatalf("%s did not serve the captured bytes: %d %q", asset.path, response.Code, response.Body)
		}
	}
	d.realm = nil
	if _, err := modules.Module(t.Context(), binding); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("retired Realm still grants its module: %v", err)
	}
	for _, path := range []string{artifact.Path, captured.clientPath()} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("a retired development Realm still serves %s", path)
		}
	}
}

func TestRealmCloseRetainsAcknowledgedExit(t *testing.T) {
	_, _, captured := candidateFixture(t)
	script := filepath.Join(t.TempDir(), "realm")
	code := `read -r bootstrap
printf '%s\n' '{"documentInProcess":true}'
read -r request
printf '%s\n' '{"id":1,"method":"close"}'
exit 7
`
	if err := os.WriteFile(script, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	witnessed := make(chan struct{})
	realm, err := startRealm("/bin/sh", script, captured, browser.Credentials{}, func(context.Context) error { close(witnessed); return nil }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := realm.open(bootstrap{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		released, err := realm.close(t.Context())
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !released || !ok || exit.ExitCode() != 7 {
			t.Fatalf("original retirement returned released=%v, err=%v", released, err)
		}
	}
	select {
	case <-witnessed:
	default:
		t.Fatal("original document exit was not reported")
	}
}

func TestUnexpectedCoordinatorExitProvesOnlyAnInProcessDocument(t *testing.T) {
	for _, tc := range []struct {
		name     string
		location string
		released bool
	}{
		{"Node document", `{"documentInProcess":true}`, true},
		{"external document", `{"documentInProcess":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "coordinator")
			code := "read -r bootstrap\nprintf '%s\\n' '" + tc.location + "'\nexit 7\n"
			if err := os.WriteFile(script, []byte(code), 0600); err != nil {
				t.Fatal(err)
			}
			var witnessed atomic.Bool
			realm, err := startRealm("/bin/sh", script, candidate{}, browser.Credentials{}, func(context.Context) error {
				witnessed.Store(true)
				return nil
			}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if err := realm.open(bootstrap{}); err != nil {
				t.Fatal(err)
			}
			<-realm.waited
			released, err := realm.close(t.Context())
			exit, ok := errors.AsType[*exec.ExitError](err)
			if !ok || exit.ExitCode() != 7 || released != tc.released || witnessed.Load() != tc.released {
				t.Fatalf("witnessed=%v released=%v err=%v", witnessed.Load(), released, err)
			}
		})
	}
}

func TestTerminalReloadEventAdmitsCommandsBeforeItsWriterReturns(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	firstRevision := value.Hash([]byte("first revision"))
	nextRevision := value.Hash([]byte("second revision"))
	terminal := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	firstReported := make(chan struct{})
	nextReported := make(chan struct{})
	queryFailure := errors.New("query reached the original Realm")
	d := &development{
		host: host, realm: &realmProcess{prepared: true, readError: queryFailure},
		emit: func(e event) {
			view := e.Operation
			switch {
			case view.ObservedInputs == firstRevision && view.Complete:
				close(terminal)
				<-release
				close(firstReported)
			case view.ObservedInputs == nextRevision && view.Phase == building:
				select {
				case <-firstReported:
				default:
					t.Error("next reload reported progress before the preceding terminal event")
				}
			case view.ObservedInputs == nextRevision && view.Complete:
				close(nextReported)
			}
		},
	}
	run := func(*development, *reloadOperation) (reloadPhase, error) { return callable, nil }
	first, err := d.reload(observedReload{revision: firstRevision, run: run}, requestedReload)
	if err != nil {
		t.Fatal(err)
	}
	<-terminal
	defer func() {
		unblock()
		<-firstReported
	}()
	if _, err := d.query(t.Context()); !errors.Is(err, queryFailure) {
		t.Errorf("terminal event did not admit the query: %v", err)
	}
	next, err := d.reload(observedReload{revision: nextRevision, run: run}, requestedReload)
	if err != nil || next == first {
		t.Fatalf("terminal event lost the next request: same operation=%v, error=%v", next == first, err)
	}
	unblock()
	<-nextReported
}
