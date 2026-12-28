package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

var (
	ErrUnknown  = fmt.Errorf("runner: what became of the process is unknown: %w", frame.ErrUnconfirmedRelease)
	ErrConflict = errors.New("runner: conflict")
	ErrFenced   = errors.New("runner: fenced")
	ErrAttached = errors.New("runner: the attempt is already attached")
	ErrNotFound = errors.New("runner: unknown attempt")

	errRunnerClosed = fmt.Errorf("%w: the runner", frame.ErrClosed)
)

type State string

const (
	Starting   State = "starting"
	Running    State = "running"
	NotCreated State = "not_created"
	Exited     State = "exited"
	Unknown    State = "unknown"
)

type Observation struct {
	AttemptRef
	State    State  `json:"state"`
	PID      int    `json:"pid,omitzero"`
	ExitCode *int   `json:"exitCode,omitempty"`
	ProofID  string `json:"proofId,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type presence uint8

const (
	absent presence = iota
	present
	either
)

func (p presence) admits(carried bool) bool { return p == either || (p == present) == carried }

type observationEvidence struct{ pid, exitCode, proof presence }

func (s State) evidence() (observationEvidence, bool) {
	switch s {
	case Starting:
		return observationEvidence{}, true
	case Running:
		return observationEvidence{pid: present}, true
	case NotCreated:
		return observationEvidence{proof: present}, true
	case Exited:
		return observationEvidence{pid: present, exitCode: present, proof: present}, true
	case Unknown:
		return observationEvidence{pid: either}, true
	default:
		return observationEvidence{}, false
	}
}

func (o Observation) validate() error {
	if err := o.AttemptRef.Validate(); err != nil {
		return err
	}
	evidence, known := o.State.evidence()
	if !known || o.PID < 0 || !evidence.pid.admits(o.PID != 0) || !evidence.exitCode.admits(o.ExitCode != nil) || !evidence.proof.admits(o.ProofID != "") {
		return fmt.Errorf("%w: the state %q of the attempt %s does not fit its PID, exit code and proof", frame.ErrInvalid, o.State, o.AttemptID)
	}
	if evidence.proof == present {
		return frame.ValidateName("proof ID", o.ProofID)
	}
	return nil
}

func (o Observation) clone() Observation {
	if o.ExitCode != nil {
		o.ExitCode = new(*o.ExitCode)
	}
	return o
}

func (s *Server) Identity(_ context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() {
		return "", errRunnerClosed
	}
	return s.id, nil
}

type Config struct {
	Directory             string
	CgroupRoot            string
	WindowsJobs           bool
	Stderr                *os.File
	MaxAttempts           int
	MaxExecutableBytes    int64
	MaxControlConnections int
	ControlTimeout        time.Duration
}

type process struct {
	command    *exec.Cmd
	group      processGroup
	kill       func() error
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	attachment *attachment

	closeState processCloseState
	done       chan struct{}
}

const (
	defaultMaxAttempts        = 4096
	defaultMaxExecutableBytes = 512 << 20
)

type authorityPhase uint8

const (
	authorityFenced authorityPhase = iota
	authorityFencing
	authorityAdmitting
)

type Server struct {
	config     Config
	id         string
	directory  *os.Root
	lock       *os.File
	mu         sync.Mutex
	journal    journal
	processes  map[string]*process
	listener   *controlListener
	phase      authorityPhase
	shutdown   *operation.Retryable[error]
	temporary  *localfile.TemporaryDirectory
	releaseErr error
}

func Open(config Config) (_ *Server, err error) {
	config, err = config.resolve()
	if err != nil {
		return nil, err
	}
	directory, err := localfile.OpenRoot(config.Directory)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, directory.Close())
		}
	}()
	lock, err := localfile.LockDirectory(directory)
	if err != nil {
		return nil, fmt.Errorf("runner: lock the state directory: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	journal, err := loadJournal(directory, config.MaxAttempts)
	if err != nil {
		return nil, fmt.Errorf("runner: read the journal: %w", err)
	}
	server := &Server{
		config: config, id: rand.Text(), directory: directory, lock: lock, journal: journal,
		processes: make(map[string]*process),
	}
	server.shutdown = operation.NewRetryable(server.release)
	if err := server.restoreReceipts(); err != nil {
		return nil, fmt.Errorf("runner: read the exit receipts: %w", err)
	}
	// Nobody else has the server yet, so there is no lock to take.
	if err := server.persistLocked(); err != nil {
		return nil, fmt.Errorf("runner: write the journal: %w", err)
	}
	return server, nil
}

func (c Config) resolve() (Config, error) {
	if c.Directory == "" {
		return c, errors.New("runner: a state directory is required")
	}
	var err error
	if c.MaxAttempts, err = frame.ResolveLimit("MaxAttempts", c.MaxAttempts, defaultMaxAttempts); err != nil {
		return c, err
	}
	if c.MaxControlConnections, err = frame.ResolveLimit("MaxControlConnections", c.MaxControlConnections, defaultControlConnections); err != nil {
		return c, err
	}
	if c.MaxExecutableBytes, err = frame.ResolveLimit("MaxExecutableBytes", c.MaxExecutableBytes, defaultMaxExecutableBytes); err != nil {
		return c, err
	}
	if c.ControlTimeout, err = frame.ResolveLimit("ControlTimeout", c.ControlTimeout, defaultControlTimeout); err != nil {
		return c, err
	}
	if c.CgroupRoot != "" {
		c.CgroupRoot, err = filepath.Abs(c.CgroupRoot)
		if err != nil {
			return c, err
		}
		if err := validateCgroupRoot(c.CgroupRoot); err != nil {
			return c, err
		}
	}
	if c.WindowsJobs && !supportsWindowsJobs {
		return c, errWindowsJobUnavailable
	}
	directory, err := filepath.Abs(c.Directory)
	if err != nil {
		return c, err
	}
	if err := createAuthorityDirectory(directory); err != nil {
		return c, err
	}
	if c.Directory, err = filepath.EvalSymlinks(directory); err != nil {
		return c, err
	}
	return c, verifyAuthorityPath(c.Directory)
}

func (s *Server) Fence(_ context.Context, epoch uint64) error {
	if err := (fenceRequest{Epoch: epoch}).Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() || epoch < s.journal.Epoch {
		return s.fencedLocked(epoch)
	}
	if err := s.verifyDirectoryLocked(); err != nil {
		return err
	}
	if epoch == s.journal.Epoch && s.phase != authorityFencing {
		if s.phase == authorityAdmitting {
			return nil
		}
		return s.fencedLocked(epoch)
	}
	s.phase = authorityFencing
	s.journal.Epoch = epoch
	if err := s.persistLocked(); err != nil {
		return err
	}
	s.phase = authorityAdmitting
	return nil
}

func (s *Server) fencedLocked(epoch uint64) error {
	if s.shutdown.Started() {
		return fmt.Errorf("%w: the runner is closing", ErrFenced)
	}
	return fmt.Errorf("%w: the runner starts no process for epoch %d; its last epoch is %d", ErrFenced, epoch, s.journal.Epoch)
}

func (s *Server) requireNewEpochLocked() {
	if s.phase == authorityAdmitting {
		s.phase = authorityFenced
	}
}

func (s *Server) Launch(ctx context.Context, request LaunchRequest) (_ Observation, err error) {
	if err := request.Validate(); err != nil {
		return Observation{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return Observation{}, err
	}
	digest, err := request.durableIdentity()
	if err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, found, err := s.replayLaunchLocked(request, digest); err != nil || found {
		return previous, err
	}
	if err := s.admitLaunchLocked(ctx, request); err != nil {
		return Observation{}, err
	}
	observation := Observation{AttemptRef: request.AttemptRef, State: Starting}
	full := len(s.journal.Attempts) >= s.config.MaxAttempts
	s.journal.Attempts[request.AttemptID] = storedAttempt{Observation: observation, RequestDigest: digest}
	if full {
		return s.failedStartLocked(request.AttemptID, fmt.Errorf("%w: the runner already tracks %d attempts", frame.ErrCapacity, s.config.MaxAttempts))
	}
	if err := s.persistLocked(); err != nil {
		s.requireNewEpochLocked()
		return s.failedStartLocked(request.AttemptID, fmt.Errorf("runner: record the attempt: %w", err))
	}
	path, err := s.snapshotExecutable(request)
	if err != nil {
		return s.failedStartLocked(request.AttemptID, fmt.Errorf("runner: copy the executable: %w", err))
	}
	started := false
	defer func() {
		if !started {
			err = errors.Join(err, s.releaseExecutable(path))
		}
	}()
	if err := frame.ContextError(ctx); err != nil {
		return s.failedStartLocked(request.AttemptID, fmt.Errorf("runner: the launch was canceled before the process started: %w", err))
	}
	if err := s.verifyDirectoryLocked(); err != nil {
		return s.failedStartLocked(request.AttemptID, err)
	}
	live, spawnErr := spawn(filepath.Join(s.config.Directory, path), request, s.config)
	if live == nil {
		return s.failedStartLocked(request.AttemptID, fmt.Errorf("runner: start %s: %w", request.Command, spawnErr))
	}
	started = true
	s.processes[request.AttemptID] = live
	observation.State = Running
	observation.PID = live.command.Process.Pid
	record := s.journal.Attempts[request.AttemptID]
	record.Observation = observation
	s.journal.Attempts[request.AttemptID] = record
	launchErr := errors.Join(spawnErr, s.persistLocked())
	if launchErr != nil {
		s.requireNewEpochLocked()
		launchErr = errors.Join(launchErr, live.requestCloseLocked())
	}
	go s.wait(request.AttemptID, live, path)
	if launchErr != nil {
		return observation, errors.Join(ErrUnknown, launchErr)
	}
	return observation, nil
}

func (s *Server) admitLaunchLocked(ctx context.Context, request LaunchRequest) error {
	if request.RunnerID != s.id {
		return fmt.Errorf("%w: the attempt belongs to another runner", ErrFenced)
	}
	if s.shutdown.Started() || s.phase != authorityAdmitting || request.Epoch != s.journal.Epoch {
		return s.fencedLocked(request.Epoch)
	}
	if err := s.verifyDirectoryLocked(); err != nil {
		return err
	}
	return frame.ContextError(ctx)
}

func spawn(path string, request LaunchRequest, config Config) (*process, error) {
	command := exec.Command(path, request.Args...)
	// A multi-call program may select its operation by argv[0].
	command.Args[0] = request.Command
	// A nil Env would inherit the runner's environment.
	command.Env = append([]string{}, request.Env...)
	command.Dir = request.Directory
	if config.Stderr != nil {
		command.Stderr = config.Stderr
	}
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	command.Stdout = stdoutWriter
	group, err := config.createGroup()
	if err != nil {
		return nil, errors.Join(err, stdout.Close(), stdoutWriter.Close())
	}
	// Only Start closes the child's end of this pipe, so nothing may come between them.
	stdin, err := command.StdinPipe()
	if err == nil {
		err = group.start(command)
	}
	_ = stdoutWriter.Close()
	if command.Process == nil {
		return nil, errors.Join(err, stdout.Close(), group.remove())
	}
	return &process{command: command, group: group, kill: func() error { return group.kill(command) }, stdin: stdin, stdout: stdout, done: make(chan struct{})}, err
}

func (s *Server) replayLaunchLocked(request LaunchRequest, digest framevalue.Digest) (Observation, bool, error) {
	old, found, err := s.lookupAttemptLocked(request.AttemptID)
	if err != nil || !found {
		return Observation{}, false, err
	}
	live := s.processes[request.AttemptID]
	if old.Observation.AttemptRef != request.AttemptRef || old.RequestDigest != digest ||
		live != nil && !slices.Equal(live.command.Env, request.Env) {
		return Observation{}, true, fmt.Errorf("%w: attempt %s was launched with a different request", ErrConflict, request.AttemptID)
	}
	observation, err := s.observeAttemptLocked(old)
	return observation, true, err
}

func (s *Server) Inspect(_ context.Context, ref AttemptRef) (Observation, error) {
	if err := ref.Validate(); err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inspectLocked(ref)
}

func (s *Server) inspectLocked(ref AttemptRef) (Observation, error) {
	item, err := s.originalAttemptLocked(ref)
	if err != nil {
		return Observation{}, err
	}
	return s.observeAttemptLocked(item)
}

func (s *Server) observeAttemptLocked(item storedAttempt) (Observation, error) {
	if item.uncommitted {
		if err := s.persistLocked(); err != nil {
			s.requireNewEpochLocked()
			const reason = "the end of the process is not stored"
			return Observation{AttemptRef: item.Observation.AttemptRef, State: Unknown, Reason: reason}, fmt.Errorf("%w: %s: %w", ErrUnknown, reason, err)
		}
	}
	return item.Observation.clone(), nil
}

func (s *Server) CloseAttempt(ctx context.Context, ref AttemptRef) (Observation, error) {
	if err := ref.Validate(); err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	observation, err := s.inspectLocked(ref)
	if err != nil {
		s.mu.Unlock()
		return observation, err
	}
	if observation.State == Unknown {
		s.mu.Unlock()
		return observation, fmt.Errorf("%w: %s", ErrUnknown, observation.Reason)
	}
	if observation.State == Exited || observation.State == NotCreated {
		s.mu.Unlock()
		return observation, nil
	}
	live := s.processes[ref.AttemptID]
	if live == nil {
		s.mu.Unlock()
		return observation, ErrUnknown
	}
	if err := live.requestCloseLocked(); err != nil {
		s.mu.Unlock()
		return observation, err
	}
	done := live.done
	s.mu.Unlock()
	if _, err := operation.Await(ctx, done); err != nil {
		return observation, err
	}
	return s.Inspect(context.Background(), ref)
}

func (s *Server) wait(id string, live *process, path string) {
	err := live.command.Wait()
	_ = live.stdin.Close()
	exited := live.command.ProcessState != nil
	if exited {
		err = live.group.awaitEmpty()
		exited = err == nil
	}
	var cleanupErr error
	if exited {
		cleanupErr = s.releaseExecutable(path)
	}
	s.mu.Lock()
	item := s.journal.Attempts[id]
	if exited {
		cleanupErr = errors.Join(cleanupErr, live.group.remove())
		item.Observation.State = Exited
		item.Observation.ExitCode = new(live.command.ProcessState.ExitCode())
		item.Observation.ProofID = rand.Text()
		item.Observation.Reason = live.group.conclusion()
		if cleanupErr != nil {
			item.Observation.Reason += "; " + cleanupErr.Error()
		}
		delete(s.processes, id)
	} else {
		live.closeState = processWaitUnconfirmed
		s.requireNewEpochLocked()
		item.Observation.State = Unknown
		item.Observation.ExitCode = nil
		item.Observation.ProofID = ""
		item.Observation.Reason = "the runner could not wait for the end of the process: " + err.Error()
	}
	_, _ = s.publishTerminalLocked(item.Observation)
	if exited && live.stdout != nil {
		_ = live.stdout.Close()
		live.stdout = nil
	}
	if live.attachment != nil {
		live.attachment.closeUnconnected()
	}
	close(live.done)
	s.mu.Unlock()
}

func (s *Server) failedStartLocked(id string, cause error) (Observation, error) {
	item := s.journal.Attempts[id]
	item.Observation.State = NotCreated
	item.Observation.ProofID = rand.Text()
	item.Observation.Reason = cause.Error()
	observed, err := s.publishTerminalLocked(item.Observation)
	return observed, errors.Join(cause, err)
}

func (s *Server) publishTerminalLocked(observation Observation) (Observation, error) {
	item := s.journal.Attempts[observation.AttemptID]
	if item.Observation.AttemptRef != observation.AttemptRef || (item.Observation.State != Starting && item.Observation.State != Running) {
		return Observation{}, fmt.Errorf("%w: the attempt %s cannot end in the state %s", ErrConflict, observation.AttemptID, item.Observation.State)
	}
	item.Observation = observation
	item.uncommitted = true
	s.journal.Attempts[observation.AttemptID] = item
	return s.observeAttemptLocked(item)
}

func (s *Server) verifyDirectoryLocked() error {
	original, err := s.directory.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(s.config.Directory)
	if err != nil || !os.SameFile(original, current) {
		s.requireNewEpochLocked()
		return errors.Join(fmt.Errorf("%w: the state directory %s was replaced", ErrFenced, s.config.Directory), err)
	}
	return verifyAuthorityPath(s.config.Directory)
}
