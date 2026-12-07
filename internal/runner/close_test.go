package runner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
)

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
			if err := closeOriginal(); err != nil {
				t.Fatalf("original close could not advance after a rejected signal: %v", err)
			}
			if signals.Load() != 2 {
				t.Fatalf("close did not advance its original OS handle: signals=%d", signals.Load())
			}
			observation, err := server.Inspect(context.Background(), request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ProofID == "" {
				t.Fatalf("original Wait did not provide exit evidence: %+v %v", observation, err)
			}
			testcheck.NoError(t, server.Close())
			replacement, err := Open(server.config)
			if err != nil {
				t.Fatalf("confirmed original release retained authority: %v", err)
			}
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
	// Keep the original Wait pending after accepting termination, independently of scheduling.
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
	select {
	case <-live.done:
	case <-ctx.Done():
		t.Fatal("original child Wait did not finish")
	}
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
	onWrite func()
	onRead  func()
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
	return c.Conn.Read(data)
}

func TestControlExchangePreservesCancellationAtIOBoundaries(t *testing.T) {
	encoded, err := encodeRequest(identityRequest{})
	testcheck.NoError(t, err)
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, stage := range []string{"before-write", "write", "read"} {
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
					}
					_, dispatch, err := exchangeControl(ctx, connection, methodIdentity, encoded)
					if !errors.Is(err, category) || !errors.Is(err, cause) {
						t.Fatalf("control exchange lost cancellation category or cause: %v", err)
					}
					if stage == "before-write" {
						if dispatch != controlNotDispatched {
							t.Fatalf("pre-write cancellation reported dispatch %v", dispatch)
						}
					} else if dispatch != controlDispatchUnknown || !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("I/O cancellation lost uncertain dispatch or original I/O error: %v, %v", dispatch, err)
					}
					if peerRead != nil {
						if err := <-peerRead; err != nil {
							t.Fatalf("read cancellation happened before request delivery: %v", err)
						}
					}
				})
			})
		}
	}
}
