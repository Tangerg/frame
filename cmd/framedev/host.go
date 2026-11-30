package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/examples/document"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

const sampleDocument = "# Public author\nOriginal source.\n"

type development struct {
	host              framehost.Host
	store             sqlite.Store
	bridge            *browser.Bridge
	build             authorBuild
	node, realmScript string
	origin            string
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
	contracts, err := document.NewContracts()
	if err != nil {
		return nil, err
	}
	for _, contract := range []framehost.Declaration{contracts.Files, contracts.Converters, contracts.Validators} {
		if err := host.RegisterDescriptor(contract.Ref(), contract.Descriptor()); err != nil {
			return nil, err
		}
	}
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
	d := &development{host: host, store: store, build: config.build, node: config.node, realmScript: config.realmScript, origin: origin, emit: config.emit, served: make(chan struct{})}
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return d.currentCandidate().artifact })
	bridge, err := browser.NewBridge(browser.BridgeConfig{Host: host, Store: store, Source: modules, Points: []framehost.ContractRef{contracts.Converters.Ref(), contracts.Validators.Ref()}, PublicConfiguration: func(context.Context, framehost.Setup) ([]byte, error) {
		return json.Marshal(browserauthor.SourceConfiguration{DocumentBase: origin + "/documents/"})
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
		_, _ = io.WriteString(w, "<!doctype html><title>Frame Author Preview</title>")
	})
	mux.Handle(http.MethodPost+" "+browserauthor.ControlPath, d.bridge.Handler())
	modules.Mount(mux)
	mux.HandleFunc(http.MethodGet+" "+clientPathPrefix, d.serveClient)
	mux.HandleFunc("GET /documents/hello.md", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, sampleDocument) })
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
		Bootstrap:  browserauthor.Bootstrap{Origin: d.origin, Credentials: credentials},
		ClientPath: candidate.clientPath(),
		Reference:  document.DocumentRef{Path: "hello.md", Revision: value.Hash([]byte(sampleDocument))},
	})
}

func (d *development) query(ctx context.Context) (*preview, error) {
	d.mu.Lock()
	if d.closing || (d.operation != nil && !d.operation.complete()) {
		d.mu.Unlock()
		return nil, errors.New("development update is in progress")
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
	if shutdownErr := d.server.Shutdown(ctx); shutdownErr != nil {
		return false, errors.Join(realmErr, err, shutdownErr)
	}
	<-d.served
	serveErr := d.serveError
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	if storeErr := d.store.Close(); storeErr != nil {
		return false, errors.Join(realmErr, err, serveErr, storeErr)
	}
	return true, errors.Join(realmErr, err, serveErr)
}
