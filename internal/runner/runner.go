// Package runner owns actual local child processes by durable attempt identity.
// It has no installation, binding-selection or business-result authority.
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
	ErrUnknown  = fmt.Errorf("runner: original process ownership is unknown: %w", frame.ErrUnconfirmedRelease)
	ErrConflict = errors.New("runner: attempt identity conflict")
	ErrFenced   = errors.New("runner: creation domain is fenced")
	ErrAttached = errors.New("runner: attempt already attached")
	ErrNotFound = errors.New("runner: attempt does not exist")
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

// presence states whether an observation must carry, must omit or may carry
// one member of its evidence.
type presence uint8

const (
	absent presence = iota
	present
	either
)

func (p presence) admits(carried bool) bool { return p == either || (p == present) == carried }

type observationEvidence struct{ pid, exitCode, proof presence }

// evidence is the single statement of what each state carries. A runner that
// lost its wait identity may still report the PID it last observed.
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
	evidence, known := o.State.evidence()
	if !known || o.AttemptRef.Validate() != nil || o.PID < 0 {
		return frame.ErrInvalid
	}
	if !evidence.pid.admits(o.PID != 0) || !evidence.exitCode.admits(o.ExitCode != nil) || !evidence.proof.admits(o.ProofID != "") {
		return frame.ErrInvalid
	}
	if evidence.proof == present && !frame.ValidName(o.ProofID) {
		return frame.ErrInvalid
	}
	return nil
}

func (o Observation) clone() Observation {
	if o.ExitCode != nil {
		o.ExitCode = new(*o.ExitCode)
	}
	return o
}

type Identity struct {
	ID     string `json:"id"`
	Epoch  uint64 `json:"epoch"`
	Fenced bool   `json:"fenced"`
}

func (i Identity) validate() error {
	if !frame.ValidName(i.ID) || i.Epoch == 0 && !i.Fenced {
		return frame.ErrInvalid
	}
	return nil
}

func (s *Server) Identity(_ context.Context) (Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() {
		return Identity{}, frame.ErrClosed
	}
	return Identity{ID: s.id, Epoch: s.journal.Epoch, Fenced: s.phase != authorityAdmitting}, nil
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
	config    Config
	id        string
	directory *os.Root
	lock      *os.File
	mu        sync.Mutex
	journal   journal
	processes map[string]*process
	listener  *controlListener
	phase     authorityPhase
	// Admission reads shutdown even while its attempt holds mu across a process
	// or journal operation.
	shutdown *operation.Retryable[error]
	// temporary outlives the authority inside it, whose own close diagnostic is
	// releaseErr until that directory is gone too.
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
		return nil, fmt.Errorf("runner: acquire directory authority: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	journal, err := loadJournal(directory, config.MaxAttempts)
	if err != nil {
		return nil, fmt.Errorf("runner: load original journal: %w", err)
	}
	server := &Server{
		config: config, id: rand.Text(), directory: directory, lock: lock, journal: journal,
		processes: make(map[string]*process),
	}
	server.shutdown = operation.NewRetryable(server.release)
	if err := server.restoreReceipts(); err != nil {
		return nil, fmt.Errorf("runner: restore original receipts: %w", err)
	}
	if err := server.persist(); err != nil {
		return nil, fmt.Errorf("runner: commit original journal: %w", err)
	}
	return server, nil
}

func (c Config) resolve() (Config, error) {
	if c.Directory == "" {
		return c, errors.New("runner: state directory is required")
	}
	var err error
	if c.MaxAttempts, err = frame.ResolveLimit("runner attempts", c.MaxAttempts, defaultMaxAttempts); err != nil {
		return c, err
	}
	if c.MaxControlConnections, err = frame.ResolveLimit("runner control connections", c.MaxControlConnections, defaultControlConnections); err != nil {
		return c, err
	}
	if c.MaxExecutableBytes, err = frame.ResolveLimit("runner executable bytes", c.MaxExecutableBytes, defaultMaxExecutableBytes); err != nil {
		return c, err
	}
	if c.ControlTimeout, err = frame.ResolveLimit("runner control timeout", c.ControlTimeout, defaultControlTimeout); err != nil {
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

// Fence settles all earlier Launch entries before advancing the creation epoch.
// Existing processes keep their original close and wait path. It never kills a
// PID recovered from disk, nor permits a missing old attempt to be recreated.
func (s *Server) Fence(_ context.Context, epoch uint64) error {
	if err := (fenceRequest{Epoch: epoch}).Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() || epoch < s.journal.Epoch {
		return ErrFenced
	}
	if err := s.verifyDirectory(); err != nil {
		return err
	}
	if epoch == s.journal.Epoch && s.phase != authorityFencing {
		if s.phase == authorityAdmitting {
			return nil
		}
		return ErrFenced
	}
	// Persistence can lose its acknowledgement after replacing the journal.
	// Keep the new epoch sealed and retryable without reopening its predecessor.
	s.phase = authorityFencing
	s.journal.Epoch = epoch
	if err := s.persist(); err != nil {
		return err
	}
	s.phase = authorityAdmitting
	return nil
}

func (s *Server) requireNewEpoch() {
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
	if previous, found, err := s.replayLaunch(request, digest); err != nil || found {
		return previous, err
	}
	if err := s.admitLaunchLocked(ctx, request); err != nil {
		return Observation{}, err
	}
	observation := Observation{AttemptRef: request.AttemptRef, State: Starting}
	full := len(s.journal.Attempts) >= s.config.MaxAttempts
	s.journal.Attempts[request.AttemptID] = storedAttempt{Observation: observation, RequestDigest: digest}
	if full {
		return s.failedStart(request.AttemptID, "outstanding attempt capacity reached", frame.ErrCapacity)
	}
	if err := s.persist(); err != nil {
		s.requireNewEpoch()
		return s.failedStart(request.AttemptID, "attempt reservation failed", err)
	}
	path, err := s.snapshotExecutable(request)
	if err != nil {
		return s.failedStart(request.AttemptID, "executable verification failed", err)
	}
	started := false
	defer func() {
		if !started {
			err = errors.Join(err, s.releaseExecutable(path))
		}
	}()
	if err := frame.ContextError(ctx); err != nil {
		return s.failedStart(request.AttemptID, "launch canceled before process creation", err)
	}
	if err := s.verifyDirectory(); err != nil {
		return s.failedStart(request.AttemptID, "authority directory replaced before process creation", err)
	}
	live, reason, spawnErr := spawn(filepath.Join(s.config.Directory, path), request, s.config)
	if live == nil {
		return s.failedStart(request.AttemptID, reason, spawnErr)
	}
	started = true
	s.processes[request.AttemptID] = live
	observation.State = Running
	observation.PID = live.command.Process.Pid
	record := s.journal.Attempts[request.AttemptID]
	record.Observation = observation
	s.journal.Attempts[request.AttemptID] = record
	launchErr := errors.Join(spawnErr, s.persist())
	if launchErr != nil {
		s.requireNewEpoch()
		launchErr = errors.Join(launchErr, live.requestClose())
	}
	go s.wait(request.AttemptID, live, path)
	if launchErr != nil {
		return observation, errors.Join(ErrUnknown, launchErr)
	}
	return observation, nil
}

// admitLaunchLocked refuses a request this runner may not dispatch: another
// runner's or epoch's attempt, a fenced authority or a replaced directory.
func (s *Server) admitLaunchLocked(ctx context.Context, request LaunchRequest) error {
	if s.shutdown.Started() || s.phase != authorityAdmitting || request.RunnerID != s.id || request.Epoch != s.journal.Epoch {
		return ErrFenced
	}
	if err := s.verifyDirectory(); err != nil {
		return err
	}
	return frame.ContextError(ctx)
}

// A diagnostic copy pipe could stall before Attach or make Wait depend on a
// descendant that inherited the descriptor. A trusted caller may supply a file.
func spawn(path string, request LaunchRequest, config Config) (*process, string, error) {
	command := exec.Command(path, request.Args...)
	// Multi-call executables select their operation from the approved command name.
	command.Args[0] = request.Command
	// A nil Env would inherit the runner's environment.
	command.Env = append([]string{}, request.Env...)
	command.Dir = request.Directory
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, "stdin creation failed", err
	}
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, "stdout creation failed", err
	}
	command.Stdout = stdoutWriter
	if config.Stderr != nil {
		command.Stderr = config.Stderr
	}
	group, err := config.createGroup()
	if err != nil {
		return nil, "process group creation failed", errors.Join(err, stdin.Close(), stdout.Close(), stdoutWriter.Close())
	}
	if group != nil {
		err = group.start(command)
	} else {
		err = command.Start()
	}
	_ = stdoutWriter.Close()
	if command.Process == nil {
		_ = stdin.Close()
		_ = stdout.Close()
		if group != nil {
			err = errors.Join(err, group.remove())
		}
		return nil, "process creation failed", err
	}
	live := &process{command: command, group: group, kill: func() error { return requestChildTermination(command) }, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	if group != nil {
		live.kill = func() error { return group.kill(command) }
	}
	return live, "", err
}

func (s *Server) replayLaunch(request LaunchRequest, digest framevalue.Digest) (Observation, bool, error) {
	old, found, err := s.lookupAttempt(request.AttemptID)
	if err != nil || !found {
		return Observation{}, false, err
	}
	if old.Observation.AttemptRef != request.AttemptRef || old.RequestDigest != digest {
		return Observation{}, true, ErrConflict
	}
	if live := s.processes[request.AttemptID]; live != nil && !slices.Equal(live.command.Env, request.Env) {
		return Observation{}, true, ErrConflict
	}
	observation, err := s.observeAttempt(old)
	return observation, true, err
}

func (s *Server) Inspect(_ context.Context, ref AttemptRef) (Observation, error) {
	if err := ref.Validate(); err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inspect(ref)
}

func (s *Server) inspect(ref AttemptRef) (Observation, error) {
	item, err := s.originalAttempt(ref)
	if err != nil {
		return Observation{}, err
	}
	return s.observeAttempt(item)
}

func (s *Server) observeAttempt(item storedAttempt) (Observation, error) {
	if item.uncommitted {
		if err := s.persist(); err != nil {
			s.requireNewEpoch()
			return Observation{AttemptRef: item.Observation.AttemptRef, State: Unknown, Reason: "terminal observation is not durable"}, errors.Join(ErrUnknown, err)
		}
	}
	return item.Observation.clone(), nil
}

func (s *Server) CloseAttempt(ctx context.Context, ref AttemptRef) (Observation, error) {
	if err := ref.Validate(); err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	observation, err := s.inspect(ref)
	if err != nil {
		s.mu.Unlock()
		return observation, err
	}
	if observation.State == Unknown {
		s.mu.Unlock()
		return observation, ErrUnknown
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
	if err := live.requestClose(); err != nil {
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
	conclusion := directExit
	if exited && live.group != nil {
		err = live.group.awaitEmpty()
		exited = err == nil
		conclusion = live.group.conclusion()
	}
	var cleanupErr error
	if exited {
		cleanupErr = s.releaseExecutable(path)
	}
	s.mu.Lock()
	if exited && live.group != nil {
		cleanupErr = errors.Join(cleanupErr, live.group.remove())
	}
	item := s.journal.Attempts[id]
	if exited {
		item.Observation.State = Exited
		item.Observation.ExitCode = new(live.command.ProcessState.ExitCode())
		item.Observation.ProofID = rand.Text()
		item.Observation.Reason = conclusion
		if cleanupErr != nil {
			item.Observation.Reason += "; " + cleanupErr.Error()
		}
		delete(s.processes, id)
	} else {
		live.closeState = processWaitUnconfirmed
		s.requireNewEpoch()
		item.Observation.State = Unknown
		item.Observation.ExitCode = nil
		item.Observation.ProofID = ""
		item.Observation.Reason = "execution wait failed without an exit observation"
		if err != nil {
			item.Observation.Reason += ": " + err.Error()
		}
	}
	_, _ = s.publishTerminal(item.Observation)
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

func (s *Server) failedStart(id, reason string, cause error) (Observation, error) {
	item := s.journal.Attempts[id]
	item.Observation.State = NotCreated
	item.Observation.ProofID = rand.Text()
	item.Observation.Reason = reason
	observed, err := s.publishTerminal(item.Observation)
	return observed, errors.Join(cause, err)
}

func (s *Server) publishTerminal(observation Observation) (Observation, error) {
	item := s.journal.Attempts[observation.AttemptID]
	if item.Observation.AttemptRef != observation.AttemptRef || (item.Observation.State != Starting && item.Observation.State != Running) {
		return Observation{}, ErrConflict
	}
	item.Observation = observation
	item.uncommitted = true
	s.journal.Attempts[observation.AttemptID] = item
	return s.observeAttempt(item)
}

// Directory handles keep persistence and cleanup on the original inode even
// after a pathname is replaced. Path-based process and socket creation must
// still refuse a directory that no longer names this authority.
func (s *Server) verifyDirectory() error {
	original, err := s.directory.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(s.config.Directory)
	if err != nil || !os.SameFile(original, current) {
		s.requireNewEpoch()
		return errors.Join(ErrFenced, err)
	}
	return verifyAuthorityPath(s.config.Directory)
}
