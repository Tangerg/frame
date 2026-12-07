package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func launchFixture(t *testing.T, owner interface {
	Identity(context.Context) (Identity, error)
}, id string, epoch uint64, directory string) LaunchRequest {
	t.Helper()
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	data, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	authority, err := owner.Identity(t.Context())
	testcheck.NoError(t, err)
	environment := []string{"FRAME_RUNNER_HELPER=echo", "FRAME_RUNNER_COUNT=" + filepath.Join(directory, "created")}
	if runtime.GOOS == "windows" {
		environment = append(environment, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return LaunchRequest{AttemptRef: AttemptRef{AttemptID: id, Epoch: epoch, RunnerID: authority.ID}, Command: executable, ExecutableDigest: framevalue.Hash(data), Configuration: framevalue.Hash([]byte(directory)), Args: []string{"-test.run=^TestRunnerProcessHelper$"}, Env: environment, Directory: directory}
}

func serveFixture(t *testing.T) (*Server, *Client, context.Context) {
	t.Helper()
	// Unix-domain paths have an OS limit independent of an archive's path limit.
	directory, err := os.MkdirTemp("", "frame-runner-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	state := filepath.Join(directory, "state")
	server, err := Open(Config{Directory: state})
	testcheck.NoError(t, err)
	listener, err := server.Listen(filepath.Join(state, "socket"))
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("runner stopped serving before its fixture: %v", err)
		}
		testcheck.Check(t, server.Close())
	})
	client, err := NewClient(filepath.Join(state, "socket"))
	testcheck.NoError(t, err)
	return server, client, ctx
}

func TestAttemptStartsOnceAndAttachCarriesActualProcessIO(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "convert-1", 1, t.TempDir())
	observation, err := client.Launch(ctx, request)
	if err != nil || observation.State != Running {
		t.Fatalf("launch: %+v %v", observation, err)
	}
	stream, err := client.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	_, err = stream.Write([]byte("exact binding\n"))
	testcheck.NoError(t, err)
	line, err := bufio.NewReader(stream).ReadString('\n')
	if err != nil || line != "exact binding\n" {
		t.Fatalf("process stream: %q %v", line, err)
	}
	_, err = client.Attach(ctx, request.AttemptRef)
	testcheck.ErrorIs(t, err, ErrAttached, "second attachment")
	changed := request
	changed.Configuration = framevalue.Hash([]byte("another configuration"))
	_, err = client.Launch(ctx, changed)
	testcheck.ErrorIs(t, err, ErrConflict, "changed attempt")
	closed, err := client.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || closed.State != Exited || closed.ProofID == "" {
		t.Fatalf("exit: %+v %v", closed, err)
	}
	_ = stream.Close()
	again, err := client.Launch(ctx, request)
	if err != nil || again.ProofID != closed.ProofID || again.State != Exited {
		t.Fatalf("old launch restarted: %+v %v", again, err)
	}
	count, err := os.ReadFile(filepath.Join(request.Directory, "created"))
	if err != nil || string(count) != request.Command+"\n" {
		t.Fatalf("creation count: %q %v", count, err)
	}
	_, err = os.Stat(filepath.Join(server.config.Directory, "attempts.json"))
	testcheck.NoError(t, err)
}

func TestFenceSettlesOldCreationAndKeepsOriginalExitReachable(t *testing.T) {
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "old", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	testcheck.NoError(t, client.Fence(ctx, 2))
	late := request
	late.AttemptID = "late-old"
	_, err = client.Launch(ctx, late)
	testcheck.ErrorIs(t, err, ErrFenced, "late old creation")
	_, err = client.CloseAttempt(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	current := request
	current.AttemptID = "current"
	current.Epoch = 2
	_, err = client.Launch(ctx, current)
	testcheck.NoError(t, err)
	_, err = client.CloseAttempt(ctx, current.AttemptRef)
	testcheck.NoError(t, err)
}

func TestFailedExecutableIsTerminalAndNeverStartsOnRetry(t *testing.T) {
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "bad", 1, t.TempDir())
	request.ExecutableDigest = framevalue.Hash([]byte("not the executable"))
	first, err := client.Launch(ctx, request)
	if err == nil || first.State != NotCreated || first.ProofID == "" {
		t.Fatalf("bad executable: %+v %v", first, err)
	}
	second, err := client.Launch(ctx, request)
	if err != nil || second.ProofID != first.ProofID {
		t.Fatalf("retry changed failure: %+v %v", second, err)
	}
	_, err = os.Stat(filepath.Join(request.Directory, "created"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "unexpected execution")
}

func executableSnapshots(t *testing.T, server *Server) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(server.config.Directory, executableSnapshotPrefix+"*"))
	testcheck.NoError(t, err)
	return paths
}

func TestFailedProcessCreationReleasesVerifiedExecutable(t *testing.T) {
	for _, failure := range []string{"invalid-format", "missing-directory"} {
		t.Run(failure, func(t *testing.T) {
			server, client, ctx := serveFixture(t)
			testcheck.NoError(t, client.Fence(ctx, 1))
			request := launchFixture(t, client, failure, 1, t.TempDir())
			if failure == "invalid-format" {
				data := []byte("not an executable format\n")
				request.Command = filepath.Join(request.Directory, "invalid")
				request.ExecutableDigest = framevalue.Hash(data)
				testcheck.NoError(t, os.WriteFile(request.Command, data, 0700))
			} else {
				request.Directory = filepath.Join(request.Directory, "missing")
			}
			observation, err := client.Launch(ctx, request)
			if err == nil || observation.State != NotCreated || observation.ProofID == "" || observation.Reason != "process creation failed" {
				t.Fatalf("failed creation: %+v, %v", observation, err)
			}
			if paths := executableSnapshots(t, server); len(paths) != 0 {
				t.Fatalf("failed launch retained executable snapshots: %v", paths)
			}
			testcheck.NoError(t, server.Close())
			if paths := executableSnapshots(t, server); len(paths) != 0 {
				t.Fatalf("closed runner retained executable snapshots: %v", paths)
			}
		})
	}
}

func TestChildWaitOwnsExecutableReleaseAndReportsCleanupFailure(t *testing.T) {
	for _, refuseRemoval := range []bool{false, true} {
		t.Run(fmt.Sprint(refuseRemoval), func(t *testing.T) {
			server, client, ctx := serveFixture(t)
			testcheck.NoError(t, client.Fence(ctx, 1))
			request := launchFixture(t, client, "live-snapshot", 1, t.TempDir())
			_, err := client.Launch(ctx, request)
			testcheck.NoError(t, err)
			paths := executableSnapshots(t, server)
			if len(paths) != 1 {
				t.Fatalf("running child does not retain its snapshot: %v", paths)
			}
			program := filepath.Join(paths[0], filepath.Base(request.Command))
			if info, err := os.Stat(program); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("snapshot lost the approved executable name: %s, %v", program, err)
			}
			if refuseRemoval {
				testcheck.NoError(t, os.Rename(paths[0], paths[0]+".held"))
				testcheck.NoError(t, os.Mkdir(paths[0], 0700))
				testcheck.NoError(t, os.WriteFile(filepath.Join(paths[0], "obstacle"), nil, 0600))
			}
			observation, err := client.CloseAttempt(ctx, request.AttemptRef)
			if err != nil || observation.State != Exited || observation.ProofID == "" {
				t.Fatalf("child exit: %+v, %v", observation, err)
			}
			if refuseRemoval {
				if !strings.Contains(observation.Reason, "executable snapshot cleanup failed") {
					t.Fatalf("snapshot removal failure was hidden: %+v", observation)
				}
				persisted, err := client.Inspect(ctx, request.AttemptRef)
				if err != nil || persisted.Reason != observation.Reason {
					t.Fatalf("cleanup diagnostic was not retained: %+v, %v", persisted, err)
				}
			} else if paths := executableSnapshots(t, server); len(paths) != 0 {
				t.Fatalf("completed wait retained executable snapshots: %v", paths)
			}
		})
	}
}

func TestSeparateRunnerSurvivesClientAndLosesNoAttemptOnRestart(t *testing.T) {
	directory, err := os.MkdirTemp("", "frame-daemon-")
	testcheck.NoError(t, err)
	defer os.RemoveAll(directory)
	command := exec.Command(os.Args[0], "-test.run=^TestRunnerProcessHelper$")
	command.Env = append(os.Environ(), "FRAME_RUNNER_HELPER=daemon", "FRAME_RUNNER_DIRECTORY="+directory)
	stdout, err := command.StdoutPipe()
	testcheck.NoError(t, err)
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	testcheck.NoError(t, command.Start())
	defer func() {
		if command.Process != nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		_ = command.Process.Kill()
		waitErr := command.Wait()
		command.Process = nil
		t.Fatalf("daemon ready: %q %v %s", line, errors.Join(err, waitErr), diagnostics.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := NewClient(filepath.Join(directory, "socket"))
	testcheck.NoError(t, err)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "retained-attempt", 1, t.TempDir())
	first, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	// A new Host connection observes the original process, without receiving any
	// launch handle or replaying the effect.
	reconnected, err := NewClient(filepath.Join(directory, "socket"))
	testcheck.NoError(t, err)
	seen, err := reconnected.Inspect(ctx, request.AttemptRef)
	if err != nil || seen.PID != first.PID || seen.RunnerID != first.RunnerID {
		t.Fatalf("reconnected observation: %+v %v", seen, err)
	}
	for _, ref := range []AttemptRef{
		{AttemptID: request.AttemptID, Epoch: request.Epoch + 1, RunnerID: request.RunnerID},
		{AttemptID: request.AttemptID, Epoch: request.Epoch, RunnerID: "other-runner"},
	} {
		if observed, err := reconnected.Inspect(ctx, ref); !errors.Is(err, ErrFenced) || observed != (Observation{}) {
			t.Fatalf("another execution received the original observation: %+v %v", observed, err)
		}
	}
	stream, err := reconnected.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	_, err = stream.Write([]byte("created\n"))
	testcheck.NoError(t, err)
	_, err = bufio.NewReader(stream).ReadString('\n')
	testcheck.NoError(t, err)
	testcheck.NoError(t, command.Process.Kill())
	testcheck.Error(t, command.Wait(), "runner did not crash")
	command.Process = nil
	_ = stream.Close()
	server, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
	defer server.Close()
	testcheck.NoError(t, server.Fence(ctx, 2))
	old, err := server.Launch(ctx, request)
	if err != nil || old.State != Unknown || old.PID != 0 || old.ProofID != "" {
		t.Fatalf("restart fabricated ownership: %+v %v", old, err)
	}
	_, err = server.CloseAttempt(ctx, request.AttemptRef)
	testcheck.ErrorIs(t, err, ErrUnknown, "unknown process was killed by stale identity")
	count, err := os.ReadFile(filepath.Join(request.Directory, "created"))
	if err != nil || string(count) != request.Command+"\n" {
		t.Fatalf("restart created another child: %q %v", count, err)
	}
	stale := request
	stale.AttemptID = "missing-old-attempt"
	_, err = server.Launch(ctx, stale)
	testcheck.ErrorIs(t, err, ErrFenced, "missing old attempt restarted")
}

func TestRunnerProcessHelper(t *testing.T) {
	// Arguments select this mode without adding variables to an empty environment.
	if flag.Arg(0) == "report-environment" {
		testcheck.NoError(t, os.WriteFile("observed", []byte(os.Getenv("FRAME_ENV_TEST_MARKER")), 0600))
		return
	}
	switch os.Getenv("FRAME_RUNNER_HELPER") {
	case "reply-and-exit":
		var input [1]byte
		if _, err := io.ReadFull(os.Stdin, input[:]); err != nil {
			os.Exit(33)
		}
		fmt.Println("final")
		os.Exit(0)
	case "wait-for-kill":
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "echo":
		file, err := os.OpenFile(os.Getenv("FRAME_RUNNER_COUNT"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			os.Exit(31)
		}
		_, err = file.WriteString(os.Args[0] + "\n")
		if err != nil {
			os.Exit(32)
		}
		_ = file.Sync()
		_ = file.Close()
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			fmt.Println(scanner.Text())
		}
		os.Exit(0)
	case "daemon":
		directory := os.Getenv("FRAME_RUNNER_DIRECTORY")
		server, err := Open(Config{Directory: directory})
		if err != nil {
			panic(err)
		}
		listener, err := server.Listen(filepath.Join(directory, "socket"))
		if err != nil {
			panic(err)
		}
		fmt.Println("ready")
		if err := server.Serve(context.Background(), listener); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
}

func TestJournalContainsNoEnvironmentSecrets(t *testing.T) {
	server, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "secret", 1, t.TempDir())
	request.CredentialRevision = "credential-1"
	request.Env = append(request.Env, "FRAME_TEST_PRIVATE_TOKEN=must-not-be-persisted")
	original, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	changed := request
	changed.Env = slices.Clone(request.Env)
	changed.Env[len(changed.Env)-1] = "FRAME_TEST_PRIVATE_TOKEN=changed"
	_, err = client.Launch(ctx, changed)
	testcheck.ErrorIs(t, err, ErrConflict, "live launch accepted changed credentials")
	if replay, err := client.Launch(ctx, request); err != nil || replay.PID != original.PID {
		t.Fatalf("exact replay lost its original child: %+v %v", replay, err)
	}
	_, err = client.CloseAttempt(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(server.config.Directory, "attempts.json"))
	testcheck.NoError(t, err)
	if strings.Contains(string(data), "must-not-be-persisted") || strings.Contains(string(data), "FRAME_TEST_PRIVATE_TOKEN") {
		t.Fatal("secret environment was persisted")
	}
	var value journal
	testcheck.NoError(t, json.Unmarshal(data, &value))
}

func TestAttachmentDisconnectClosesOriginalProcess(t *testing.T) {
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := launchFixture(t, client, "disconnect", 1, t.TempDir())
	_, err := client.Launch(ctx, request)
	testcheck.NoError(t, err)
	stream, err := client.Attach(ctx, request.AttemptRef)
	testcheck.NoError(t, err)
	_, err = io.WriteString(stream, "ready\n")
	testcheck.NoError(t, err)
	_, err = bufio.NewReader(stream).ReadString('\n')
	testcheck.NoError(t, err)
	testcheck.NoError(t, stream.Close())
	observation, err := client.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || observation.State != Exited || observation.ProofID == "" {
		t.Fatalf("disconnect did not settle original exit: %+v %v", observation, err)
	}
}

func TestExplicitEmptyEnvironmentSurvivesTransport(t *testing.T) {
	t.Setenv("FRAME_ENV_TEST_MARKER", "parent")
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"default-empty", nil, ""}, {"empty", []string{}, ""}, {"explicit", []string{"FRAME_ENV_TEST_MARKER=child"}, "child"},
	} {
		request := launchFixture(t, client, tc.name, 1, t.TempDir())
		request.Env = tc.env
		request.Args = append(request.Args, "--", "report-environment")
		_, err := client.Launch(ctx, request)
		testcheck.NoError(t, err)
		for {
			o, err := client.Inspect(ctx, request.AttemptRef)
			testcheck.NoError(t, err)
			if o.State == Exited {
				if o.ExitCode == nil || *o.ExitCode != 0 {
					t.Fatalf("%s: helper failed: %+v", tc.name, o)
				}
				break
			}
			time.Sleep(time.Millisecond)
		}
		got, err := os.ReadFile(filepath.Join(request.Directory, "observed"))
		if err != nil || string(got) != tc.want {
			t.Fatalf("%s: %q %v", tc.name, got, err)
		}
		if tc.env == nil {
			request.Env = []string{}
			_, err := client.Launch(ctx, request)
			testcheck.ErrorIs(t, err, nil, "equivalent empty environment")
		}
	}
}

func TestReturnedExitIsDetachedFromJournal(t *testing.T) {
	s, c, ctx := serveFixture(t)
	testcheck.NoError(t, c.Fence(ctx, 1))
	r := launchFixture(t, c, "exit-alias", 1, t.TempDir())
	_, err := c.Launch(ctx, r)
	testcheck.NoError(t, err)
	o, err := s.CloseAttempt(ctx, r.AttemptRef)
	if err != nil || o.ExitCode == nil {
		t.Fatal(err)
	}
	original := *o.ExitCode
	*o.ExitCode = 101
	again, err := s.Inspect(ctx, r.AttemptRef)
	if err != nil || *again.ExitCode != original {
		t.Fatalf("borrowed journal value: %+v %v", again, err)
	}
}

func TestFailedStartRequiresDurableExitBeforePublishingProof(t *testing.T) {
	s, c, ctx := serveFixture(t)
	testcheck.NoError(t, c.Fence(ctx, 1))
	r := launchFixture(t, c, "failed-proof", 1, t.TempDir())
	digest, err := r.durableIdentity()
	testcheck.NoError(t, err)
	s.mu.Lock()
	s.journal.Attempts[r.AttemptID] = storedAttempt{
		Observation:   Observation{AttemptRef: AttemptRef{AttemptID: r.AttemptID, Epoch: r.Epoch, RunnerID: r.RunnerID}, State: Starting},
		RequestDigest: digest,
	}
	err = s.persist()
	s.mu.Unlock()
	testcheck.NoError(t, err)
	restore := interruptJournal(t, s)
	s.mu.Lock()
	o, err := s.failedStart(r.AttemptID, "fixture refused start", errors.New("invalid executable"))
	original := s.journal.Attempts[r.AttemptID].Observation.clone()
	s.mu.Unlock()
	if !errors.Is(err, ErrUnknown) || o.State != Unknown || o.ProofID != "" {
		t.Fatalf("failed persist: %+v %v", o, err)
	}
	if o, err := c.Inspect(ctx, r.AttemptRef); !errors.Is(err, ErrUnknown) || o.State != Unknown || o.ProofID != "" {
		t.Fatalf("inspect: %+v %v", o, err)
	}
	if o, err := c.CloseAttempt(ctx, r.AttemptRef); !errors.Is(err, ErrUnknown) || o.ProofID != "" {
		t.Fatalf("close: %+v %v", o, err)
	}
	restore()
	if o, err := c.Launch(ctx, r); err != nil || o.State != NotCreated || o.ProofID == "" || o.ProofID != original.ProofID {
		t.Fatalf("failed start replay changed the original evidence: %+v %v", o, err)
	}
	_, err = os.Stat(filepath.Join(r.Directory, "created"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "failed start replay created a child")
}

func TestOnlyAcceptedExitReleasesCapacityAndPreventsReplay(t *testing.T) {
	s, c, ctx := serveFixture(t)
	s.config.MaxAttempts = 1
	testcheck.NoError(t, c.Fence(ctx, 1))
	first := launchFixture(t, c, "first", 1, t.TempDir())
	_, err := c.Launch(ctx, first)
	testcheck.NoError(t, err)
	o, err := c.CloseAttempt(ctx, first.AttemptRef)
	testcheck.NoError(t, err)
	next := first
	next.AttemptID = "second"
	_, err = c.Launch(ctx, next)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "unclaimed exit lost protection")
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: o.AttemptID, Epoch: o.Epoch, RunnerID: o.RunnerID}, ProofID: o.ProofID, State: o.State}
	wrong := receipt
	wrong.ProofID += "other"
	if err := c.AcknowledgeExit(ctx, wrong); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	for range 2 {
		testcheck.NoError(t, c.AcknowledgeExit(ctx, receipt))
	}
	refused, err := c.Launch(ctx, next)
	if err != nil || refused.State != NotCreated {
		t.Fatalf("capacity refusal was replayed as creation: %+v %v", refused, err)
	}
	next.AttemptID = "third"
	_, err = c.Launch(ctx, next)
	testcheck.NoError(t, err)
	replayed, err := c.Launch(ctx, first)
	if err != nil || replayed.ProofID != o.ProofID {
		t.Fatalf("original replay: %+v %v", replayed, err)
	}
	testcheck.NoError(t, c.Fence(ctx, 2))
	_, err = c.ProveAbsent(ctx, AttemptRef{AttemptID: o.AttemptID, Epoch: o.Epoch, RunnerID: o.RunnerID})
	testcheck.ErrorIs(t, err, ErrUnknown, "false absence")
	_, err = c.CloseAttempt(ctx, next.AttemptRef)
	testcheck.NoError(t, err)
}

func TestHandedOffIdentitySurvivesRunnerRestartAndNewEpoch(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Directory: filepath.Join(t.TempDir(), "runner"), MaxAttempts: 1}
	open := func(epoch uint64) *Server {
		s, err := Open(cfg)
		testcheck.NoError(t, err)
		t.Cleanup(func() { testcheck.Check(t, s.Close()) })
		testcheck.NoError(t, s.Fence(ctx, epoch))
		return s
	}
	first := open(1)
	req := launchFixture(t, first, "retained-attempt", 1, t.TempDir())
	_, err := first.Launch(ctx, req)
	testcheck.NoError(t, err)
	exit, err := first.CloseAttempt(ctx, req.AttemptRef)
	testcheck.NoError(t, err)
	receipt := ExitReceipt{AttemptRef: AttemptRef{AttemptID: exit.AttemptID, Epoch: exit.Epoch, RunnerID: exit.RunnerID}, ProofID: exit.ProofID, State: exit.State}
	testcheck.NoError(t, first.AcknowledgeExit(ctx, receipt))
	testcheck.NoError(t, first.Close())
	replacement := open(2)
	// The first acknowledgement reply was lost before the Host confirmed it.
	testcheck.NoError(t, replacement.AcknowledgeExit(ctx, receipt))
	replayed, err := replacement.Launch(ctx, req)
	if err != nil || replayed.State != Exited || replayed.ProofID != exit.ProofID {
		t.Fatalf("original receipt: %+v %v", replayed, err)
	}
	req.Epoch = 2
	_, err = replacement.Launch(ctx, req)
	testcheck.ErrorIs(t, err, ErrConflict, "repurposed attempt ID")
	req.AttemptID = "new-attempt"
	req.RunnerID = replacement.id
	if o, err := replacement.Launch(ctx, req); err != nil || o.State != Running {
		t.Fatalf("free capacity: %+v %v", o, err)
	}
}

func TestAbsentProofRequiresTheOriginalDurableFence(t *testing.T) {
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	identity, err := client.Identity(ctx)
	testcheck.NoError(t, err)
	request := AttemptRef{AttemptID: "approved-not-dispatched", Epoch: 1, RunnerID: identity.ID}
	_, err = client.ProveAbsent(ctx, request)
	testcheck.ErrorIs(t, err, ErrUnknown, "absence in an open creation epoch became proof")
	testcheck.NoError(t, client.Fence(ctx, 2))
	proof, err := client.ProveAbsent(ctx, request)
	if err != nil || proof.Validate(request) != nil || proof.FenceEpoch != 2 {
		t.Fatalf("sealed original absence: %+v %v", proof, err)
	}
	replayed, err := client.ProveAbsent(ctx, request)
	if err != nil || replayed != proof {
		t.Fatalf("repeated observation changed original evidence: %+v %v", replayed, err)
	}
	wrongOwner := request
	wrongOwner.RunnerID = "another-authority"
	_, err = client.ProveAbsent(ctx, wrongOwner)
	testcheck.ErrorIs(t, err, ErrUnknown, "replacement authority was permitted to prove non-creation")
	late := launchFixture(t, client, request.AttemptID, request.Epoch, t.TempDir())
	_, err = client.Launch(ctx, late)
	testcheck.ErrorIs(t, err, ErrFenced, "an old launch entered after its absence proof")
	current := launchFixture(t, client, "actually-launched", 2, t.TempDir())
	_, err = client.Launch(ctx, current)
	testcheck.NoError(t, err)
	testcheck.NoError(t, client.Fence(ctx, 3))
	_, err = client.ProveAbsent(ctx, AttemptRef{AttemptID: current.AttemptID, Epoch: current.Epoch, RunnerID: identity.ID})
	testcheck.ErrorIs(t, err, ErrUnknown, "a recorded creation became non-creation evidence")
	_, err = client.CloseAttempt(ctx, current.AttemptRef)
	testcheck.NoError(t, err)
}

func TestAnotherRunnerCannotLaunchOrControlOriginalAttempt(t *testing.T) {
	_, original, ctx := serveFixture(t)
	_, other, _ := serveFixture(t)
	for _, c := range []*Client{original, other} {
		testcheck.NoError(t, c.Fence(ctx, 1))
	}
	req := launchFixture(t, original, "original", 1, t.TempDir())
	_, err := other.Launch(ctx, req)
	testcheck.ErrorIs(t, err, ErrFenced, "foreign launch")
	_, err = other.Inspect(ctx, req.AttemptRef)
	testcheck.ErrorIs(t, err, ErrNotFound, "foreign creation")
	_, err = original.Launch(ctx, req)
	testcheck.NoError(t, err)
	replacement, err := other.Identity(ctx)
	testcheck.NoError(t, err)
	foreign := req.AttemptRef
	foreign.RunnerID = replacement.ID
	if _, err = original.Attach(ctx, foreign); !errors.Is(err, ErrFenced) {
		t.Fatalf("foreign attach: %v", err)
	}
	if _, err = original.CloseAttempt(ctx, foreign); !errors.Is(err, ErrFenced) {
		t.Fatalf("foreign close: %v", err)
	}
}

func TestExitReceiptRequiresAnAdmittedTerminalObservation(t *testing.T) {
	ref := AttemptRef{AttemptID: "original", Epoch: 1, RunnerID: "runner"}
	for _, test := range []struct {
		name     string
		state    State
		pid      int
		exitCode *int
		valid    bool
	}{
		{name: "not-created", state: NotCreated, valid: true},
		{name: "original-wait", state: Exited, pid: 42, exitCode: new(0), valid: true},
		{name: "not-created-with-process", state: NotCreated, pid: 42},
		{name: "not-created-with-exit-code", state: NotCreated, exitCode: new(0)},
		{name: "exited-without-process", state: Exited, exitCode: new(0)},
		{name: "exited-without-wait", state: Exited, pid: 42},
		{name: "exited-without-either", state: Exited},
		{name: "unknown-with-proof", state: Unknown},
		{name: "running-with-proof", state: Running, pid: 42},
	} {
		t.Run(test.name, func(t *testing.T) {
			observation := Observation{AttemptRef: AttemptRef{AttemptID: ref.AttemptID, Epoch: ref.Epoch, RunnerID: ref.RunnerID}, State: test.state, PID: test.pid, ExitCode: test.exitCode, ProofID: "original-proof"}
			receipt, err := observation.ExitReceipt()
			if test.valid {
				if err != nil || !receipt.matches(observation) || receipt.State != test.state {
					t.Fatalf("valid terminal observation lost its proof: %+v %v", receipt, err)
				}
			} else if !errors.Is(err, ErrUnknown) || receipt != (ExitReceipt{}) {
				t.Fatalf("illegal terminal observation acquired release authority: %+v %v", receipt, err)
			}
		})
	}
}

func TestStateDirectoryOwnsTheAuthorityLock(t *testing.T) {
	directory := t.TempDir()
	server, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
	defer server.Close()
	formerLock := filepath.Join(directory, "authority.lock")
	_, err = os.Stat(formerLock)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "authority still depends on an unlinkable lock file")
	testcheck.NoError(t, os.WriteFile(formerLock, nil, 0600))
	testcheck.NoError(t, os.Remove(formerLock))
	if replacement, err := Open(Config{Directory: directory}); err == nil {
		_ = replacement.Close()
		t.Fatal("unlinking a directory entry created a second owner")
	}
}

func TestRenamedAuthorityRetainsOriginalJournalAndCleanup(t *testing.T) {
	parent := t.TempDir()
	directory, retired := filepath.Join(parent, "current"), filepath.Join(parent, "original")
	server, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
	defer server.Close()
	testcheck.NoError(t, server.Fence(t.Context(), 1))
	request := launchFixture(t, server, "original-child", 1, t.TempDir())
	_, err = server.Launch(t.Context(), request)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Rename(directory, retired))
	if conflicting, err := Open(Config{Directory: retired}); err == nil {
		_ = conflicting.Close()
		t.Fatal("renaming the directory detached its original lock")
	}
	replacement, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
	defer replacement.Close()
	testcheck.NoError(t, replacement.Fence(t.Context(), 10))
	testcheck.ErrorIs(t, server.Fence(t.Context(), 2), ErrFenced, "original server accepted replacement pathname")
	exit, err := server.CloseAttempt(t.Context(), request.AttemptRef)
	if err != nil || exit.State != Exited {
		t.Fatalf("original child lost cleanup after directory rename: %+v %v", exit, err)
	}
	receipt, err := exit.ExitReceipt()
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.AcknowledgeExit(t.Context(), receipt))
	if observed, err := server.Inspect(t.Context(), request.AttemptRef); err != nil || observed.ProofID != exit.ProofID {
		t.Fatalf("original receipt was not retained: %+v %v", observed, err)
	}
	_, err = replacement.Inspect(t.Context(), request.AttemptRef)
	testcheck.ErrorIs(t, err, ErrNotFound, "original cleanup wrote into replacement authority")
	journal, err := loadJournal(replacement.directory, replacement.config.MaxAttempts)
	if err != nil || journal.Epoch != 10 || len(journal.Attempts) != 0 {
		t.Fatalf("old authority overwrote replacement journal: %+v %v", journal, err)
	}
	entries, err := os.ReadDir(retired)
	testcheck.NoError(t, err)
	for _, entry := range entries {
		if entry.Name() != journalFilename && entry.Name() != receiptDirectory {
			t.Fatalf("original cleanup left a snapshot or temporary record: %s", entry.Name())
		}
	}
}

func TestDaemonKeepsTheOriginalProcessAuthorityAndJoinsItsExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	executable := filepath.Join(t.TempDir(), "frame-runner")
	build := exec.CommandContext(ctx, "go", "build", "-o", executable, "../../cmd/frame-runner")
	build.Env = append(os.Environ(), "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, output)
	}
	directory, err := os.MkdirTemp("", "frame-daemon-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	config := DaemonConfig{Executable: executable, Directory: directory, StartTimeout: 5 * time.Second}
	original, err := NewDaemon(config)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		wait, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		testcheck.Check(t, original.Close(wait))
	})
	_, err = os.Stat(filepath.Join(directory, "control.sock"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "constructor created an authority")
	var calls sync.WaitGroup
	identities := make(chan Identity, 12)
	failures := make(chan error, 12)
	for range 12 {
		calls.Go(func() {
			identity, err := original.Client().Identity(ctx)
			identities <- identity
			failures <- err
		})
	}
	calls.Wait()
	close(identities)
	close(failures)
	for err := range failures {
		testcheck.NoError(t, err)
	}
	var first Identity
	for identity := range identities {
		if first == (Identity{}) {
			first = identity
		}
		testcheck.Equal(t, identity, first, "concurrent callers created distinct authorities")
	}
	attached, err := NewDaemon(config)
	testcheck.NoError(t, err)
	if actual, err := attached.Client().Identity(ctx); err != nil || actual != first {
		t.Fatalf("reconnect replaced original authority: %+v %v", actual, err)
	}
	testcheck.NoError(t, attached.Close(ctx))
	_, err = original.Client().Identity(ctx)
	testcheck.ErrorIs(t, err, nil, "non-owner stopped the runner")
	_, err = attached.Client().Identity(ctx)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed client reopened")
	testcheck.NoError(t, original.Client().Fence(ctx, 1))
	request := launchFixture(t, original.Client(), "daemon-original", 1, t.TempDir())
	if actual, err := original.Client().Launch(ctx, request); err != nil || actual.State != Running {
		t.Fatalf("launch: %+v %v", actual, err)
	}
	if actual, err := original.Client().CloseAttempt(ctx, request.AttemptRef); err != nil || actual.State != Exited || actual.ProofID == "" {
		t.Fatalf("original child exit: %+v %v", actual, err)
	}
	withdrawn, stop := context.WithCancel(ctx)
	stop()
	_ = original.Close(withdrawn)
	// Cancellation only abandons the caller's wait. The original close must
	// finish without requiring a second caller to drive process termination.
	testcheck.Await(t, ctx, original.closeDone, "original.closeDone")
	testcheck.NoError(t, original.Close(ctx))
	client, err := NewClient(filepath.Join(directory, "control.sock"))
	testcheck.NoError(t, err)
	_, err = client.Identity(ctx)
	testcheck.Error(t, err, "original runner still served after its Wait completed")
}
