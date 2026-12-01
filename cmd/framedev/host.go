package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

const assetPath = "/_development/assets/"

type development struct {
	host              framehost.Host
	store             sqlite.Store
	bridge            *browser.Bridge
	process           *processTarget
	build             authorBuild
	toolchain         buildToolchain
	node, realmScript string
	origin            string
	assets            *os.Root
	server            *http.Server
	served            chan struct{}
	serveError        error
	owner             context.Context
	cancel            context.CancelFunc
	emit              func(event)
	mu                sync.Mutex
	operation         *reloadOperation
	realm             *realmProcess
	closing           bool
}

type options struct {
	build             authorBuild
	node, realmScript string
	emit              func(event)
}

func openDevelopment(config options) (_ *development, returned error) {
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(config.build.state, "development.db"), Admission: admission})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, store.Close())
		}
	}()
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store})
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := host.Close(ctx)
			returned = errors.Join(returned, err)
		}
	}()
	points, err := browserauthor.RegisterContracts(filepath.Join(config.build.directory, "src", browserauthor.RegistrationsFile), host)
	if err != nil {
		return nil, err
	}
	assets, err := os.OpenRoot(filepath.Join(config.build.directory, "src", "assets"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	defer func() {
		if returned != nil && assets != nil {
			returned = errors.Join(returned, assets.Close())
		}
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			_ = listener.Close()
		}
	}()
	origin := "http://" + listener.Addr().String()
	d := &development{host: host, store: store, build: config.build, toolchain: config.build.toolchain, node: config.node, realmScript: config.realmScript, origin: origin, assets: assets, emit: config.emit, served: make(chan struct{})}
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return d.currentCandidate().artifact })
	bridge, err := browser.NewBridge(browser.BridgeConfig{Host: host, Store: store, Source: modules, Points: points, PublicConfiguration: func(context.Context, framehost.Setup) ([]byte, error) {
		return json.Marshal(d.sourceConfiguration())
	}})
	if err != nil {
		return nil, err
	}
	if err := host.RegisterDriver(bridge); err != nil {
		return nil, err
	}
	d.bridge = bridge
	d.owner, d.cancel = context.WithCancel(context.Background())
	d.server = &http.Server{Handler: d.routes(modules), ReadHeaderTimeout: 5 * time.Second}
	go func() { d.serveError = d.server.Serve(listener); close(d.served) }()
	return d, nil
}

func (d *development) currentCandidate() candidate {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.realm == nil {
		return candidate{}
	}
	return d.realm.candidate
}

func (d *development) serveClient(w http.ResponseWriter, r *http.Request) {
	original := d.currentCandidate()
	if original.clientDigest.IsZero() || r.URL.Path != original.clientPath() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(original.client)
}

func (d *development) routes(modules browserauthor.ModuleSource) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>Frame Development</title>")
	})
	mux.Handle(http.MethodPost+" "+browserauthor.ControlPath, d.bridge.Handler())
	modules.Mount(mux)
	mux.HandleFunc(http.MethodGet+" "+clientPathPrefix, d.serveClient)
	if d.assets != nil {
		assets := http.StripPrefix(assetPath, http.FileServerFS(d.assets.FS()))
		mux.HandleFunc(http.MethodGet+" "+assetPath, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			assets.ServeHTTP(w, r)
		})
	}
	application := func(next func(http.ResponseWriter, *http.Request, *realmProcess)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			d.mu.Lock()
			realm := d.realm
			d.mu.Unlock()
			if realm == nil || r.Header.Get("Authorization") != "Bearer "+realm.credentials.Token {
				http.Error(w, "application credential required", http.StatusForbidden)
				return
			}
			next(w, r, realm)
		}
	}
	activate := browserauthor.ActivationHTTP()
	mux.HandleFunc(activate.Method+" "+activate.Path, application(func(w http.ResponseWriter, r *http.Request, realm *realmProcess) {
		browserauthor.Activate(w, r, d.host, realm.credentials.Realm.HostRealm(), realm.release())
	}))
	seal := browserauthor.SealHTTP()
	mux.HandleFunc(seal.Method+" "+seal.Path, application(func(w http.ResponseWriter, r *http.Request, realm *realmProcess) {
		browserauthor.Seal(w, r, d.bridge, realm.credentials.Token)
	}))
	return mux
}

func (d *development) sourceConfiguration() browserauthor.SourceConfiguration {
	return browserauthor.SourceConfiguration{AssetBase: d.origin + assetPath}
}

func (d *development) openRealm(candidate candidate) (*realmProcess, error) {
	credentials, err := d.bridge.OpenRealm(d.owner, rand.Text(), rand.Text()+rand.Text())
	if err != nil {
		return nil, err
	}
	realm, err := startRealm(d.node, d.realmScript, candidate, credentials, d.build.diagnostics)
	if err != nil {
		return nil, errors.Join(err, d.bridge.SealRealm(context.Background(), credentials.Token))
	}
	d.mu.Lock()
	d.realm = realm
	d.mu.Unlock()
	return realm, realm.open(bootstrap{
		Bootstrap:           browserauthor.Bootstrap{Origin: d.origin, Credentials: credentials},
		SourceConfiguration: d.sourceConfiguration(),
		ClientPath:          candidate.clientPath(),
	})
}

func (d *development) query(ctx context.Context) (*value.JSON, error) {
	d.mu.Lock()
	if d.closing || (d.operation != nil && !d.operation.complete()) {
		d.mu.Unlock()
		return nil, errors.New("development update is in progress")
	}
	if d.process != nil {
		installation, found := d.host.Installation(installationID)
		d.mu.Unlock()
		if !found {
			return nil, errors.New("no installed development process")
		}
		return d.process.query(ctx, d.host, installation.Unit(processUnit))
	}
	realm := d.realm
	d.mu.Unlock()
	if realm == nil {
		return nil, errors.New("no callable development Realm")
	}
	return realm.request(ctx, queryRealm)
}

func (d *development) close(ctx context.Context) (bool, error) {
	d.mu.Lock()
	d.closing = true
	d.cancel()
	operation := d.operation
	d.mu.Unlock()
	if operation != nil {
		if _, err := operation.wait(ctx); err != nil && ctx.Err() != nil {
			return false, err
		}
	}
	d.mu.Lock()
	realm := d.realm
	d.mu.Unlock()
	var realmErr error
	if realm != nil {
		released, err := realm.close(ctx)
		if !released {
			return false, err
		}
		realmErr = err
	}
	outcome, err := d.host.Close(ctx)
	if !outcome.Released {
		return false, errors.Join(realmErr, err, frame.ErrUnconfirmedRelease)
	}
	if d.process != nil {
		p := d.process
		if runnerErr := p.runner.Close(); runnerErr != nil {
			return false, errors.Join(err, runnerErr)
		}
		<-p.served
		serveErr := p.serveError
		if errors.Is(serveErr, context.Canceled) || errors.Is(serveErr, frame.ErrClosed) {
			serveErr = nil
		}
		if storeErr := d.store.Close(); storeErr != nil {
			return false, errors.Join(err, storeErr)
		}
		return true, errors.Join(err, serveErr, os.RemoveAll(p.runnerDirectory))
	}
	if shutdownErr := d.server.Shutdown(ctx); shutdownErr != nil {
		return false, errors.Join(realmErr, err, shutdownErr)
	}
	<-d.served
	if d.assets != nil {
		err = errors.Join(err, d.assets.Close())
	}
	serveErr := d.serveError
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	if storeErr := d.store.Close(); storeErr != nil {
		return false, errors.Join(realmErr, err, serveErr, storeErr)
	}
	return true, errors.Join(realmErr, err, serveErr)
}

func (d *development) observeReload() (observedReload, error) {
	if d.process != nil {
		return d.process.observeReload()
	}
	return d.build.observeReload()
}
