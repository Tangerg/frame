package main

//go:generate go run . -generate ../../authoring/browser/src/contracts.generated.ts
//go:generate node ../../../node_modules/prettier/bin/prettier.cjs --write ../../authoring/browser/src/contracts.generated.ts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	jsonv1 "encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"time"

	browserexample "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

type ActivityView struct {
	Started   int64 `json:"started"`
	Cancelled int64 `json:"cancelled"`
}

var activityHTTP = browser.HTTPOperation{
	Name: "activity", Method: http.MethodGet, Path: "/activity",
	SuccessStatus: http.StatusOK, Output: reflect.TypeFor[ActivityView](),
}

const (
	installationID = frame.InstallationID("author")
	closeTimeout   = 10 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	generate := flag.String("generate", "", "write the TypeScript contracts to this file and exit")
	state := flag.String("state", "", "new directory for the database")
	packagePath := flag.String("package", "", "output directory of the project's build")
	flag.Parse()
	contracts, err := document.NewContracts()
	if err != nil {
		return err
	}
	if *generate != "" {
		return writeContracts(*generate, contracts)
	}
	if *state == "" || *packagePath == "" {
		return errors.New("authorhost: the options -state and -package are necessary")
	}
	author, err := browserauthor.ReadArtifact(context.Background(), *packagePath)
	if err != nil {
		return err
	}
	return serve(*state, contracts, author)
}

func serve(state string, contracts document.Contracts, author browserauthor.Artifact) (returned error) {
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(state, "author.db"), Admission: admission})
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, store.Close()) }()
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	if err != nil {
		return err
	}
	defer func() { returned = errors.Join(returned, closeHost(host)) }()
	published := []frame.Declaration{contracts.Files, contracts.Converters, contracts.Validators}
	for i, contract := range published {
		published[i], err = frame.ParseDeclaration(contract.Ref(), contract.Descriptor())
		if err != nil {
			return err
		}
	}
	if err := host.Register(published...); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	origin := "http://" + listener.Addr().String()
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return author })
	bridge, err := browser.NewBridge(context.Background(), browser.BridgeConfig{Host: host, Source: modules, Points: []frame.ContractRef{contracts.Converters.Ref(), contracts.Validators.Ref()}, PublicConfiguration: func(context.Context, framehost.Setup) ([]byte, error) {
		return jsonv1.Marshal(browserauthor.SourceConfiguration{AssetBase: origin + "/documents/"})
	}})
	if err != nil {
		return err
	}
	if err := host.RegisterDriver(bridge); err != nil {
		return err
	}
	installed, err := host.Install(context.Background(), framehost.InstallationConfig{ID: installationID, Plugin: author.Plugin(), Enabled: true})
	if err != nil {
		return err
	}
	credentials, err := bridge.OpenRealm(context.Background(), rand.Text(), resumeToken())
	if err != nil {
		return err
	}
	release := frame.ReleaseRef{InstallationID: installed.ID, Release: installed.Release}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := jsonv1.NewEncoder(os.Stdout).Encode(browserauthor.Bootstrap{Origin: origin, Credentials: credentials}); err != nil {
		return err
	}
	return browser.ServeWorkbench(ctx, listener, routes(bridge, modules, release, credentials))
}

func closeHost(host framehost.Host) error {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	_, err := host.Close(ctx)
	return err
}

func routes(bridge *browser.Bridge, modules browserauthor.ModuleSource, release frame.ReleaseRef, credentials browser.Credentials) http.Handler {
	var activity activity
	mux := http.NewServeMux()
	mux.Handle(http.MethodPost+" "+browserauthor.ControlPath, bridge.Handler())
	modules.Mount(mux)
	mux.HandleFunc("GET /documents/hello.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, browserexample.SampleDocument())
	})
	mux.HandleFunc("GET /documents/untitled.md", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "A document without a title.\n")
	})
	mux.HandleFunc("GET /documents/wait.md", activity.wait)
	browserauthor.MountRealm(mux, bridge, func() browserauthor.RealmTarget {
		return browserauthor.RealmTarget{Token: credentials.Token, Release: release}
	})
	mux.HandleFunc(activityHTTP.Method+" "+activityHTTP.Path, func(w http.ResponseWriter, r *http.Request) {
		if browserauthor.RequireRealmCredential(w, r, credentials.Token) {
			activity.report(w, r)
		}
	})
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
	_ = jsonv1.NewEncoder(w).Encode(ActivityView{a.started.Load(), a.cancelled.Load()})
}

func writeContracts(path string, contracts document.Contracts) error {
	var output bytes.Buffer
	if err := browser.WriteTypeScriptHTTP(&output, append(browserauthor.RealmOperations(), activityHTTP),
		reflect.TypeFor[document.DocumentRef](), reflect.TypeFor[document.Converted](),
		reflect.TypeFor[document.Diagnostic](), reflect.TypeFor[document.ConverterMetadata](),
		reflect.TypeFor[document.ValidatorMetadata](),
		reflect.TypeFor[browserauthor.SourceConfiguration](), reflect.TypeFor[browserauthor.Bootstrap](),
	); err != nil {
		return err
	}
	refs, err := jsonv1.MarshalIndent(struct {
		Files      frame.ContractRef `json:"files"`
		Converters frame.ContractRef `json:"converters"`
		Validators frame.ContractRef `json:"validators"`
	}{Files: contracts.Files.Ref(), Converters: contracts.Converters.Ref(), Validators: contracts.Validators.Ref()}, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintf(&output, "\nexport const documentContracts = %s as const;\n", refs)
	fmt.Fprintf(&output, "\nexport const controlPath = %q;\nexport const maximumModuleBytes = %d;\n",
		browserauthor.ControlPath, browserauthor.MaxModuleBytes)
	if err := os.WriteFile(path, output.Bytes(), 0o644); err != nil {
		return err
	}
	return browserauthor.WriteRegistrations(filepath.Join(filepath.Dir(path), browserauthor.RegistrationsFile),
		contracts.Files, contracts.Converters, contracts.Validators)
}

func resumeToken() string {
	var secret [32]byte
	_, _ = rand.Read(secret[:])
	return hex.EncodeToString(secret[:])
}
