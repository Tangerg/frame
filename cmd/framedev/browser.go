package main

import (
	"context"
	"crypto/rand"
	jsonv1 "encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const assetPath = "/_development/assets/"

// browserTarget runs the units of a browser project in the page that its Realm
// program opens.
type browserTarget struct {
	build             authorBuild
	node, realmScript string
	bridge            *browser.Bridge
	origin            string
	assets            *os.Root
	server            *http.Server
	served            *operation.Completion[struct{}]

	mu    sync.Mutex
	realm *realmProcess
}

func (b *browserTarget) observeReload() (observedReload, error) {
	revision, err := b.build.observeInputs()
	if err != nil {
		return observedReload{}, err
	}
	return observedReload{revision: revision, run: b.reload}, nil
}

func (b *browserTarget) attach(host framehost.Host) (returned error) {
	points, err := browserauthor.RegisterContracts(filepath.Join(b.build.directory, "src", browserauthor.RegistrationsFile), host)
	if err != nil {
		return err
	}
	b.assets, err = localfile.OpenRoot(filepath.Join(b.build.directory, "src", "assets"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	defer func() {
		if returned != nil && b.assets != nil {
			returned = errors.Join(returned, b.assets.Close())
		}
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() {
		if returned != nil {
			_ = listener.Close()
		}
	}()
	b.origin = "http://" + listener.Addr().String()
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return b.currentCandidate().artifact })
	b.bridge, err = browser.NewBridge(context.Background(), browser.BridgeConfig{Host: host, Source: modules, Points: points, PublicConfiguration: func(context.Context, framehost.Setup) ([]byte, error) {
		return jsonv1.Marshal(b.sourceConfiguration())
	}})
	if err != nil {
		return err
	}
	if err := host.RegisterDriver(b.bridge); err != nil {
		return err
	}
	b.server = browser.NewWorkbenchServer(b.routes(modules))
	b.served = operation.NewCompletion[struct{}]()
	go func() { b.served.Complete(struct{}{}, b.server.Serve(listener)) }()
	return nil
}

func (b *browserTarget) current() *realmProcess {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.realm
}

func (b *browserTarget) replace(realm *realmProcess) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.realm = realm
}

func (b *browserTarget) realms() []*realmProcess {
	realm := b.current()
	if realm == nil {
		return nil
	}
	return []*realmProcess{realm}
}

func (b *browserTarget) currentCandidate() candidate {
	realm := b.current()
	if realm == nil {
		return candidate{}
	}
	return realm.candidate
}

func (b *browserTarget) serveClient(w http.ResponseWriter, r *http.Request) {
	original := b.currentCandidate()
	if original.clientDigest.IsZero() || r.URL.Path != original.clientPath() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(original.client)
}

func (b *browserTarget) routes(modules browserauthor.ModuleSource) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>Frame Development</title>")
	})
	mux.Handle(http.MethodPost+" "+browserauthor.ControlPath, b.bridge.Handler())
	modules.Mount(mux)
	mux.HandleFunc(http.MethodGet+" "+clientPathPrefix, b.serveClient)
	if b.assets != nil {
		assets := http.StripPrefix(assetPath, http.FileServerFS(b.assets.FS()))
		mux.HandleFunc(http.MethodGet+" "+assetPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			assets.ServeHTTP(w, r)
		})
	}
	browserauthor.MountRealm(mux, b.bridge, func() browserauthor.RealmTarget {
		realm := b.current()
		if realm == nil {
			return browserauthor.RealmTarget{}
		}
		return browserauthor.RealmTarget{Token: realm.credentials.Token, Release: realm.release()}
	})
	return mux
}

func (b *browserTarget) sourceConfiguration() browserauthor.SourceConfiguration {
	return browserauthor.SourceConfiguration{AssetBase: b.origin + assetPath}
}

func (b *browserTarget) openRealm(ctx context.Context, candidate candidate) (*realmProcess, error) {
	credentials, err := b.bridge.OpenRealm(ctx, rand.Text(), rand.Text()+rand.Text())
	if err != nil {
		return nil, err
	}
	destroyed := func() error { return b.bridge.DocumentDestroyed(context.Background(), credentials.Realm) }
	realm, err := startRealm(b.node, b.realmScript, candidate, credentials, destroyed, b.build.diagnostics)
	if err != nil {
		return nil, errors.Join(err, destroyed())
	}
	b.replace(realm)
	return realm, realm.open(bootstrap{
		Bootstrap:           browserauthor.Bootstrap{Origin: b.origin, Credentials: credentials},
		SourceConfiguration: b.sourceConfiguration(),
		ClientPath:          candidate.clientPath(),
	})
}

func (b *browserTarget) reload(d *development, op *reloadOperation) (reloadPhase, error) {
	next, err := b.build.build(d.owner)
	if err != nil {
		return buildFailed, err
	}
	release := next.artifact.Release()
	op.mu.Lock()
	op.view.Release = release
	op.view.ClientDigest = next.clientDigest
	op.mu.Unlock()
	expected, oldRealm := op.expected, b.current()
	sameRelease := expected.ID != "" && expected.Release == release
	originals, err := d.installCandidate(op, next.artifact.Plugin())
	if err != nil {
		return commitPhase(err), err
	}
	if sameRelease && expected.Enabled && oldRealm != nil && oldRealm.matches(next) {
		return unchanged, nil
	}
	var originalRealm framehost.RealmID
	var retirementDiagnostic error
	if oldRealm != nil {
		originalRealm = oldRealm.credentials.Realm
		op.mu.Lock()
		op.view.OriginalRealm = originalRealm
		op.mu.Unlock()
		op.report(draining)
		released, err := oldRealm.close(d.owner)
		if !released {
			return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, err)
		}
		retirementDiagnostic = err
		b.replace(nil)
	}
	op.report(retiring)
	for _, original := range originals {
		if err := d.host.WaitInstanceRetired(d.owner, original); err != nil {
			return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, retirementDiagnostic, err)
		}
	}
	if originalRealm != "" {
		for _, observation := range d.host.Observations() {
			if observation.Realm == originalRealm {
				if err := d.host.WaitInstanceRetired(d.owner, observation.ID); err != nil {
					return retirementFailed, errors.Join(frame.ErrUnconfirmedRelease, retirementDiagnostic, err)
				}
			}
		}
	}
	op.report(preparing)
	realm, err := b.openRealm(d.owner, next)
	if err != nil {
		return preparationFailed, errors.Join(retirementDiagnostic, err)
	}
	result, err := realm.request(d.owner, prepareRealm)
	if err != nil {
		return preparationFailed, errors.Join(retirementDiagnostic, err)
	}
	op.mu.Lock()
	op.view.Result = result
	op.mu.Unlock()
	return callable, retirementDiagnostic
}

func (b *browserTarget) query(ctx context.Context, _ framehost.Host) (*framevalue.JSON, error) {
	realm := b.current()
	if realm == nil {
		return nil, errNothingRuns
	}
	return realm.request(ctx, queryRealm)
}

func (b *browserTarget) retire(ctx context.Context) (bool, error) {
	realm := b.current()
	if realm == nil {
		return true, nil
	}
	return realm.close(ctx)
}

func (b *browserTarget) release(ctx context.Context) (bool, error) {
	if err := b.server.Shutdown(ctx); err != nil {
		return false, err
	}
	_, err := b.served.Wait(context.Background())
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	if b.assets != nil {
		err = errors.Join(err, b.assets.Close())
	}
	return true, err
}
