// Command document-indexer runs a zero-export Node plugin under an actual Frame Host.
package main

import (
	"context"
	_ "embed"
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

//go:embed contracts.json
var domain []byte

type definition struct {
	Descriptor frame.CapabilityDescriptor `json:"descriptor"`
}

type fileRead struct {
	Path string `json:"path"`
}
type document struct {
	Path string `json:"path"`
	Text string `json:"text"`
}
type textResult struct {
	Text string `json:"text"`
}
type writeResult struct {
	Saved bool `json:"saved"`
}

const allowedDocument = "guide.md"
const documentText = "Frame indexes this document without an agent."

type documents struct{ indexed chan document }

func bindRead(contract frame.Capability) (frame.Implementation, error) {
	method, _ := contract.Method("read")
	read, err := frame.BindTypedMethod[fileRead, textResult](method)
	if err != nil {
		return frame.Implementation{}, err
	}
	return read.ImplementQuery(func(_ context.Context, request fileRead) (textResult, error) {
		if request.Path != allowedDocument {
			return textResult{}, errors.New("document access denied")
		}
		return textResult{documentText}, nil
	})
}

func (d *documents) bindReplace(contract frame.Capability) (frame.Implementation, error) {
	method, _ := contract.Method("replace")
	replace, err := frame.BindTypedMethod[document, writeResult](method)
	if err != nil {
		return frame.Implementation{}, err
	}
	return replace.ImplementCommand(func(ctx context.Context, _ string, request document) (writeResult, error) {
		if request.Path != allowedDocument {
			return writeResult{}, errors.New("document access denied")
		}
		select {
		case d.indexed <- request:
			return writeResult{true}, nil
		case <-ctx.Done():
			return writeResult{}, frame.ContextError(ctx)
		}
	})
}

func install(ctx context.Context, h framehost.Host, id framehost.InstallationID, revision value.Digest, u framehost.Unit) (framehost.UnitRef, error) {
	plugin, err := framehost.Define(framehost.Definition{Revision: revision, Units: []framehost.Unit{u}})
	if err != nil {
		return framehost.UnitRef{}, err
	}
	_, err = h.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
	return framehost.UnitRef{InstallationID: id, Release: revision, UnitID: u.Declaration.ID}, err
}

func (d *documents) install(ctx context.Context, h framehost.Host, pluginRevision value.Digest) (framehost.UnitRef, error) {
	var definitions map[string]definition
	if err := json.Unmarshal(domain, &definitions); err != nil {
		return framehost.UnitRef{}, err
	}
	const hostID = "documents"
	host := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "services", Profile: framehost.NativeGo}}
	child := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "document-indexer", Profile: framehost.LocalProcess}}
	hostRevision := value.Hash(domain)
	services := []struct {
		slot string
		bind func(frame.Capability) (frame.Implementation, error)
	}{
		{"files", bindRead},
		{"index", d.bindReplace},
	}
	values := []framehost.ExportValue{}
	for _, service := range services {
		slot := service.slot
		spec, exists := definitions[slot]
		if !exists {
			return framehost.UnitRef{}, fmt.Errorf("missing contract for service %q", slot)
		}
		c, err := frame.AdmitCapability(spec.Descriptor)
		if err != nil {
			return framehost.UnitRef{}, err
		}
		member, err := service.bind(c)
		if err != nil {
			return framehost.UnitRef{}, err
		}
		implementation, err := frame.Implement(c, member)
		if err != nil {
			return framehost.UnitRef{}, err
		}
		contract, err := framehost.NewPortableContract[frame.Service]("1", c)
		if err != nil {
			return framehost.UnitRef{}, err
		}
		ref := contract.Ref()
		if err = h.Register(contract); err != nil {
			return framehost.UnitRef{}, err
		}
		output := framehost.Export(slot, contract)
		host.Declaration.Exports = append(host.Declaration.Exports, output.Declaration())
		values = append(values, output.Value(implementation))
		provider := framehost.ExportRef{InstallationID: hostID, Release: hostRevision, UnitID: host.Declaration.ID, Export: slot, Contract: ref}
		child.Declaration.Imports = append(child.Declaration.Imports, framehost.ImportDeclaration{Slot: slot, Contract: ref, Fixed: []framehost.ExportRef{provider}})
	}
	host.Setup = func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return values, nil }
	if _, err := install(ctx, h, hostID, hostRevision, host); err != nil {
		return framehost.UnitRef{}, err
	}
	return install(ctx, h, "indexer", pluginRevision, child)
}

type approvedProgram struct {
	program  managed.Program
	revision value.Digest
}

func (p approvedProgram) Program(_ context.Context, binding framehost.UnitBinding) (managed.Program, error) {
	if binding.Source.Release != p.revision {
		return managed.Program{}, frame.ErrContractMismatch
	}
	return p.program, nil
}

// approveEntry pins the Node executable and the already-read script bytes. This
// example trusts its local workspace, but a later edit cannot change the
// behavior of the release it approved.
func approveEntry(entry string) (approvedProgram, error) {
	entry, err := filepath.Abs(entry)
	if err != nil {
		return approvedProgram{}, err
	}
	plugin, err := os.ReadFile(entry)
	if err != nil {
		return approvedProgram{}, err
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return approvedProgram{}, err
	}
	node, err = filepath.EvalSymlinks(node)
	if err != nil {
		return approvedProgram{}, err
	}
	bin, err := os.ReadFile(node)
	if err != nil {
		return approvedProgram{}, err
	}
	release, err := value.EncodeJSON(struct {
		Entry  string `json:"entry"`
		Domain string `json:"domain"`
	}{string(plugin), string(domain)})
	if err != nil {
		return approvedProgram{}, err
	}
	program := managed.Program{Command: node, ExecutableDigest: value.Hash(bin), Args: []string{"--input-type=module", "--eval", string(plugin)}, Directory: filepath.Dir(entry)}
	return approvedProgram{program, release.Digest()}, nil
}

func run(ctx context.Context, entry string) (answer string, returned error) {
	program, err := approveEntry(entry)
	if err != nil {
		return "", err
	}
	revision := program.revision
	dir, err := os.MkdirTemp("", "frame-docs-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	supervisor, err := managed.OpenLocal(nil)
	if err != nil {
		return "", err
	}
	defer func() { returned = errors.Join(returned, supervisor.Close(context.Background())) }()
	gate := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(dir, "state.db"), Admission: gate})
	if err != nil {
		return "", err
	}
	defer func() { returned = errors.Join(returned, store.Close()) }()
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	if err != nil {
		return "", err
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_, err := host.Close(closing)
		returned = errors.Join(returned, err)
	}()
	driver, err := managed.New(managed.Config{Supervisor: supervisor, Host: host, Source: program, CloseTimeout: closeTimeout, MaxFrameBytes: process.MaxFrameBytes()})
	if err != nil {
		return "", err
	}
	if err := host.RegisterDriver(driver); err != nil {
		return "", err
	}
	documents := &documents{indexed: make(chan document, 1)}
	root, err := documents.install(ctx, host, revision)
	if err != nil {
		return "", err
	}
	grant, err := gate.OpenScope(ctx, "document/"+allowedDocument)
	if err != nil {
		return "", err
	}
	running, err := host.StartUnit(ctx, grant, root)
	if err != nil {
		return "", err
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		returned = errors.Join(returned, running.Stop(closing))
	}()
	select {
	case doc := <-documents.indexed:
		if doc.Text != documentText {
			return "", errors.New("index received unexpected document text")
		}
		answer = doc.Text
	case <-ctx.Done():
		return "", frame.ContextError(ctx)
	}
	return answer, nil
}

const (
	closeTimeout    = 5 * time.Second
	shutdownTimeout = 10 * time.Second
	runTimeout      = 30 * time.Second
)

func main() {
	entry := flag.String("entry", "examples/document-indexer/index.mjs", "trusted Node plugin entry")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	text, err := run(ctx, *entry)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(text)
}
