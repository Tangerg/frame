package runner

import (
	"bufio"
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestLaunchRejectsUnrepresentableProgramBeforeReservation(t *testing.T) {
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	program, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	const invalidUTF8, nul = "\xff", "\x00"
	for _, test := range []struct{ field, text string }{
		{"argument", invalidUTF8},
		{"environment", nul},
		{"command", invalidUTF8},
		{"directory", nul},
	} {
		field, text := test.field, test.text
		t.Run(fmt.Sprintf("%s/%q", field, text), func(t *testing.T) {
			server, err := Open(Config{Directory: t.TempDir()})
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = server.Close() })
			testcheck.NoError(t, server.Fence(t.Context(), 1))
			request := LaunchRequest{
				AttemptRef: AttemptRef{AttemptID: "original", Epoch: 1, RunnerID: server.id},
				Command:    executable, ExecutableDigest: framevalue.Hash(program), Configuration: framevalue.Hash(nil),
				Args: []string{"-test.run=^TestRunnerProcessHelper$"},
			}
			switch field {
			case "argument":
				request.Args = append(request.Args, "--", text)
			case "environment":
				request.Env = []string{"PRIVATE_TOKEN=" + text}
			case "command":
				request.Command = filepath.Join(t.TempDir(), text)
			case "directory":
				request.Directory = filepath.Join(t.TempDir(), text)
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

func TestControlRequestPreservesProgramTextOrRejectsBeforeWriting(t *testing.T) {
	for _, input := range []struct{ name, text string }{{"invalid-utf8", "\xff"}, {"replacement-rune", "replacement \ufffd"}, {"non-BMP", "unicode \U0001d11e"}} {
		t.Run(input.name, func(t *testing.T) {
			request := controlLaunchFixture(t, input.text)
			wire, err := launchMethod.encode(request)
			if input.name == "invalid-utf8" {
				testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid program text")
				return
			}
			testcheck.NoError(t, err)
			actual, err := decodeControl[controlRequest[LaunchRequest]](wire)
			if err != nil || !slices.Equal(actual.Params.Args, request.Args) {
				t.Fatalf("valid program text changed on the wire: %+v, %v", actual, err)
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
	testcheck.NoError(t, os.WriteFile(program, image, 0o700))
	config := Config{Directory: filepath.Join(directory, "runner"), MaxExecutableBytes: int64(len(image))}
	server, err := Open(config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	testcheck.NoError(t, server.Fence(ctx, 1))
	identity, err := server.Identity(ctx)
	testcheck.NoError(t, err)
	request := LaunchRequest{
		AttemptRef: AttemptRef{AttemptID: "original-cancelled-launch", Epoch: 1, RunnerID: identity},
		Command:    program, Args: []string{"-test.run=^TestRunnerProcessHelper$"}, ExecutableDigest: framevalue.Hash(image), Configuration: framevalue.Hash(nil),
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
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || result.State != NotCreated || result.PID != 0 || result.ProofID == "" {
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
	if replay, err := server.Launch(ctx, request); err != nil || replay.State != NotCreated || replay.ProofID != result.ProofID {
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
	original, err := decodeReply[Observation]([]byte(handled(t, server, encoded(t, launchMethod, request))))
	if !errors.Is(err, frame.ErrCapacity) || original.State != NotCreated || original.AttemptRef != request.AttemptRef || original.ProofID == "" {
		t.Fatalf("missing original non-creation proof: %+v %v", original, err)
	}
	if occupied := server.journal.Attempts["occupied"]; len(server.journal.Attempts) != 1 || occupied.Observation.State != Exited || occupied.uncommitted {
		t.Fatal("refusal consumed active capacity")
	}
	occupied, err := server.Inspect(t.Context(), first)
	testcheck.NoError(t, err)
	receipt, err := occupied.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.AcknowledgeExit(t.Context(), receipt))
	if result, err := server.Launch(t.Context(), request); err != nil || result.State != NotCreated || result.ProofID != original.ProofID {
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

func assertStartsNothing(t *testing.T, server *Server, request LaunchRequest) {
	t.Helper()
	request.AttemptID = "another-attempt"
	_, err := server.Launch(t.Context(), request)
	testcheck.ErrorIs(t, err, ErrFenced, "launch in an epoch that lost a record")
}

func TestCapacityRefusalWithUnavailableReceiptStorageRemainsUnknown(t *testing.T) {
	server, request, _ := capacityFixture(t)
	testcheck.NoError(t, os.Symlink("unavailable-receipt-parent", filepath.Join(server.config.Directory, receiptDirectory)))
	defer os.Remove(filepath.Join(server.config.Directory, receiptDirectory))
	result, err := server.Launch(t.Context(), request)
	if !errors.Is(err, ErrUnknown) || !errors.Is(err, frame.ErrCapacity) || result.State != Unknown || result.ProofID != "" {
		t.Fatalf("undurable refusal became release evidence: %+v %v", result, err)
	}
	original := server.journal.Attempts[request.AttemptID].Observation
	if original.State != NotCreated || original.ProofID == "" {
		t.Fatal("original refusal owner was lost")
	}
	assertStartsNothing(t, server, request)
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

func TestOnlyAnUnwrittenRequestIsNotDispatched(t *testing.T) {
	_, request, _ := capacityFixture(t)
	client, err := NewClient(filepath.Join(listenerDirectory(t), "missing-socket"))
	testcheck.NoError(t, err)
	_, err = client.Launch(t.Context(), request)
	testcheck.ErrorIs(t, err, ErrNotDispatched, "failed connection")
	cause := errors.New("original caller cancelled")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	if _, err := client.Launch(ctx, request); !errors.Is(err, ErrNotDispatched) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Fatalf("cancelled launch: %v", err)
	}
	host, endpoint := net.Pipe()
	defer host.Close()
	go func() { defer endpoint.Close(); data := make([]byte, 1); _, _ = endpoint.Read(data) }()
	_, err = newControlConnection(host).exchange(t.Context(), encoded(t, launchMethod, request))
	if err == nil || errors.Is(err, ErrNotDispatched) {
		t.Fatalf("partial write became nondispatch: %v", err)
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
	server.mu.Lock()
	server.journal.Attempts[request.AttemptID] = storedAttempt{Observation: Observation{AttemptRef: AttemptRef{AttemptID: request.AttemptID, Epoch: request.Epoch, RunnerID: request.RunnerID}, State: Starting}, RequestDigest: digest}
	err = server.persistLocked()
	server.mu.Unlock()
	testcheck.NoError(t, err)
	restore := interruptJournal(t, server)
	server.mu.Lock()
	result, err := server.failedStartLocked(request.AttemptID, frame.ErrCapacity)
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
	recovered, found, err := projection.lookupAttemptLocked(request.AttemptID)
	if err != nil || !found || recovered.Observation.State != NotCreated || recovered.Observation.ProofID != original.ProofID {
		t.Fatalf("disk reconstruction lost terminal receipt: %+v %v", recovered, err)
	}
}

func TestExitStaysOutstandingUntilItsReceiptIsStored(t *testing.T) {
	server, _, ref := capacityFixture(t)
	exit, err := server.Inspect(t.Context(), ref)
	testcheck.NoError(t, err)
	receipt, err := exit.ExitReceipt()
	testcheck.NoError(t, err)
	receipts := filepath.Join(server.config.Directory, receiptDirectory)
	testcheck.NoError(t, os.WriteFile(receipts, nil, 0o600))
	testcheck.Error(t, server.AcknowledgeExit(t.Context(), receipt), "acknowledged without a receipt")
	if retained, err := server.Inspect(t.Context(), ref); err != nil || retained.ProofID != exit.ProofID {
		t.Fatalf("failed handoff lost the original exit: %+v %v", retained, err)
	}
	testcheck.NoError(t, os.Remove(receipts))
	testcheck.NoError(t, server.AcknowledgeExit(t.Context(), receipt))
}

func TestARefusedStopDoesNotSpareTheOtherChildren(t *testing.T) {
	server := openListenerServer(t, t.TempDir())
	refusal := errors.New("stop was refused")
	stops := 0
	for _, id := range []string{"first", "second"} {
		_, input := io.Pipe()
		server.processes[id] = &process{stdin: input, kill: func() error { stops++; return refusal }}
	}
	testcheck.ErrorIs(t, server.Close(), refusal, "shutdown hid a refused stop")
	testcheck.Equal(t, stops, 2, "children asked to stop")
	clear(server.processes)
}

func TestShutdownRequestsEveryChildBeforeJoiningExit(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	ids := []string{"first-child", "second-child"}
	requested := make(chan string, len(ids))
	var terminate []func() error
	exitChildren := sync.OnceFunc(func() {
		for _, stop := range terminate {
			testcheck.Check(t, stop())
		}
	})
	defer exitChildren()
	for _, id := range ids {
		request := launchFixture(t, client, id, 1, t.TempDir())
		for i, entry := range request.Env {
			if strings.HasPrefix(entry, "FRAME_RUNNER_HELPER=") {
				request.Env[i] = "FRAME_RUNNER_HELPER=wait-for-kill"
			}
		}
		_, err := client.Launch(ctx, request)
		testcheck.NoError(t, err)
		server.mu.Lock()
		live := server.processes[id]
		terminate = append(terminate, live.kill)
		live.kill = func() error {
			requested <- id
			return nil
		}
		server.mu.Unlock()
	}
	closed := make(chan error, 1)
	go func() { closed <- server.Close() }()
	observing, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var requests []string
	for range ids {
		select {
		case id := <-requested:
			requests = append(requests, id)
		case <-observing.Done():
			t.Fatal("shutdown waited for one child before stopping its sibling")
		}
	}
	slices.Sort(requests)
	if !slices.Equal(requests, ids) {
		t.Fatalf("shutdown requested %v, want %v", requests, ids)
	}
	select {
	case err := <-closed:
		t.Fatalf("shutdown returned before the original children exited: %v", err)
	default:
	}
	exitChildren()
	select {
	case err := <-closed:
		testcheck.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("shutdown did not join the original children")
	}
}

func TestFailedKillRetainsOriginalCloseAndAuthority(t *testing.T) {
	for _, closeServer := range []bool{false, true} {
		name := "attempt"
		if closeServer {
			name = "server"
		}
		t.Run(name, func(t *testing.T) {
			server, client, ctx := serveFixture(t)
			testcheck.NoError(t, client.Fence(ctx, 1))
			request := launchFixture(t, client, "original-kill", 1, t.TempDir())
			for i, entry := range request.Env {
				if strings.HasPrefix(entry, "FRAME_RUNNER_HELPER=") {
					request.Env[i] = "FRAME_RUNNER_HELPER=wait-for-kill"
				}
			}
			_, err := client.Launch(ctx, request)
			testcheck.NoError(t, err)
			stream, err := client.Attach(ctx, request.AttemptRef)
			testcheck.NoError(t, err)
			defer stream.Close()
			if ready, err := bufio.NewReader(stream).ReadString('\n'); err != nil || ready != "ready\n" {
				t.Fatalf("original child was not ready: %q %v", ready, err)
			}
			failure := errors.New("original kill was rejected")
			var signals atomic.Int32
			server.mu.Lock()
			live := server.processes[request.AttemptID]
			originalKill := live.kill
			live.kill = func() error {
				if signals.Add(1) == 1 {
					return failure
				}
				return originalKill()
			}
			server.mu.Unlock()
			closeOriginal := func() error {
				if closeServer {
					return server.Close()
				}
				_, err := server.CloseAttempt(ctx, request.AttemptRef)
				return err
			}
			testcheck.ErrorIs(t, closeOriginal(), failure, "original failed signal was hidden")
			if replacement, err := Open(server.config); err == nil {
				_ = replacement.Close()
				t.Fatal("failed termination relinquished the original authority")
			}
			select {
			case <-live.done:
				t.Fatal("failed signal fabricated original exit")
			default:
			}
			testcheck.ErrorIs(t, closeOriginal(), nil, "original close could not advance after a rejected signal")
			if signals.Load() != 2 {
				t.Fatalf("close did not advance its original OS handle: signals=%d", signals.Load())
			}
			observation, err := server.Inspect(context.Background(), request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ProofID == "" {
				t.Fatalf("original Wait did not provide exit evidence: %+v %v", observation, err)
			}
			testcheck.NoError(t, server.Close())
			replacement, err := Open(server.config)
			testcheck.ErrorIs(t, err, nil, "confirmed original release retained authority")
			testcheck.NoError(t, replacement.Close())
		})
	}
}

func TestCloseAttemptPreservesWaitCancellationAndCompletedExit(t *testing.T) {
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	testcheck.NoError(t, server.Fence(ctx, 1))
	request := launchFixture(t, server, "cancel-wait", 1, t.TempDir())
	for i, entry := range request.Env {
		if strings.HasPrefix(entry, "FRAME_RUNNER_HELPER=") {
			request.Env[i] = "FRAME_RUNNER_HELPER=wait-for-kill"
		}
	}
	_, err = server.Launch(ctx, request)
	testcheck.NoError(t, err)
	server.mu.Lock()
	live := server.processes[request.AttemptID]
	originalKill := live.kill
	server.mu.Unlock()
	defer func() { _ = originalKill() }()
	if ready, err := bufio.NewReader(live.stdout).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("original child readiness: %q %v", ready, err)
	}
	server.mu.Lock()
	live.kill = func() error { return nil }
	server.mu.Unlock()
	cause := errors.New("caller stopped waiting for original child")
	canceled, stop := context.WithCancelCause(ctx)
	stop(cause)
	expired, stopDeadline := context.WithTimeoutCause(ctx, 0, cause)
	defer stopDeadline()
	waits := []struct {
		ctx      context.Context
		category error
	}{{canceled, context.Canceled}, {expired, context.DeadlineExceeded}}
	for _, wait := range waits {
		t.Run(wait.category.Error(), func(t *testing.T) {
			observation, err := server.CloseAttempt(wait.ctx, request.AttemptRef)
			if !errors.Is(err, wait.category) || !errors.Is(err, cause) || observation.State != Running {
				t.Fatalf("pending original Wait lost cancellation: %+v, %v", observation, err)
			}
			if _, err := server.Launch(wait.ctx, request); !errors.Is(err, wait.category) || !errors.Is(err, cause) {
				t.Fatalf("pre-dispatch launch lost cancellation: %v", err)
			}
		})
	}
	testcheck.NoError(t, originalKill())
	testcheck.Await(t, ctx, live.done, "original child Wait did not finish")
	proofID := ""
	for _, wait := range waits {
		observation, err := server.CloseAttempt(wait.ctx, request.AttemptRef)
		if err != nil || observation.State != Exited || observation.ProofID == "" {
			t.Fatalf("completed Wait lost its terminal proof to cancellation: %+v, %v", observation, err)
		}
		if proofID != "" && observation.ProofID != proofID {
			t.Fatalf("repeated close changed original exit proof: %q != %q", observation.ProofID, proofID)
		}
		proofID = observation.ProofID
	}
}

type cancellationControlConnection struct {
	net.Conn
	onWrite  func()
	onRead   func()
	onAnswer func()
}

func (c cancellationControlConnection) Write(data []byte) (int, error) {
	if c.onWrite != nil {
		c.onWrite()
	}
	return c.Conn.Write(data)
}

func (c cancellationControlConnection) Read(data []byte) (int, error) {
	if c.onRead != nil {
		c.onRead()
	}
	n, err := c.Conn.Read(data)
	if c.onAnswer != nil {
		c.onAnswer()
	}
	return n, err
}

func TestControlExchangePreservesCancellationAtIOBoundaries(t *testing.T) {
	request := encoded(t, identityMethod, noParameters{})
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, stage := range []string{"before-write", "write", "read", "answered"} {
			t.Run(category.Error()+"/"+stage, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					cause := errors.New("caller stopped waiting for runner control")
					var ctx context.Context
					var trigger, cleanup func()
					if category == context.Canceled {
						var cancel context.CancelCauseFunc
						ctx, cancel = context.WithCancelCause(t.Context())
						trigger = func() { cancel(cause) }
						cleanup = func() { cancel(nil) }
					} else {
						duration := time.Second
						if stage == "before-write" {
							duration = 0
						}
						ctx, cleanup = context.WithTimeoutCause(t.Context(), duration, cause)
						trigger = func() {}
					}
					defer cleanup()
					client, peer := net.Pipe()
					defer client.Close()
					defer peer.Close()
					connection := cancellationControlConnection{Conn: client}
					var peerRead chan error
					switch stage {
					case "before-write":
						trigger()
					case "write":
						connection.onWrite = trigger
					case "read":
						connection.onRead = trigger
						peerRead = make(chan error, 1)
						go func() {
							_, err := bufio.NewReader(peer).ReadString('\n')
							peerRead <- err
						}()
					case "answered":
						connection.onAnswer = func() {
							trigger()
							<-ctx.Done()
							synctest.Wait()
						}
						go func() {
							if _, err := bufio.NewReader(peer).ReadString('\n'); err == nil {
								_, _ = io.WriteString(peer, "{\"result\":\"runner\"}\n")
							}
						}()
					}
					_, err := newControlConnection(connection).exchange(ctx, request)
					if !errors.Is(err, category) || !errors.Is(err, cause) {
						t.Fatalf("control exchange lost cancellation category or cause: %v", err)
					}
					testcheck.Equal(t, errors.Is(err, ErrNotDispatched), stage == "before-write", "only an unsent request is certainly not dispatched")
					testcheck.Equal(t, errors.Is(err, io.ErrClosedPipe), stage == "write" || stage == "read", "interrupted I/O keeps its error")
					if peerRead != nil {
						testcheck.ErrorIs(t, <-peerRead, nil, "read cancellation happened before request delivery")
					}
				})
			})
		}
	}
}

func interruptJournal(t *testing.T, server *Server) func() {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	path := filepath.Join(server.config.Directory, "attempts.json")
	original := path + ".original"
	testcheck.NoError(t, os.Rename(path, original))
	if err := os.Mkdir(path, 0o700); err != nil {
		_ = os.Rename(original, path)
		t.Fatal(err)
	}
	restore := sync.OnceFunc(func() {
		server.mu.Lock()
		defer server.mu.Unlock()
		if err := os.Remove(path); err != nil {
			t.Error(err)
			return
		}
		testcheck.Check(t, os.Rename(original, path))
	})
	t.Cleanup(restore)
	return restore
}

func TestUnconfirmedFenceRetriesTheSameEpoch(t *testing.T) {
	server, client, ctx := serveFixture(t)
	const previousEpoch, nextEpoch = 1, 2
	testcheck.NoError(t, client.Fence(ctx, previousEpoch))
	identity, err := client.Identity(ctx)
	testcheck.NoError(t, err)
	missing := AttemptRef{AttemptID: "never-dispatched", Epoch: previousEpoch, RunnerID: identity}
	restore := interruptJournal(t, server)
	testcheck.Error(t, client.Fence(ctx, nextEpoch), "unconfirmed journal write advanced the creation fence")
	testcheck.ErrorIs(t, client.Fence(ctx, previousEpoch), ErrFenced, "unconfirmed fence reopened the previous epoch")
	_, err = client.ProveAbsent(ctx, missing)
	testcheck.ErrorIs(t, err, ErrUnknown, "unconfirmed fence proved absence")
	restore()
	testcheck.ErrorIs(t, client.Fence(ctx, nextEpoch), nil, "original fence did not resume after storage recovered")
	proof, err := client.ProveAbsent(ctx, missing)
	if err != nil || proof != (AbsenceProof{AttemptRef: missing, FenceEpoch: nextEpoch}) {
		t.Fatalf("resumed fence did not prove absence: %+v %v", proof, err)
	}
	committed, err := loadJournal(server.directory, server.config.MaxAttempts)
	if err != nil || committed.Epoch != nextEpoch {
		t.Fatalf("resumed fence did not persist its epoch: %d %v", committed.Epoch, err)
	}
}

func TestWaitEvidenceSurvivesJournalFailureAndCompletesHandoff(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "recover-original-wait", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	stream, err := client.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = stream.Close() })
	_, err = io.WriteString(stream, "ready\n")
	testcheck.NoError(t, err)
	if ready, err := bufio.NewReader(stream).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("original child readiness: %q %v", ready, err)
	}
	server.mu.Lock()
	live := server.processes[request.AttemptID]
	server.mu.Unlock()
	restore := interruptJournal(t, server)
	first, err := server.CloseAttempt(ctx, request.AttemptRef)
	if !errors.Is(err, ErrUnknown) || first.State != Unknown || first.ProofID != "" || first.ExitCode != nil {
		t.Fatalf("uncommitted exit exposed proof: %+v %v", first, err)
	}
	<-live.done
	if live.command.ProcessState == nil {
		t.Fatal("original Wait has not observed exit")
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	server.mu.Unlock()
	if original.State != Exited || original.ProofID == "" || original.ExitCode == nil {
		t.Fatalf("original Wait fact was lost: %+v", original)
	}
	uncommitted, err := original.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, client.AcknowledgeExit(ctx, uncommitted), ErrUnknown, "acknowledgement released an uncommitted exit")
	if observed, err := client.Inspect(ctx, request.AttemptRef); !errors.Is(err, ErrUnknown) || observed.ProofID != "" || observed.ExitCode != nil {
		t.Fatalf("inspection exposed uncommitted evidence: %+v %v", observed, err)
	}
	restore()
	settled, err := client.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || settled.State != Exited || settled.ProofID != original.ProofID || settled.ExitCode == nil || *settled.ExitCode != *original.ExitCode {
		t.Fatalf("storage recovery changed original Wait: %+v %v", settled, err)
	}
	assertStartsNothing(t, server, request)
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: settled.AttemptID, Epoch: settled.Epoch, RunnerID: settled.RunnerID}, ProofID: settled.ProofID, State: settled.State}
	testcheck.ErrorIs(t, client.AcknowledgeExit(ctx, receipt), nil, "creation fence prevented original exit handoff")
	if replayed, err := client.Launch(ctx, request); err != nil || replayed.ProofID != original.ProofID {
		t.Fatalf("replay did not retain original evidence: %+v %v", replayed, err)
	}
	count, err := os.ReadFile(filepath.Join(request.Directory, "created"))
	if err != nil || string(count) != request.Command+"\n" {
		t.Fatalf("evidence recovery recreated the child: %q %v", count, err)
	}
	testcheck.NoError(t, server.Close())
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if persisted, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || persisted.ProofID != original.ProofID {
		t.Fatalf("restart lost original receipt: %+v %v", persisted, err)
	}
}

func TestCloseRetainsAuthorityUntilOriginalWaitIsDurable(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "close-with-pending-evidence", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	restore := interruptJournal(t, server)
	testcheck.ErrorIs(t, server.Close(), ErrUnknown, "uncommitted Wait completed shutdown")
	if replacement, err := Open(server.config); err == nil {
		_ = replacement.Close()
		t.Fatal("uncommitted Wait abandoned its original authority")
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	server.mu.Unlock()
	if original.State != Exited || original.ProofID == "" {
		t.Fatalf("shutdown lost original Wait: %+v", original)
	}
	restore()
	testcheck.ErrorIs(t, server.Close(), nil, "shutdown could not commit the original Wait")
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if observation, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || observation.State != Exited || observation.ProofID != original.ProofID {
		t.Fatalf("replacement changed the original proof: %+v %v", observation, err)
	}
}

func TestCompletedServerCloseSurvivesObserverCancellation(t *testing.T) {
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.Close())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		testcheck.NoError(t, server.CloseContext(ctx))
	}
}

func TestFirstCanceledServerCloseJoinsOriginalChild(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "canceled-close", 1, t.TempDir())
	request.Env[0] = "FRAME_RUNNER_HELPER=wait-for-kill"
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	stream, err := client.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	defer stream.Close()
	if ready, err := bufio.NewReader(stream).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("original child was not ready: %q %v", ready, err)
	}
	server.mu.Lock()
	exited := server.processes[request.AttemptID].done
	server.mu.Unlock()
	abandoned, abandon := context.WithCancel(ctx)
	abandon()
	workers := runtime.GOMAXPROCS(1)
	err = server.CloseContext(abandoned)
	runtime.GOMAXPROCS(workers)
	if err != nil {
		testcheck.ErrorIs(t, err, context.Canceled, "interrupted shutdown observation")
	}
	wait, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	testcheck.Await(t, wait, exited, "first close must stop the original child without another close")
	testcheck.NoError(t, server.CloseContext(ctx))
	observation, err := server.Inspect(ctx, request.AttemptRef)
	if err != nil || observation.State != Exited || observation.ProofID == "" {
		t.Fatalf("original Wait did not provide exit evidence: %+v %v", observation, err)
	}
}

func TestReservationFailureRetainsOriginalNonCreationEvidence(t *testing.T) {
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	ctx := t.Context()
	testcheck.NoError(t, server.Fence(ctx, 1))
	request := launchFixture(t, server, "failed-reservation", 1, t.TempDir())
	restore := interruptJournal(t, server)
	initial, err := server.Launch(ctx, request)
	if !errors.Is(err, ErrUnknown) || initial.State != Unknown || initial.ProofID != "" {
		t.Fatalf("uncommitted non-creation exposed proof: %+v %v", initial, err)
	}
	server.mu.Lock()
	original := server.journal.Attempts[request.AttemptID].Observation.clone()
	live := len(server.processes)
	server.mu.Unlock()
	if original.State != NotCreated || original.ProofID == "" || original.ExitCode != nil || live != 0 {
		t.Fatalf("reservation failure lost its non-creation fact: %+v, live=%d", original, live)
	}
	testcheck.ErrorIs(t, server.Close(), ErrUnknown, "uncommitted non-creation completed shutdown")
	if replacement, err := Open(server.config); err == nil {
		_ = replacement.Close()
		t.Fatal("uncommitted non-creation abandoned its original authority")
	}
	restore()
	settled, err := server.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || settled.State != NotCreated || settled.ProofID != original.ProofID || settled.ExitCode != nil {
		t.Fatalf("storage recovery changed original non-creation evidence: %+v %v", settled, err)
	}
	if replayed, err := server.Launch(ctx, request); err != nil || replayed.ProofID != original.ProofID {
		t.Fatalf("replay changed the refused start: %+v %v", replayed, err)
	}
	testcheck.Equal(t, len(executableSnapshots(t, server)), 0, "failed reservation reached executable preparation")
	_, err = os.Stat(filepath.Join(request.Directory, "created"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "failed reservation created a child")
	testcheck.NoError(t, server.Close())
	replacement, err := Open(server.config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	if recovered, err := replacement.Inspect(ctx, request.AttemptRef); err != nil || recovered.State != NotCreated || recovered.ProofID != original.ProofID {
		t.Fatalf("authority transfer lost original non-creation evidence: %+v %v", recovered, err)
	}
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: settled.AttemptID, Epoch: settled.Epoch, RunnerID: settled.RunnerID}, ProofID: settled.ProofID, State: settled.State}
	testcheck.ErrorIs(t, replacement.AcknowledgeExit(ctx, receipt), nil, "original non-creation handoff")
}

func TestOpenRejectsIncompleteJournalWithoutRewriting(t *testing.T) {
	valid, err := jsonv1.Marshal(journal{Attempts: map[string]storedAttempt{}})
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name string
		data string
	}{
		{name: "null", data: `null`},
		{name: "missing epoch", data: `{"attempts":{}}`},
		{name: "null attempts", data: `{"epoch":7,"attempts":null}`},
		{name: "former version member", data: `{"version":3,"epoch":7,"attempts":{}}`},
		{name: "missing observation", data: fmt.Sprintf(`{"epoch":7,"attempts":{"original":{"requestDigest":%q}}}`, framevalue.Hash(nil).String())},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := Config{Directory: t.TempDir()}
			path := filepath.Join(config.Directory, journalFilename)
			original := []byte(test.data)
			testcheck.NoError(t, os.WriteFile(path, original, 0o600))
			server, err := Open(config)
			if server != nil {
				_ = server.Close()
			}
			testcheck.Error(t, err, "malformed persisted journal was accepted")
			if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
				t.Fatalf("refused journal was rewritten: %q %v", current, err)
			}
			testcheck.NoError(t, os.WriteFile(path, valid, 0o600))
			server, err = Open(config)
			testcheck.ErrorIs(t, err, nil, "failed admission retained authority or rejected complete epoch zero")
			testcheck.NoError(t, server.Close())
		})
	}
}

func TestOpenCreatesAndRestoresExplicitInitialJournal(t *testing.T) {
	config := Config{Directory: t.TempDir()}
	for range 2 {
		server, err := Open(config)
		testcheck.NoError(t, err)
		stored, err := loadJournal(server.directory, server.config.MaxAttempts)
		if err != nil || stored.Epoch != 0 || len(stored.Attempts) != 0 || server.phase != authorityFenced {
			t.Fatalf("initial journal=%+v err=%v", stored, err)
		}
		testcheck.NoError(t, server.Close())
	}
}

func TestOpenValidatesAttemptEpochBeforeRestoringWait(t *testing.T) {
	for _, epoch := range []uint64{1, 2} {
		t.Run(fmt.Sprint(epoch), func(t *testing.T) {
			config := Config{Directory: t.TempDir()}
			observation := Observation{AttemptRef: AttemptRef{AttemptID: "original", Epoch: epoch, RunnerID: "prior-runner"}, State: Running, PID: 123}
			original, err := jsonv1.Marshal(journal{Epoch: 1, Attempts: map[string]storedAttempt{
				observation.AttemptID: {Observation: observation, RequestDigest: framevalue.Hash(nil)},
			}})
			testcheck.NoError(t, err)
			path := filepath.Join(config.Directory, journalFilename)
			testcheck.NoError(t, os.WriteFile(path, original, 0o600))
			server, err := Open(config)
			if epoch > 1 {
				if server != nil {
					_ = server.Close()
				}
				testcheck.Error(t, err, "journal accepted an attempt beyond its creation epoch")
				if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, original) {
					t.Fatalf("refused attempt was rewritten: %q %v", current, err)
				}
				return
			}
			testcheck.NoError(t, err)
			defer server.Close()
			restored, err := server.Inspect(t.Context(), observation.AttemptRef)
			if err != nil || restored.AttemptRef != observation.AttemptRef || restored.State != Unknown || restored.PID != 0 || restored.ProofID != "" {
				t.Fatalf("restored observation invented an exit or changed identity: %+v %v", restored, err)
			}
		})
	}
}
