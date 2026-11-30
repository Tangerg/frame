// Command authorhost is the trusted application fixture for the public
// TypeScript author exercise. It uses the real Host and browser control adapter.
package main

//go:generate go run . -generate ../../examples/authoring/browser/src/contracts.generated.ts
//go:generate node ../../node_modules/prettier/bin/prettier.cjs --write ../../examples/authoring/browser/src/contracts.generated.ts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/examples/document"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

type ActivityView struct {
	Started   int64 `json:"started"`
	Cancelled int64 `json:"cancelled"`
}

const activityPath = "/activity"

type moduleSource struct {
	release value.Digest
	digest  value.Digest
}

func (s moduleSource) Module(_ context.Context, binding framehost.UnitBinding) (browser.Artifact, error) {
	if binding.Source.InstallationID != installationID || binding.Source.Release != s.release {
		return browser.Artifact{}, framehost.ErrStaleBinding
	}
	return browser.Artifact{Path: "/plugin.mjs", Digest: s.digest}, nil
}

const (
	installationID    = framehost.InstallationID("author")
	closeTimeout      = 10 * time.Second
	readHeaderTimeout = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	generate := flag.String("generate", "", "write the document contract projection without starting a Host")
	state := flag.String("state", "", "empty, private state directory")
	packagePath := flag.String("package", "", "generated author package declaration")
	modulePath := flag.String("module", "", "built author ESM module")
	flag.Parse()
	contracts, err := document.NewContracts()
	if err != nil {
		return err
	}
	if *generate != "" {
		return writeContracts(*generate, contracts)
	}
	if *state == "" || *packagePath == "" || *modulePath == "" {
		return errors.New("authorhost: state, package and module are required")
	}
	author, err := browserauthor.ReadArtifact(*packagePath, *modulePath)
	if err != nil {
		return err
	}
	return serve(*state, contracts, author)
}

func serve(state string, contracts document.Contracts, author browserauthor.Artifact) (returned error) {
	if err := os.MkdirAll(state, localfile.PrivateDirectoryMode); err != nil {
		return err
	}
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(state, "author.db"), Admission: admission})
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, store.Close()) }()
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store})
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, closeHost(host)) }()
	// The descriptor is the document contract owner. JavaScript objects stay
	// in their native Realm; they are not assigned a Go function type.
	for _, contract := range []framehost.Declaration{contracts.Files, contracts.Converters, contracts.Validators} {
		if err := host.RegisterDescriptor(contract.Ref(), contract.Descriptor()); err != nil {
			return err
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	origin := "http://" + listener.Addr().String()
	bridge, err := browser.NewBridge(browser.BridgeConfig{Host: host, Store: store, Source: moduleSource{release: author.Plugin.Revision(), digest: value.Hash(author.Module)}, Points: []framehost.ContractRef{contracts.Converters.Ref(), contracts.Validators.Ref()}, PublicConfiguration: func(context.Context, framehost.Setup) ([]byte, error) {
		return json.Marshal(browserauthor.SourceConfiguration{DocumentBase: origin + "/documents/"})
	}})
	if err != nil {
		return err
	}
	if err := host.RegisterDriver(bridge); err != nil {
		return err
	}
	if _, err := host.Install(context.Background(), framehost.InstallationConfig{ID: installationID, Plugin: author.Plugin, Enabled: true}); err != nil {
		return err
	}
	credentials, err := bridge.OpenRealm(context.Background(), rand.Text(), resumeToken())
	if err != nil {
		return err
	}
	server := &http.Server{Handler: routes(host, bridge, author, credentials), ReadHeaderTimeout: readHeaderTimeout}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	if err := json.NewEncoder(os.Stdout).Encode(browserauthor.Bootstrap{Origin: origin, Credentials: credentials}); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	closing, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return server.Shutdown(closing)
}

func closeHost(host framehost.Host) error {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	outcome, err := host.Close(ctx)
	if !outcome.Released {
		err = errors.Join(err, frame.ErrUnconfirmedRelease)
	}
	return err
}

func routes(host framehost.Host, bridge *browser.Bridge, author browserauthor.Artifact, credentials browser.Credentials) http.Handler {
	var activity activity
	mux := http.NewServeMux()
	mux.Handle(http.MethodPost+" "+browserauthor.ControlPath, bridge.Handler())
	mux.HandleFunc("GET /plugin.mjs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(author.Module)
	})
	mux.HandleFunc("GET /documents/hello.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "# Public author\nOriginal source.\n")
	})
	mux.HandleFunc("GET /documents/untitled.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "A document without a title.\n")
	})
	mux.HandleFunc("GET /documents/wait.md", activity.wait)
	application := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+credentials.Token {
				http.Error(w, "application credential required", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc(activationHTTP.Method+" "+activationHTTP.Path, application(func(w http.ResponseWriter, r *http.Request) {
		browserauthor.Activate(w, r, host, credentials.Realm.HostRealm(), framehost.ReleaseRef{InstallationID: installationID, Release: author.Plugin.Revision()})
	}))
	mux.HandleFunc(sealRealmHTTP.Method+" "+sealRealmHTTP.Path, application(func(w http.ResponseWriter, r *http.Request) {
		browserauthor.Seal(w, r, bridge, credentials.Token)
	}))
	mux.HandleFunc(activityHTTP.Method+" "+activityHTTP.Path, application(activity.report))
	return mux
}

type activity struct {
	started, cancelled atomic.Int64
}

func (a *activity) wait(w http.ResponseWriter, r *http.Request) {
	a.started.Add(1)
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	<-r.Context().Done()
	a.cancelled.Add(1)
}

func (a *activity) report(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(activityHTTP.SuccessStatus)
	_ = json.NewEncoder(w).Encode(ActivityView{a.started.Load(), a.cancelled.Load()})
}

func writeContracts(path string, contracts document.Contracts) error {
	var output bytes.Buffer
	if err := browser.WriteTypeScriptHTTP(&output, []browser.HTTPOperation{activationHTTP, activityHTTP, sealRealmHTTP},
		reflect.TypeFor[document.Document](), reflect.TypeFor[document.Converted](),
		reflect.TypeFor[document.Diagnostic](), reflect.TypeFor[document.ConverterMetadata](),
		reflect.TypeFor[document.ValidatorMetadata](), reflect.TypeFor[browserauthor.Declaration](),
		reflect.TypeFor[browserauthor.SourceConfiguration](), reflect.TypeFor[browserauthor.Bootstrap](),
	); err != nil {
		return err
	}
	refs, err := json.MarshalIndent(struct {
		Files      framehost.ContractRef `json:"files"`
		Converters framehost.ContractRef `json:"converters"`
		Validators framehost.ContractRef `json:"validators"`
	}{contracts.Files.Ref(), contracts.Converters.Ref(), contracts.Validators.Ref()}, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintf(&output, "\nexport const documentContracts = %s as const;\n", refs)
	fmt.Fprintf(&output, "\nexport const controlPath = %q;\nexport const maximumModuleBytes = %d;\n",
		browserauthor.ControlPath, browserauthor.MaxModuleBytes)
	return localfile.WriteGenerated(path, output.Bytes())
}

func resumeToken() string {
	var secret [32]byte
	_, _ = rand.Read(secret[:])
	return hex.EncodeToString(secret[:])
}
