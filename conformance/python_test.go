//go:build frame_python_interop

package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	framevalue "github.com/Tangerg/frame/value"
)

// This test owns a real child through pipes. It exercises the public protocol
// adapter without replacing the durable runner's independent integration gate.
type pythonExecution struct {
	command *exec.Cmd
	waited  chan struct{}
	waitErr error
}

type pythonChannel struct {
	io.ReadCloser
	io.WriteCloser
}

func (p *pythonChannel) Close() error {
	return errors.Join(p.ReadCloser.Close(), p.WriteCloser.Close())
}

func (e *pythonExecution) close(context.Context) (frame.ReleaseState, error) {
	if e.command.Process == nil {
		return frame.ResourceReleased, nil
	}
	const exitGrace = 5 * time.Second
	timer := time.NewTimer(exitGrace)
	defer timer.Stop()
	var killErr error
	select {
	case <-e.waited:
	case <-timer.C:
		killErr = e.command.Process.Kill()
		if errors.Is(killErr, os.ErrProcessDone) {
			killErr = nil
		}
		<-e.waited
	}
	return frame.ResourceReleased, errors.Join(e.waitErr, killErr)
}

func (e *pythonExecution) start(ctx context.Context) (io.ReadWriteCloser, error) {
	childInput, input, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childInput.Close()
	output, childOutput, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(err, input.Close())
	}
	defer childOutput.Close()
	channel := &pythonChannel{output, input}
	// Cmd.Wait cannot close the conversation's pipes before it reads the last
	// reply. Only the child ends these streams when it exits.
	e.command.Stdin, e.command.Stdout = childInput, childOutput
	if err := frame.ContextError(ctx); err != nil {
		return nil, errors.Join(err, channel.Close())
	}
	if err := e.command.Start(); err != nil {
		return nil, errors.Join(err, channel.Close())
	}
	go func() { e.waitErr = e.command.Wait(); close(e.waited) }()
	return channel, nil
}

type pythonPipeDriver struct {
	executable string
	directory  string
	execution  *pythonExecution
}

func (*pythonPipeDriver) Profile() framehost.Profile { return framehost.LocalProcess }

func (d *pythonPipeDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	command := exec.Command(d.executable, filepath.Join(d.directory, "plugin.py"))
	command.Dir, command.Stderr = d.directory, os.Stderr
	e := &pythonExecution{command: command, waited: make(chan struct{})}
	if _, err := setup.Own(frame.Resource{Name: "installed Python child", Close: e.close}); err != nil {
		return nil, err
	}
	d.execution = e
	return process.Connect(ctx, setup, 1<<20, e.start)
}

type pythonDocumentStore struct {
	calls   atomic.Int32
	scanned atomic.Int32
	started chan struct{}
	stopped chan struct{}
}

func (s *pythonDocumentStore) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Emit) (framevalue.JSON, error) {
	if invocation.Member() != "scan" {
		return framevalue.JSON{}, frame.ErrContractMismatch
	}
	var document string
	if err := invocation.Input().Decode(&document); err != nil {
		return framevalue.JSON{}, err
	}
	s.scanned.Store(0)
	if document == "bad-section" {
		chunk, _ := framevalue.EncodeJSON(1)
		_ = emit(ctx, chunk)
		return framevalue.EncodeJSON(1)
	}
	for _, section := range []string{"<h1>Frame first</h1>", "<h2>Unrelated</h2><h2>Frame second</h2>"} {
		chunk, err := framevalue.EncodeJSON(section)
		if err != nil {
			return framevalue.JSON{}, err
		}
		if err := emit(ctx, chunk); err != nil {
			return framevalue.JSON{}, err
		}
		s.scanned.Add(1)
	}
	return framevalue.EncodeJSON(1)
}

func (s *pythonDocumentStore) Invoke(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
	var input struct {
		Document string `json:"document"`
		Text     string `json:"text"`
	}
	if err := invocation.Input().Decode(&input); err != nil {
		return framevalue.JSON{}, err
	}
	s.calls.Add(1)
	if input.Document == "wait" {
		close(s.started)
		<-ctx.Done()
		close(s.stopped)
		return framevalue.JSON{}, context.Cause(ctx)
	}
	return framevalue.EncodeJSON(struct {
		Document  string `json:"document"`
		Text      string `json:"text"`
		Revision  int    `json:"revision"`
		CommandID string `json:"commandID"`
	}{input.Document, input.Text, 1, invocation.CommandID()})
}

type pythonEnvironment struct {
	host   framehost.Host
	driver *pythonPipeDriver
	store  *pythonDocumentStore
	export framehost.ExportRef
}

func newPythonEnvironment(t testing.TB) *pythonEnvironment {
	t.Helper()
	executable, directory := os.Getenv("FRAME_PYTHON_EXECUTABLE"), os.Getenv("FRAME_PYTHON_EXAMPLE_DIR")
	if executable == "" || directory == "" {
		t.Fatal("run scripts/check-python-sdk.py to test the installed wheel outside the checkout")
	}
	driver := &pythonPipeDriver{executable: executable, directory: directory}
	host, err := framehost.New(t.Context(), framehost.Config{Drivers: []framehost.Driver{driver}})
	if err != nil {
		t.Fatal(err)
	}
	e := &pythonEnvironment{host: host, driver: driver, store: &pythonDocumentStore{started: make(chan struct{}), stopped: make(chan struct{})}}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		outcome, _ := host.Close(ctx)
		if !outcome.Released {
			t.Error("Python Host retained its original process resource")
		}
		if driver.execution != nil && driver.execution.command.Process != nil {
			select {
			case <-driver.execution.waited:
			default:
				t.Error("Host reported release without joining the original child")
			}
		}
	})
	readContract := func(name string) framehost.Contract[frame.Service] {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		capability, err := frame.ParseCapability(data)
		if err != nil {
			t.Fatal(err)
		}
		contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
		if err != nil {
			t.Fatal(err)
		}
		if err := host.Register(contract); err != nil {
			t.Fatal(err)
		}
		return contract
	}
	store, document := readContract("store.json"), readContract("document.json")
	install := func(id string, unit framehost.Unit) framehost.UnitRef {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte(id)), Units: []framehost.Unit{unit}})
		if err != nil {
			t.Fatal(err)
		}
		installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: plugin, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return installed.Unit(unit.Declaration.ID)
	}
	source := install("python-store", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "store", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "documents", Contract: store.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Export("documents", store).Value(frame.Service(e.store))}, nil
	}})
	provider := framehost.ExportRef{InstallationID: source.InstallationID, UnitID: source.UnitID, Release: source.Release, Export: "documents", Contract: store.Ref()}
	worker := install("python-author", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "python-document", Profile: framehost.LocalProcess,
		Imports: []framehost.ImportDeclaration{{Slot: "documents", Contract: store.Ref()}}, Fixed: []framehost.SlotProviders{{Slot: "documents", Providers: []framehost.ExportRef{provider}}},
		Exports: []framehost.ExportDeclaration{{Name: "document", Contract: document.Ref()}}}})
	e.export = framehost.ExportRef{InstallationID: worker.InstallationID, Release: worker.Release, UnitID: worker.UnitID, Export: "document", Contract: document.Ref()}
	return e
}

func (e *pythonEnvironment) withService(t testing.TB, call func(context.Context, frame.Service) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	plan, err := e.host.Plan(ctx, e.export)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := e.host.Admission().OpenScope(ctx, "python-consumer")
	if err != nil {
		t.Fatal(err)
	}
	err = e.host.WithUse(ctx, grant, plan, func(use framehost.Use) error {
		return framehost.BorrowExport[frame.Service](ctx, use, e.export, call)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func pythonInput(t *testing.T, text string) framevalue.JSON {
	t.Helper()
	value, err := framevalue.ParseJSON([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestPythonInstalledPackageQueryCommandCancellation(t *testing.T) {
	e := newPythonEnvironment(t)
	e.withService(t, func(ctx context.Context, service frame.Service) error {
		query, err := frame.NewQueryInvocation("analyze", pythonInput(t, `{"html":"<h1>Caf&#233;</h1><p>Hello <b>Frame</b> 世界</p><script>hidden</script>"}`))
		if err != nil {
			return err
		}
		result, err := service.Invoke(ctx, query)
		if err != nil {
			return err
		}
		var analysis struct {
			Text       string   `json:"text"`
			Characters int      `json:"characters"`
			Words      int      `json:"words"`
			Headings   []string `json:"headings"`
			SHA256     string   `json:"sha256"`
		}
		if err := result.Decode(&analysis); err != nil {
			return err
		}
		if analysis.Text != "Café Hello Frame 世界" || analysis.Words != 4 || analysis.Characters != 19 || len(analysis.Headings) != 1 || analysis.Headings[0] != "Café" {
			return errors.New("Python stdlib document analysis differs from the published query")
		}
		command, err := frame.NewCommandInvocation("original-业务-command", "replace", pythonInput(t, `{"document":"readme","html":"<p>Hello &amp; Frame</p>"}`))
		if err != nil {
			return err
		}
		result, err = service.Invoke(ctx, command)
		if err != nil {
			return err
		}
		expected := pythonInput(t, `{"document":"readme","text":"Hello & Frame","revision":1,"commandID":"original-业务-command"}`)
		if result != expected || e.store.calls.Load() != 1 {
			return errors.New("Python command relay changed input, original identity or call count")
		}
		invalid, _ := frame.NewCommandInvocation("invalid", "replace", pythonInput(t, `{"document":null,"html":"x"}`))
		if _, err := service.Invoke(ctx, invalid); !errors.Is(err, frame.ErrContractMismatch) || e.store.calls.Load() != 1 {
			return errors.New("invalid input dispatched to the business owner")
		}
		wait, _ := frame.NewCommandInvocation("cancel-original", "replace", pythonInput(t, `{"document":"wait","html":"text"}`))
		waiting, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { _, err := service.Invoke(waiting, wait); done <- err }()
		select {
		case <-e.store.started:
		case <-ctx.Done():
			cancel()
			return context.Cause(ctx)
		}
		cancel()
		if err := <-done; !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
			return errors.New("cancellation after Python dispatch lost outcome uncertainty")
		}
		select {
		case <-e.store.stopped:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		_, err = service.Invoke(ctx, query)
		return err
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	outcome, err := e.host.Close(ctx)
	if err != nil || !outcome.Released || e.driver.execution.waitErr != nil {
		t.Fatalf("original Python child did not exit cleanly: %+v, %v", outcome, err)
	}
}

func TestPythonPeerExitRemainsUnknownUntilOriginalWait(t *testing.T) {
	e := newPythonEnvironment(t)
	e.withService(t, func(ctx context.Context, service frame.Service) error {
		wait, _ := frame.NewCommandInvocation("exit-original", "replace", pythonInput(t, `{"document":"wait","html":"text"}`))
		done := make(chan error, 1)
		go func() { _, err := service.Invoke(ctx, wait); done <- err }()
		select {
		case <-e.store.started:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		if err := e.driver.execution.command.Process.Kill(); err != nil {
			return err
		}
		if err := <-done; !errors.Is(err, frame.ErrOutcomeUnknown) {
			return errors.New("lost Python reply became a confirmed refusal")
		}
		if e.store.calls.Load() != 1 {
			return errors.New("Python disconnect replayed its original command")
		}
		<-ctx.Done()
		if cause := context.Cause(ctx); !errors.Is(cause, io.EOF) {
			return fmt.Errorf("original disconnect did not revoke the Use: %w", cause)
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-e.driver.execution.waited:
	case <-ctx.Done():
		t.Fatalf("the original child did not exit: %v", ctx.Err())
	}
}

func TestPythonInstalledPackageRelaysStreamWithBackpressure(t *testing.T) {
	e := newPythonEnvironment(t)
	e.withService(t, func(ctx context.Context, service frame.Service) error {
		stream, ok := service.(frame.StreamingService)
		if !ok {
			return errors.New("installed Python export lost streaming")
		}
		read, err := frame.NewQueryInvocation("headings", pythonInput(t, `{"document":"readme","prefix":"Frame"}`))
		if err != nil {
			return err
		}
		probe, err := frame.NewQueryInvocation("analyze", pythonInput(t, `{"html":"<p>independent</p>"}`))
		if err != nil {
			return err
		}
		var headings []string
		result, err := stream.Stream(ctx, read, func(ctx context.Context, chunk framevalue.JSON) error {
			var heading string
			if err := chunk.Decode(&heading); err != nil {
				return err
			}
			if e.store.scanned.Load() != int32(len(headings)) {
				return errors.New("upstream advanced before the original chunk acknowledgement")
			}
			if _, err := service.Invoke(ctx, probe); err != nil {
				return fmt.Errorf("slow consumer blocked independent calls: %w", err)
			}
			headings = append(headings, heading)
			return nil
		})
		if err != nil || result != pythonInput(t, `{"headings":2,"revision":1}`) || !slices.Equal(headings, []string{"Frame first", "Frame second"}) {
			return fmt.Errorf("Python relay returned %v, chunks %v and error %v", result, headings, err)
		}
		bad, err := frame.NewQueryInvocation("headings", pythonInput(t, `{"document":"bad-section","prefix":""}`))
		if err != nil {
			return err
		}
		if _, err := stream.Stream(ctx, bad, func(context.Context, framevalue.JSON) error {
			t.Error("invalid section reached the reader")
			return nil
		}); !errors.Is(err, frame.ErrOutcomeUnknown) {
			return fmt.Errorf("invalid chunk was replaced by a successful final result: %v", err)
		}
		stopped, cancel := context.WithCancel(ctx)
		defer cancel()
		if _, err := stream.Stream(stopped, read, func(context.Context, framevalue.JSON) error {
			cancel()
			return nil
		}); !errors.Is(err, context.Canceled) || !errors.Is(err, frame.ErrOutcomeUnknown) {
			return fmt.Errorf("cancelled stream lost its conclusion: %v", err)
		}
		_, err = service.Invoke(ctx, probe)
		return err
	})
}
