package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type buildOutputGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

type unstartedBrowserDriver struct{}

func (unstartedBrowserDriver) Profile() frame.Profile { return frame.BrowserJS }

func (unstartedBrowserDriver) Prepare(context.Context, framehost.Setup) ([]frame.ExportValue, error) {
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
	testcheck.NoError(t, os.Mkdir(filepath.Join(directory, "dist"), 0o700))
	for name, data := range map[string]string{
		"manifest.json": `{"package":"test","version":"dev","artifacts":[{"path":"plugin.mjs"}],"units":[{"id":"converter","profile":"browser-js","module":{"entry":"plugin.mjs"}}]}`,
		"plugin.mjs":    "export const units = [];\n",
		clientFile:      "export const client = {};\n",
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "dist", name), []byte(data), 0o600))
	}
	npm := filepath.Join(directory, "build")
	testcheck.NoError(t, os.WriteFile(npm, []byte("#!/bin/sh\nprintf 'built\\n'\ncp dist/* \"$6\"\n"), 0o700))
	captured, err := captureCandidate(t.Context(), filepath.Join(directory, "dist"))
	testcheck.NoError(t, err)
	return directory, npm, captured
}

func unreachableRealm(failure error) *realmProcess {
	realm := newRealmProcess(candidate{}, browser.Credentials{}, nil, 0)
	realm.output.Complete(struct{}{}, failure)
	return realm
}

func TestReloadKeepsOriginalExpectedAndOperationAfterObserverCancellation(t *testing.T) {
	directory, npm, captured := candidateFixture(t)
	host, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(unstartedBrowserDriver{}))
	t.Cleanup(func() {
		_, err := host.Close(context.Background())
		testcheck.Check(t, err)
	})
	expected, err := host.Install(t.Context(), framehost.InstallationConfig{ID: installationID, Plugin: captured.artifact.Plugin(), Enabled: true})
	testcheck.NoError(t, err)
	var providerCloses atomic.Int32
	provider, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("shared-provider")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "shared", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			_, err := setup.Cleanup("shared provider", func() error { providerCloses.Add(1); return nil })
			return nil, err
		},
	}}})
	testcheck.NoError(t, err)
	providerRecord, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "shared-provider", Plugin: provider, Enabled: true})
	testcheck.NoError(t, err)
	scope, err := host.Admission().OpenScope(t.Context(), "shared-consumer")
	testcheck.NoError(t, err)
	plan, err := host.Plan(t.Context(), framehost.PlanRequest{UnitRoots: []frame.UnitRef{providerRecord.Unit("shared")}})
	testcheck.NoError(t, err)
	running, err := host.Start(t.Context(), scope, plan)
	testcheck.NoError(t, err)
	gate := &buildOutputGate{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(release)
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "dist", "plugin.mjs"), []byte("export const units = [1];\n"), 0o600))
	originalRealm := unreachableRealm(errors.New("unexpected retirement dispatch"))
	page := &browserTarget{
		build: authorBuild{directory: directory, state: t.TempDir(), npm: npm, diagnostics: gate},
		realm: originalRealm,
	}
	d := &development{host: host, target: page, owner: t.Context(), emit: func(event) {}}
	observed := framevalue.Hash([]byte("original source"))
	operation, err := d.reload(observedReload{revision: observed, run: page.reload}, requestedReload)
	testcheck.NoError(t, err)
	<-gate.entered
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err = operation.waitReported(canceled)
	waiting, _ := operation.snapshot()
	if !errors.Is(err, context.Canceled) || waiting.Complete {
		t.Fatalf("observer cancellation became completion: view=%+v error=%v", waiting, err)
	}
	joined, err := d.reload(observedReload{revision: framevalue.Hash([]byte("changed source")), run: page.reload}, watchedReload)
	if err != nil || joined != operation {
		t.Fatalf("pending update was redispatched: operation=%p joined=%p error=%v", operation, joined, err)
	}
	changed := []byte("new application configuration")
	_, err = host.Update(t.Context(), expected, framehost.InstallationConfig{ID: installationID, Plugin: captured.artifact.Plugin(), Configuration: changed, Enabled: true})
	testcheck.NoError(t, err)
	release()
	testcheck.NoError(t, operation.waitReported(t.Context()))
	result, err := operation.snapshot()
	if !errors.Is(err, framehost.ErrStaleBinding) || result.Phase != commitFailed || result.ID != waiting.ID || result.ObservedInputs != observed {
		t.Fatalf("reload replaced its original expected record: view=%+v error=%v", result, err)
	}
	if page.realm != originalRealm || originalRealm.closing.Started() {
		t.Fatal("rejected commit attempted to retire the original Realm")
	}
	current, ok := host.Installation(installationID)
	if !ok || string(current.Configuration) != string(changed) {
		t.Fatalf("stale update overwrote the independent configuration: %+v", current)
	}
	testcheck.Equal(t, providerCloses.Load(), 0, "candidate refusal retired another installation's provider")
	for _, observation := range host.Observations() {
		if observation.ID == running.ID() && observation.State != framehost.Ready {
			t.Fatalf("shared provider was withdrawn: %+v", observation)
		}
	}
	testcheck.NoError(t, running.Stop(t.Context()))
}

func TestRealmServesCapturedModuleAndClientAfterBuildCleanup(t *testing.T) {
	directory, npm, _ := candidateFixture(t)
	build := authorBuild{directory: directory, state: t.TempDir(), npm: npm, diagnostics: io.Discard}
	captured, err := build.build(t.Context())
	testcheck.NoError(t, err)
	if remaining, err := os.ReadDir(build.state); err != nil || len(remaining) != 0 {
		t.Fatalf("build changed ownership of its temporary output: %v, %v", remaining, err)
	}
	module := filepath.Join(directory, "dist", "plugin.mjs")
	original, err := os.ReadFile(module)
	testcheck.NoError(t, err)
	client := filepath.Join(directory, "dist", clientFile)
	originalClient, err := os.ReadFile(client)
	testcheck.NoError(t, err)
	release := captured.artifact.Release()
	plugin := captured.artifact.Plugin()
	*plugin = frame.Plugin{}
	for _, path := range []string{module, client} {
		testcheck.NoError(t, os.WriteFile(path, []byte("changed after capture"), 0o600))
	}
	testcheck.Equal(t, captured.artifact.Plugin().Revision(), release, "an installation copy changed the captured release")
	page := &browserTarget{realm: &realmProcess{candidate: captured}}
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return page.currentCandidate().artifact })
	binding := framehost.UnitBinding{Source: frame.UnitRef{InstallationID: installationID, Release: release, UnitID: "converter"}}
	artifact, err := modules.Module(t.Context(), binding)
	testcheck.NoError(t, err)
	mux := http.NewServeMux()
	modules.Mount(mux)
	mux.HandleFunc(http.MethodGet+" "+clientPathPrefix, page.serveClient)
	if artifact.Digest != framevalue.Hash(original) || captured.clientDigest != framevalue.Hash(originalClient) {
		t.Fatal("a reported digest diverged from the captured bytes")
	}
	for _, asset := range []struct{ path, bytes string }{{artifact.Path, string(original)}, {captured.clientPath(), string(originalClient)}} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset.path, nil))
		if response.Code != http.StatusOK || response.Body.String() != asset.bytes {
			t.Fatalf("%s did not serve the captured bytes: %d %q", asset.path, response.Code, response.Body)
		}
	}
	page.realm = nil
	_, err = modules.Module(t.Context(), binding)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "retired Realm still grants its module")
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
printf '%s\n' '{"id":1}'
exit 7
`
	testcheck.NoError(t, os.WriteFile(script, []byte(code), 0o600))
	witnessed := make(chan struct{})
	realm, err := startRealm("/bin/sh", script, captured, browser.Credentials{}, func() error { close(witnessed); return nil }, io.Discard)
	testcheck.NoError(t, err)
	testcheck.NoError(t, realm.open(bootstrap{}))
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

func TestRealmCloseRetainsOriginalRequestFailureAfterDocumentExit(t *testing.T) {
	script := filepath.Join(t.TempDir(), "coordinator")
	code := `read -r bootstrap
printf '%s\n' '{"documentInProcess":true}'
read -r request
printf '%s\n' '{"id":2}'
`
	testcheck.NoError(t, os.WriteFile(script, []byte(code), 0o600))
	var witnessed atomic.Int32
	realm, err := startRealm("/bin/sh", script, candidate{}, browser.Credentials{}, func() error {
		witnessed.Add(1)
		return nil
	}, io.Discard)
	testcheck.NoError(t, err)
	testcheck.NoError(t, realm.open(bootstrap{}))
	released, original := realm.close(t.Context())
	_, transport := realm.output.Wait(t.Context())
	if !released || transport == nil || !errors.Is(original, transport) || witnessed.Load() != 1 {
		t.Fatalf("original close lost its transport failure or exit: released=%v, error=%v, exits=%d", released, original, witnessed.Load())
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if released, err := realm.close(canceled); !released || !errors.Is(err, original) {
		t.Fatalf("repeated close changed the original conclusion: released=%v, error=%v, original=%v", released, err, original)
	}
}

func TestOriginalDocumentExitCanSettleARefusedClose(t *testing.T) {
	script := filepath.Join(t.TempDir(), "coordinator")
	code := `read -r bootstrap
printf '%s\n' '{"documentInProcess":true}'
read -r request
printf '%s\n' '{"id":1,"error":"runtime needs retry"}'
read -r retry
exit 7
`
	testcheck.NoError(t, os.WriteFile(script, []byte(code), 0o600))
	realm, err := startRealm("/bin/sh", script, candidate{}, browser.Credentials{}, func() error { return nil }, io.Discard)
	testcheck.NoError(t, err)
	testcheck.NoError(t, realm.open(bootstrap{}))
	released, err := realm.close(t.Context())
	if _, ok := errors.AsType[*realmRefusal](err); released || !ok {
		t.Fatalf("live refusal settled the document: released=%v, error=%v", released, err)
	}
	testcheck.NoError(t, realm.input.Close())
	<-realm.exited.Done()
	released, err = realm.close(t.Context())
	if exit, ok := errors.AsType[*exec.ExitError](err); !released || !ok || exit.ExitCode() != 7 {
		t.Fatalf("original process exit did not settle the refused close: released=%v, error=%v", released, err)
	}
}

func TestUnexpectedCoordinatorExitProvesOnlyAnInProcessDocument(t *testing.T) {
	for _, tc := range []struct {
		name     string
		location string
		exitCode int
		released bool
	}{
		{name: "Node document", location: `{"documentInProcess":true}`, exitCode: 7, released: true},
		{name: "finished Node document", location: `{"documentInProcess":true}`, exitCode: 0, released: true},
		{name: "external document", location: `{"documentInProcess":false}`, exitCode: 7, released: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "coordinator")
			code := fmt.Sprintf("read -r bootstrap\nprintf '%%s\\n' '%s'\nexit %d\n", tc.location, tc.exitCode)
			testcheck.NoError(t, os.WriteFile(script, []byte(code), 0o600))
			var witnessed atomic.Bool
			realm, err := startRealm("/bin/sh", script, candidate{}, browser.Credentials{}, func() error {
				witnessed.Store(true)
				return nil
			}, io.Discard)
			testcheck.NoError(t, err)
			testcheck.NoError(t, realm.open(bootstrap{}))
			<-realm.exited.Done()
			released, err := realm.close(t.Context())
			exitCode := 0
			if exit, ok := errors.AsType[*exec.ExitError](err); ok {
				exitCode = exit.ExitCode()
			} else {
				testcheck.NoError(t, err)
			}
			if exitCode != tc.exitCode || released != tc.released || witnessed.Load() != tc.released {
				t.Fatalf("witnessed=%v released=%v err=%v", witnessed.Load(), released, err)
			}
		})
	}
}

type discardedInput struct{ io.Writer }

func (discardedInput) Close() error { return nil }

func TestASlowQueryDoesNotHoldTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		realm := newRealmProcess(candidate{}, browser.Credentials{}, discardedInput{io.Discard}, 0)
		realm.prepared = true
		events := make(chan event, 1)
		d := &development{target: &browserTarget{realm: realm}, emit: func(e event) { events <- e }}
		watching, stop := context.WithCancel(t.Context())
		d.perform(watching, queryCommand)
		stop()
		testcheck.Equal(t, <-events, errorEventOf(context.Canceled), "query of a stopped session")
	})
}

func TestTerminalReloadEventAdmitsCommandsBeforeItsWriterReturns(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	firstRevision := framevalue.Hash([]byte("first revision"))
	nextRevision := framevalue.Hash([]byte("second revision"))
	terminal := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	firstReported := make(chan struct{})
	nextReported := make(chan struct{})
	queryFailure := errors.New("query reached the original Realm")
	realm := unreachableRealm(queryFailure)
	realm.prepared = true
	d := &development{
		host:   host,
		target: &browserTarget{realm: realm},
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
	testcheck.NoError(t, err)
	<-terminal
	defer func() {
		unblock()
		<-firstReported
	}()
	_, err = d.query(t.Context())
	testcheck.ErrorIs(t, err, queryFailure, "terminal event did not admit the query")
	next, err := d.reload(observedReload{revision: nextRevision, run: run}, requestedReload)
	if err != nil || next == first {
		t.Fatalf("terminal event lost the next request: same operation=%v, error=%v", next == first, err)
	}
	unblock()
	<-nextReported
	<-next.reported
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		testcheck.NoError(t, next.waitReported(canceled))
	}
}
