package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestLaunchRejectsUnrepresentableProgramBeforeReservation(t *testing.T) {
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	program, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	for _, invalid := range []struct{ name, text string }{{"invalid-utf8", "\xff"}, {"NUL", "\x00"}} {
		for _, field := range []string{"argument", "environment", "command", "directory"} {
			t.Run(field+"/"+invalid.name, func(t *testing.T) {
				server, err := Open(Config{Directory: t.TempDir()})
				testcheck.NoError(t, err)
				t.Cleanup(func() { _ = server.Close() })
				testcheck.NoError(t, server.Fence(t.Context(), 1))
				request := LaunchRequest{
					AttemptRef: AttemptRef{AttemptID: "original", Epoch: 1, RunnerID: server.id},
					Command:    executable, ExecutableDigest: value.Hash(program), Configuration: value.Hash(nil),
					Args: []string{"-test.run=^TestRunnerProcessHelper$"},
				}
				switch field {
				case "argument":
					request.Args = append(request.Args, "--", invalid.text)
				case "environment":
					request.Env = []string{"PRIVATE_TOKEN=" + invalid.text}
				case "command":
					request.Command = filepath.Join(t.TempDir(), invalid.text)
				case "directory":
					request.Directory = filepath.Join(t.TempDir(), invalid.text)
				}
				observation, err := server.Launch(t.Context(), request)
				if !errors.Is(err, frame.ErrInvalid) || observation.AttemptID != "" {
					t.Fatalf("invalid program crossed launch admission: %+v, %v", observation, err)
				}
				_, err = server.Inspect(t.Context(), request.AttemptRef)
				testcheck.ErrorIs(t, err, ErrNotFound, "invalid program reserved a durable attempt")
			})
		}
	}
}

func TestControlRequestPreservesProgramTextOrRejectsBeforeWriting(t *testing.T) {
	for _, input := range []struct{ name, text string }{{"invalid-utf8", "\xff"}, {"replacement-rune", "replacement \ufffd"}, {"non-BMP", "unicode \U0001d11e"}} {
		t.Run(input.name, func(t *testing.T) {
			request := launchControlRequest{LaunchRequest{
				AttemptRef: AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"},
				Command:    "/approved/program", Args: []string{input.text}, Env: []string{},
				ExecutableDigest: value.Hash(nil), Configuration: value.Hash(nil),
			}}
			var output bytes.Buffer
			err := writeRequest(&output, request)
			if input.name == "invalid-utf8" {
				if err == nil || output.Len() != 0 {
					t.Fatalf("invalid program text was rewritten and sent: %q, %v", output.String(), err)
				}
				return
			}
			testcheck.NoError(t, err)
			decoded, err := readRequest(bufio.NewReader(&output))
			actual, ok := decoded.(launchControlRequest)
			if err != nil || !ok || len(actual.Args) != 1 || actual.Args[0] != input.text {
				t.Fatalf("valid program text changed on the wire: %+v, %v", actual, err)
			}
		})
	}
}

func TestControlLaunchPreservesExactEnvironmentWithoutSocketTransport(t *testing.T) {
	t.Setenv("FRAME_ENV_TEST_MARKER", "parent")
	for _, input := range []struct {
		name string
		env  []string
		want string
	}{
		{name: "absent"},
		{name: "empty", env: []string{}},
		{name: "unicode", env: []string{"FRAME_ENV_TEST_MARKER=original \ufffd \U0001d11e"}, want: "original \ufffd \U0001d11e"},
	} {
		t.Run(input.name, func(t *testing.T) {
			server, err := Open(Config{Directory: t.TempDir()})
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = server.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			testcheck.NoError(t, server.Fence(ctx, 1))
			request := launchFixture(t, server, "wire-original", 1, t.TempDir())
			request.Args = append(request.Args, "--", "report-environment")
			request.Env = input.env
			host, endpoint := net.Pipe()
			defer host.Close()
			served := make(chan struct{})
			go func() {
				defer close(served)
				defer endpoint.Close()
				server.handle(ctx, endpoint, func() {})
			}()
			testcheck.NoError(t, writeRequest(host, launchControlRequest{request}))
			raw, err := readLine(bufio.NewReader(host))
			testcheck.NoError(t, err)
			response, err := decodeResponse(raw, methodLaunch)
			if err != nil || response == nil || response.(Observation).AttemptRef != request.AttemptRef {
				t.Fatalf("control launch changed the original attempt: %+v, %v", response, err)
			}
			<-served
			server.mu.Lock()
			live := server.processes[request.AttemptID]
			server.mu.Unlock()
			if live != nil {
				select {
				case <-live.done:
				case <-ctx.Done():
					t.Fatal(context.Cause(ctx))
				}
			}
			observation, err := server.Inspect(ctx, request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ExitCode == nil || *observation.ExitCode != 0 {
				t.Fatalf("original child did not complete: %+v, %v", observation, err)
			}
			actual, err := os.ReadFile(filepath.Join(request.Directory, "observed"))
			if err != nil || string(actual) != input.want {
				t.Fatalf("program environment changed: %q, %v", actual, err)
			}
		})
	}
}

func TestLaunchCancellationDuringSnapshotSettlesOriginalAttempt(t *testing.T) {
	ctx, timeout := context.WithTimeout(t.Context(), 10*time.Second)
	defer timeout()
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	image, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	const preparationBytes = 64 << 20
	image = append(image, bytes.Repeat([]byte{0}, preparationBytes)...)
	directory := t.TempDir()
	program := filepath.Join(directory, "slow-snapshot")
	testcheck.NoError(t, os.WriteFile(program, image, 0700))
	config := Config{Directory: filepath.Join(directory, "runner"), MaxExecutableBytes: int64(len(image))}
	server, err := Open(config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	testcheck.NoError(t, server.Fence(ctx, 1))
	identity, err := server.Identity(ctx)
	testcheck.NoError(t, err)
	request := LaunchRequest{
		AttemptRef: AttemptRef{AttemptID: "original-cancelled-launch", Epoch: 1, RunnerID: identity.ID},
		Command:    program, Args: []string{"-test.run=^TestRunnerProcessHelper$"}, ExecutableDigest: value.Hash(image), Configuration: value.Hash(nil),
	}
	cause := errors.New("original launch cancelled while preparing its executable")
	call, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	finished := make(chan struct{})
	observed := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			entries, err := os.ReadDir(config.Directory)
			if err != nil {
				observed <- err
				return
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), executableSnapshotPrefix) {
					cancel(cause)
					observed <- nil
					return
				}
			}
			select {
			case <-finished:
				observed <- errors.New("launch completed before its snapshot was observed")
				return
			case <-ctx.Done():
				observed <- ctx.Err()
				return
			case <-ticker.C:
			}
		}
	}()
	result, err := server.Launch(call, request)
	close(finished)
	testcheck.NoError(t, <-observed)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || result.State != NotCreated || result.PID != 0 || result.ProofID == "" || result.NotDispatched(request) {
		t.Fatalf("cancelled preparation did not settle the original reservation: %+v %v", result, err)
	}
	entries, err := os.ReadDir(config.Directory)
	testcheck.NoError(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), executableSnapshotPrefix) {
			t.Fatalf("cancelled preparation retained snapshot %q", entry.Name())
		}
	}
	if observed, err := server.Inspect(ctx, request.AttemptRef); err != nil || observed.State != NotCreated || observed.ProofID != result.ProofID {
		t.Fatalf("original non-creation evidence changed: %+v %v", observed, err)
	}
	if replay, err := server.Launch(ctx, request); err != nil || replay.State != NotCreated || replay.ProofID != result.ProofID || replay.NotDispatched(request) {
		t.Fatalf("cancelled attempt was recreated: %+v %v", replay, err)
	}
	testcheck.NoError(t, server.Close())
	reopened, err := Open(config)
	testcheck.NoError(t, err)
	defer reopened.Close()
	if replay, err := reopened.Launch(ctx, request); err != nil || replay.State != NotCreated || replay.ProofID != result.ProofID {
		t.Fatalf("restart lost the original cancellation receipt: %+v %v", replay, err)
	}
}

func capacityFixture(t *testing.T) (*Server, LaunchRequest, AttemptRef) {
	t.Helper()
	directory, err := os.MkdirTemp("", "frame-launch-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	server, err := Open(Config{Directory: directory, MaxAttempts: 1})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	testcheck.NoError(t, server.Fence(t.Context(), 1))
	first := launchFixture(t, server, "occupied", 1, t.TempDir())
	_, err = server.Launch(t.Context(), first)
	testcheck.NoError(t, err)
	_, err = server.CloseAttempt(t.Context(), first.AttemptRef)
	testcheck.NoError(t, err)
	request := launchFixture(t, server, "refused", 1, t.TempDir())
	return server, request, first.AttemptRef
}

func TestCapacityRefusalHasAnOriginalDurableReceiptWithoutAnActiveSlot(t *testing.T) {
	server, request, first := capacityFixture(t)
	host, endpoint := net.Pipe()
	t.Cleanup(func() { _ = host.Close() })
	done := make(chan struct{})
	go func() { defer close(done); defer endpoint.Close(); server.handle(t.Context(), endpoint, func() {}) }()
	data, err := encodeRequest(launchControlRequest{request})
	testcheck.NoError(t, err)
	response, dispatch, err := exchangeControl(t.Context(), host, methodLaunch, data)
	if !errors.Is(err, frame.ErrCapacity) || dispatch != controlDispatchUnknown {
		t.Fatalf("wire refusal: %+v %v", response, err)
	}
	<-done
	original, ok := response.(Observation)
	if !ok || original.State != NotCreated || original.AttemptRef != request.AttemptRef || original.ProofID == "" {
		t.Fatalf("missing original non-creation proof: %+v", response)
	}
	if occupied := server.journal.Attempts["occupied"]; len(server.journal.Attempts) != 1 || occupied.Observation.State != Exited || occupied.uncommitted {
		t.Fatal("refusal consumed active capacity")
	}
	occupied, err := server.Inspect(t.Context(), first)
	testcheck.NoError(t, err)
	receipt, err := occupied.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.AcknowledgeExit(t.Context(), receipt))
	if result, err := server.Launch(t.Context(), request); err != nil || result.State != NotCreated || result.ProofID != original.ProofID || result.NotDispatched(request) {
		t.Fatalf("refusal identity was recreated: %+v %v", result, err)
	}
	_, err = os.Stat(filepath.Join(request.Directory, "created"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "refused attempt created a child")
	conflict := request
	conflict.Args = append(conflict.Args, "different")
	_, err = server.Launch(t.Context(), conflict)
	testcheck.ErrorIs(t, err, ErrConflict, "refusal failed to bind original request")
	testcheck.NoError(t, server.Close())
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, replacement.Close()) })
	if result, err := replacement.Launch(t.Context(), request); err != nil || result.State != NotCreated || result.ProofID != original.ProofID {
		t.Fatalf("restart changed refusal: %+v %v", result, err)
	}
}

func TestCapacityRefusalWithUnavailableReceiptStorageRemainsUnknown(t *testing.T) {
	server, request, _ := capacityFixture(t)
	testcheck.NoError(t, os.Symlink("unavailable-receipt-parent", filepath.Join(server.config.Directory, receiptDirectory)))
	defer os.Remove(filepath.Join(server.config.Directory, receiptDirectory))
	result, err := server.Launch(t.Context(), request)
	if !errors.Is(err, ErrUnknown) || !errors.Is(err, frame.ErrCapacity) || result.State != Unknown || result.ProofID != "" || result.NotDispatched(request) {
		t.Fatalf("undurable refusal became release evidence: %+v %v", result, err)
	}
	original := server.journal.Attempts[request.AttemptID].Observation
	identity, err := server.Identity(t.Context())
	if original.State != NotCreated || original.ProofID == "" || err != nil || !identity.Fenced {
		t.Fatal("original refusal owner was lost")
	}
	if observed, err := server.CloseAttempt(t.Context(), request.AttemptRef); !errors.Is(err, ErrUnknown) || observed.ProofID != "" {
		t.Fatalf("storage failure leaked release proof: %+v %v", observed, err)
	}
	testcheck.NoError(t, os.Remove(filepath.Join(server.config.Directory, receiptDirectory)))
	settled, err := server.CloseAttempt(t.Context(), request.AttemptRef)
	if err != nil || settled.State != NotCreated || settled.ProofID != original.ProofID {
		t.Fatalf("restored storage replaced the original refusal: %+v %v", settled, err)
	}
	if occupied := server.journal.Attempts["occupied"]; len(server.journal.Attempts) != 1 || occupied.Observation.State != Exited || occupied.uncommitted {
		t.Fatal("restored refusal retained an active slot")
	}
}

func TestLaunchNonDispatchEvidenceBindsOnlyTheOriginalInvocation(t *testing.T) {
	server, request, _ := capacityFixture(t)
	cause := errors.New("original caller cancelled")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	client, err := NewClient(filepath.Join(server.config.Directory, "missing-socket"))
	testcheck.NoError(t, err)
	for _, authority := range []interface {
		Launch(context.Context, LaunchRequest) (LaunchResult, error)
	}{server, client} {
		result, err := authority.Launch(ctx, request)
		if !result.NotDispatched(request) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("original preflight: %+v %v", result, err)
		}
		changed := request
		changed.Env = []string{"TOKEN=different"}
		if result.NotDispatched(changed) || (LaunchResult{}).NotDispatched(request) {
			t.Fatal("nondispatch proof accepted a different or unknown request")
		}
		result.Observation = Observation{AttemptID: request.AttemptID}
		if result.NotDispatched(request) {
			t.Fatal("contradictory observation retained nondispatch authority")
		}
	}
	oversized := request
	oversized.Args = []string{strings.Repeat("x", maxControlBytes)}
	if result, err := client.Launch(t.Context(), oversized); !result.NotDispatched(oversized) || !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("encoding refusal lost exact nondispatch evidence: %+v %v", result, err)
	}
	if result, err := client.Launch(t.Context(), request); !result.NotDispatched(request) || err == nil {
		t.Fatalf("failed connection lost exact nondispatch evidence: %+v %v", result, err)
	}
}

func TestControlWriteWithoutReplyCannotProveNonDispatch(t *testing.T) {
	_, request, _ := capacityFixture(t)
	host, endpoint := net.Pipe()
	defer host.Close()
	go func() { defer endpoint.Close(); data := make([]byte, 1); _, _ = endpoint.Read(data) }()
	data, err := encodeRequest(launchControlRequest{request})
	testcheck.NoError(t, err)
	response, dispatch, err := exchangeControl(t.Context(), host, methodLaunch, data)
	if err == nil || dispatch != controlDispatchUnknown || response != nil {
		t.Fatalf("partial write became nondispatch: %+v dispatch=%d error=%v", response, dispatch, err)
	}
}

func TestDurableNonCreationReceiptSurvivesAnInterruptedJournalProjection(t *testing.T) {
	server, request, first := capacityFixture(t)
	occupied, err := server.Inspect(t.Context(), first)
	testcheck.NoError(t, err)
	receipt, err := occupied.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.AcknowledgeExit(t.Context(), receipt))
	digest, err := request.durableIdentity()
	testcheck.NoError(t, err)
	server.journal.Attempts[request.AttemptID] = storedAttempt{Observation: Observation{AttemptRef: AttemptRef{AttemptID: request.AttemptID, Epoch: request.Epoch, RunnerID: request.RunnerID}, State: Starting}, RequestDigest: digest}
	testcheck.NoError(t, server.persist())
	restore := interruptJournal(t, server)
	server.mu.Lock()
	result, err := server.failedStart(request.AttemptID, "creation refused", frame.ErrCapacity)
	original := server.journal.Attempts[request.AttemptID].Observation
	server.mu.Unlock()
	if !errors.Is(err, ErrUnknown) || result.ProofID != "" {
		t.Fatalf("journal failure exposed receipt: %+v %v", result, err)
	}
	restore()
	loaded, err := loadJournal(server.directory, server.config.MaxAttempts)
	testcheck.NoError(t, err)
	projection := &Server{config: server.config, directory: server.directory, journal: loaded}
	testcheck.NoError(t, projection.restoreReceipts())
	recovered, found, err := projection.lookupAttempt(request.AttemptID)
	if err != nil || !found || recovered.Observation.State != NotCreated || recovered.Observation.ProofID != original.ProofID {
		t.Fatalf("disk reconstruction lost terminal receipt: %+v %v", recovered, err)
	}
}
