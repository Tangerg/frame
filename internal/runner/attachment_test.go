package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

type countedPipe struct {
	*os.File
	closes atomic.Int32
}

func (p *countedPipe) Close() error {
	p.closes.Add(1)
	return p.File.Close()
}

func trackStdout(t *testing.T, server *Server, id string) *countedPipe {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	live := server.processes[id]
	if live == nil || live.stdout == nil {
		t.Fatal("child stdout is unavailable before attachment")
	}
	pipe := &countedPipe{File: live.stdout.(*os.File)}
	live.stdout = pipe
	return pipe
}

func assertPipeReleased(t *testing.T, pipe *countedPipe) {
	t.Helper()
	_, err := pipe.Stat()
	testcheck.ErrorIs(t, err, os.ErrClosed, "original stdout remains open")
	if count := pipe.closes.Load(); count != 1 {
		t.Fatalf("stdout had competing release owners: closes=%d", count)
	}
}

type failedAttachConnection struct {
	*bytes.Reader
	writeErr    error
	deadlineErr error
}

func (c failedAttachConnection) Write(data []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return len(data), nil
}
func (failedAttachConnection) Close() error                     { return nil }
func (failedAttachConnection) LocalAddr() net.Addr              { return &net.UnixAddr{Net: "unix"} }
func (failedAttachConnection) RemoteAddr() net.Addr             { return &net.UnixAddr{Net: "unix"} }
func (c failedAttachConnection) SetDeadline(time.Time) error    { return c.deadlineErr }
func (failedAttachConnection) SetReadDeadline(time.Time) error  { return nil }
func (failedAttachConnection) SetWriteDeadline(time.Time) error { return nil }

func TestFailedAttachmentReleasesOriginalStdout(t *testing.T) {
	t.Parallel()
	failure := errors.New("attachment peer disconnected")
	for _, test := range []struct {
		name        string
		writeErr    error
		deadlineErr error
	}{
		{name: "acknowledgement", writeErr: failure},
		{name: "deadline", deadlineErr: failure},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, err := Open(Config{Directory: t.TempDir()})
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = server.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			testcheck.NoError(t, server.Fence(ctx, 1))
			request := launchFixture(t, server, "failed-attachment", 1, t.TempDir())
			_, err = server.Launch(ctx, request)
			testcheck.NoError(t, err)
			pipe := trackStdout(t, server, request.AttemptID)
			encoded, err := encodeRequest(attachControlRequest{request.AttemptRef})
			testcheck.NoError(t, err)
			connection := failedAttachConnection{bytes.NewReader(encoded), test.writeErr, test.deadlineErr}
			server.handle(ctx, connection, func() { t.Error("failed attachment was admitted for streaming") })
			if exit, err := server.Inspect(ctx, request.AttemptRef); err != nil || exit.State != Exited {
				t.Fatalf("original child exit: %+v %v", exit, err)
			}
			assertPipeReleased(t, pipe)
		})
	}
}

func TestAttachmentReleaseJoinsOriginalChildAndPipe(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"child-exit", "disconnect", "concurrent-close"} {
		t.Run(release, func(t *testing.T) {
			server, client, ctx := serveFixture(t)
			testcheck.NoError(t, client.Fence(ctx, 1))
			request := launchFixture(t, client, "attached-pipe", 1, t.TempDir())
			_, err := client.Launch(ctx, request)
			testcheck.NoError(t, err)
			pipe := trackStdout(t, server, request.AttemptID)
			stream, err := client.Attach(ctx, request.AttemptRef)
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = stream.Close() })
			_, err = io.WriteString(stream, "ready\n")
			testcheck.NoError(t, err)
			if line, err := bufio.NewReader(stream).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("attached child readiness: %q %v", line, err)
			}
			switch release {
			case "child-exit":
				_, err := client.CloseAttempt(ctx, request.AttemptRef)
				testcheck.NoError(t, err)
				if output, err := io.ReadAll(stream); err != nil || len(output) != 0 {
					t.Fatalf("original output stream did not reach EOF: %q %v", output, err)
				}
				testcheck.NoError(t, server.Close())
			case "disconnect":
				testcheck.NoError(t, stream.Close())
				observation, err := client.CloseAttempt(ctx, request.AttemptRef)
				if err != nil || observation.State != Exited || observation.ProofID == "" {
					t.Fatalf("disconnect did not settle original exit: %+v %v", observation, err)
				}
				testcheck.NoError(t, server.Close())
			case "concurrent-close":
				var closing sync.WaitGroup
				closing.Go(func() { _ = stream.Close() })
				closing.Go(func() {
					_, err := server.CloseAttempt(ctx, request.AttemptRef)
					testcheck.Check(t, err)
				})
				closing.Go(func() {
					testcheck.Check(t, server.Close())
				})
				closing.Wait()
			}
			assertPipeReleased(t, pipe)
		})
	}
}

func attachmentFixture(t *testing.T, helper string) (*Server, LaunchRequest, *process, *countedPipe, context.Context, context.CancelFunc) {
	t.Helper()
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(func() {
		cancel()
		testcheck.Check(t, server.Close())
	})
	testcheck.NoError(t, server.Fence(ctx, 1))
	request := launchFixture(t, server, "attachment", 1, t.TempDir())
	request.Env = []string{"FRAME_RUNNER_HELPER=" + helper}
	_, err = server.Launch(ctx, request)
	testcheck.NoError(t, err)
	pipe := trackStdout(t, server, request.AttemptID)
	server.mu.Lock()
	live := server.processes[request.AttemptID]
	server.mu.Unlock()
	return server, request, live, pipe, ctx, cancel
}

func openAttachmentPipe(t *testing.T, server *Server, ctx context.Context, method controlMethod, ref AttemptRef) (net.Conn, *bufio.Reader, <-chan struct{}, error) {
	t.Helper()
	host, runner := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer runner.Close()
		server.handle(ctx, runner, func() {})
	}()
	t.Cleanup(func() {
		_ = host.Close()
		joined, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		waitAttachment(t, joined, done)
	})
	if deadline, ok := ctx.Deadline(); ok {
		testcheck.NoError(t, host.SetDeadline(deadline))
	}
	var request controlRequest
	switch method {
	case methodAttachControl:
		request = attachControlRequest{ref}
	case methodAttachStream:
		request = attachStreamRequest{ref}
	default:
		t.Fatalf("unsupported attachment method: %s", method)
	}
	if err := writeRequest(host, request); err != nil {
		return host, nil, done, err
	}
	reader := bufio.NewReader(host)
	line, err := readLine(reader)
	if err == nil {
		_, err = decodeResponse(line, method)
	}
	return host, reader, done, err
}

func waitAttachment(t *testing.T, ctx context.Context, done <-chan struct{}) {
	t.Helper()
	testcheck.Await(t, ctx, done, "attachment did not join its original workers")
}

type observedInput struct {
	io.WriteCloser
	once    sync.Once
	entered chan struct{}
}

func (w *observedInput) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	return w.WriteCloser.Write(data)
}

func fillChildInput(t *testing.T, input *os.File) {
	t.Helper()
	data := bytes.Repeat([]byte("x"), 8<<20)
	// A timed-out write establishes real OS-pipe backpressure before the test
	// disconnects anything; production attachment shutdown has no write timeout.
	testcheck.NoError(t, input.SetWriteDeadline(time.Now().Add(100*time.Millisecond)))
	n, err := input.Write(data)
	if !errors.Is(err, os.ErrDeadlineExceeded) || n == 0 || n == len(data) {
		t.Fatalf("child stdin did not become backpressured: bytes=%d error=%v", n, err)
	}
	testcheck.NoError(t, input.SetWriteDeadline(time.Time{}))
}

func TestAttachmentControlClosesBackpressuredOriginalChild(t *testing.T) {
	t.Parallel()
	for _, interrupt := range []string{"host-disconnect", "client-close", "server-cancel"} {
		t.Run(interrupt, func(t *testing.T) {
			server, request, live, pipe, ctx, cancel := attachmentFixture(t, "wait-for-kill")
			fillChildInput(t, live.stdin.(*os.File))
			input := &observedInput{WriteCloser: live.stdin, entered: make(chan struct{})}
			server.mu.Lock()
			live.stdin = input
			server.mu.Unlock()
			control, _, controlDone, err := openAttachmentPipe(t, server, ctx, methodAttachControl, request.AttemptRef)
			testcheck.NoError(t, err)
			stream, reader, streamDone, err := openAttachmentPipe(t, server, ctx, methodAttachStream, request.AttemptRef)
			testcheck.NoError(t, err)
			if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("child readiness: %q %v", line, err)
			}
			written := make(chan struct{})
			go func() {
				defer close(written)
				_, _ = stream.Write([]byte("blocked input"))
			}()
			waitAttachment(t, ctx, input.entered)
			switch interrupt {
			case "host-disconnect":
				_ = control.Close()
			case "client-close":
				client := &clientAttachment{stream: stream, reader: reader, control: control}
				testcheck.NoError(t, client.Close())
			case "server-cancel":
				cancel()
			}
			joined, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			waitAttachment(t, joined, controlDone)
			waitAttachment(t, joined, streamDone)
			waitAttachment(t, joined, written)
			waitAttachment(t, joined, live.done)
			observation, err := server.Inspect(joined, request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ProofID == "" || observation.ExitCode == nil {
				t.Fatalf("missing original Wait evidence: %+v %v", observation, err)
			}
			assertPipeReleased(t, pipe)
		})
	}
}

func TestFailedAttachmentStreamReleasesControlAndOriginalChild(t *testing.T) {
	t.Parallel()
	failure := errors.New("attachment stream handshake failed")
	for _, test := range []struct {
		name        string
		writeErr    error
		deadlineErr error
	}{
		{name: "acknowledgement", writeErr: failure},
		{name: "deadline", deadlineErr: failure},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, request, _, pipe, ctx, _ := attachmentFixture(t, "wait-for-kill")
			_, _, controlDone, err := openAttachmentPipe(t, server, ctx, methodAttachControl, request.AttemptRef)
			testcheck.NoError(t, err)
			requestJSON, err := encodeRequest(attachStreamRequest{request.AttemptRef})
			testcheck.NoError(t, err)
			connection := failedAttachConnection{bytes.NewReader(requestJSON), test.writeErr, test.deadlineErr}
			server.handle(ctx, connection, func() { t.Error("failed stream was admitted for forwarding") })
			waitAttachment(t, ctx, controlDone)
			observation, err := server.Inspect(ctx, request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ProofID == "" {
				t.Fatalf("failed stream stranded original child: %+v %v", observation, err)
			}
			assertPipeReleased(t, pipe)
		})
	}
}

func TestAttachmentControlRetiresBeforeStreamConnects(t *testing.T) {
	t.Parallel()
	for _, interrupt := range []string{"host-disconnect", "server-cancel", "child-exit"} {
		t.Run(interrupt, func(t *testing.T) {
			server, request, live, pipe, ctx, cancel := attachmentFixture(t, "wait-for-kill")
			control, _, done, err := openAttachmentPipe(t, server, ctx, methodAttachControl, request.AttemptRef)
			testcheck.NoError(t, err)
			switch interrupt {
			case "host-disconnect":
				_ = control.Close()
			case "server-cancel":
				cancel()
			case "child-exit":
				_, err := server.CloseAttempt(ctx, request.AttemptRef)
				testcheck.NoError(t, err)
			}
			joined, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			waitAttachment(t, joined, done)
			waitAttachment(t, joined, live.done)
			_, _, _, err = openAttachmentPipe(t, server, joined, methodAttachStream, request.AttemptRef)
			testcheck.ErrorIs(t, err, frame.ErrProcessUnavailable, "late stream revived a closed attachment")
			assertPipeReleased(t, pipe)
		})
	}
}

func TestAttachmentRequiresOriginalControlAndOneStream(t *testing.T) {
	t.Parallel()
	server, request, _, pipe, ctx, _ := attachmentFixture(t, "wait-for-kill")
	_, _, _, err := openAttachmentPipe(t, server, ctx, methodAttachStream, request.AttemptRef)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "data connection acquired attachment ownership")
	control, _, controlDone, err := openAttachmentPipe(t, server, ctx, methodAttachControl, request.AttemptRef)
	testcheck.NoError(t, err)
	foreign := request.AttemptRef
	foreign.Epoch++
	_, _, _, err = openAttachmentPipe(t, server, ctx, methodAttachStream, foreign)
	testcheck.ErrorIs(t, err, ErrFenced, "foreign stream joined original attachment")
	_, reader, streamDone, err := openAttachmentPipe(t, server, ctx, methodAttachStream, request.AttemptRef)
	testcheck.NoError(t, err)
	_, _, _, err = openAttachmentPipe(t, server, ctx, methodAttachStream, request.AttemptRef)
	testcheck.ErrorIs(t, err, ErrAttached, "original attachment admitted a second stream")
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("refusals damaged original stream: %q %v", line, err)
	}
	_ = control.Close()
	waitAttachment(t, ctx, controlDone)
	waitAttachment(t, ctx, streamDone)
	assertPipeReleased(t, pipe)
}

func TestAttachmentDrainsFinalOutputAfterOriginalWait(t *testing.T) {
	t.Parallel()
	server, request, live, pipe, ctx, _ := attachmentFixture(t, "reply-and-exit")
	_, _, controlDone, err := openAttachmentPipe(t, server, ctx, methodAttachControl, request.AttemptRef)
	testcheck.NoError(t, err)
	stream, reader, streamDone, err := openAttachmentPipe(t, server, ctx, methodAttachStream, request.AttemptRef)
	testcheck.NoError(t, err)
	_, err = stream.Write([]byte("x"))
	testcheck.NoError(t, err)
	waitAttachment(t, ctx, live.done)
	_, err = stream.Write([]byte("pipelined input"))
	testcheck.NoError(t, err)
	testcheck.NoError(t, stream.SetWriteDeadline(time.Now().Add(100*time.Millisecond)))
	_, err = stream.Write([]byte("more input"))
	testcheck.ErrorIs(t, err, os.ErrDeadlineExceeded, "stopped stdin disconnected the unread output")
	output, err := io.ReadAll(reader)
	if err != nil || string(output) != "final\n" {
		t.Fatalf("child exit with pipelined input discarded final stdout: %q %v", output, err)
	}
	waitAttachment(t, ctx, controlDone)
	waitAttachment(t, ctx, streamDone)
	assertPipeReleased(t, pipe)
}

func TestAttachmentAfterOriginalExitIsUnavailable(t *testing.T) {
	t.Parallel()
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "original-exit", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	exit, err := client.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || exit.State != Exited || exit.ProofID == "" {
		t.Fatalf("original child exit: %+v %v", exit, err)
	}
	if _, err := client.Attach(ctx, request.AttemptRef); !errors.Is(err, frame.ErrProcessUnavailable) || errors.Is(err, frame.ErrClosed) {
		t.Errorf("confirmed child exit became runner shutdown: %v", err)
	}
	for _, acknowledged := range []bool{false, true} {
		if acknowledged {
			receipt, err := exit.ExitReceipt()
			testcheck.NoError(t, err)
			testcheck.NoError(t, client.AcknowledgeExit(ctx, receipt))
		}
		for _, method := range []controlMethod{methodAttachControl, methodAttachStream} {
			if _, _, _, err := openAttachmentPipe(t, server, ctx, method, request.AttemptRef); !errors.Is(err, frame.ErrProcessUnavailable) {
				t.Errorf("%s lost confirmed original exit: %v", method, err)
			}
			for _, foreign := range []AttemptRef{
				{AttemptID: request.AttemptID, Epoch: request.Epoch + 1, RunnerID: request.RunnerID},
				{AttemptID: request.AttemptID, Epoch: request.Epoch, RunnerID: "another-runner"},
			} {
				if _, _, _, err := openAttachmentPipe(t, server, ctx, method, foreign); !errors.Is(err, ErrFenced) {
					t.Errorf("%s accepted another creation domain: %v", method, err)
				}
			}
		}
	}
	if identity, err := client.Identity(ctx); err != nil || identity.ID != request.RunnerID {
		t.Fatalf("child exit closed its runner: %+v %v", identity, err)
	}
	testcheck.NoError(t, server.Close())
	for _, method := range []controlMethod{methodAttachControl, methodAttachStream} {
		if _, _, _, err := openAttachmentPipe(t, server, ctx, method, request.AttemptRef); !errors.Is(err, frame.ErrClosed) {
			t.Errorf("%s lost original runner shutdown: %v", method, err)
		}
	}
}

func TestFailedLaunchAttachmentIsUnavailable(t *testing.T) {
	t.Parallel()
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "not-created", 1, t.TempDir())
	request.Directory = filepath.Join(t.TempDir(), "missing")
	result, err := client.Launch(ctx, request)
	if err == nil || result.State != NotCreated || result.ProofID == "" {
		t.Fatalf("failed launch lost original non-creation proof: %+v %v", result, err)
	}
	for _, method := range []controlMethod{methodAttachControl, methodAttachStream} {
		if _, _, _, err := openAttachmentPipe(t, server, ctx, method, request.AttemptRef); !errors.Is(err, frame.ErrProcessUnavailable) || errors.Is(err, frame.ErrClosed) {
			t.Errorf("%s confused failed creation with runner shutdown: %v", method, err)
		}
	}
	_, err = client.Identity(ctx)
	testcheck.ErrorIs(t, err, nil, "failed child launch closed original runner")
}
