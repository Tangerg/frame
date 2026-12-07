package managed

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

type runnerControl interface {
	Identity(context.Context) (runner.Identity, error)
	Fence(context.Context, uint64) error
	// Launch given a done context must not dispatch: it returns the request's
	// non-dispatch proof. The Driver relies on this while creation is queued.
	Launch(context.Context, runner.LaunchRequest) (runner.LaunchResult, error)
	// Attach returns a stream whose Close is idempotent and safe to call
	// concurrently: cancellation and session shutdown both close it.
	Attach(context.Context, runner.AttemptRef) (io.ReadWriteCloser, error)
	Inspect(context.Context, runner.AttemptRef) (runner.Observation, error)
	CloseAttempt(context.Context, runner.AttemptRef) (runner.Observation, error)
	AcknowledgeExit(context.Context, runner.ExitReceipt) error
	ProveAbsent(context.Context, runner.AttemptRef) (runner.AbsenceProof, error)
}

// Supervisor binds the driver to one source of process evidence.
type Supervisor struct {
	control runnerControl
	close   func(context.Context) error
}

// OpenLocal owns a temporary journal and joins the original server before removing it.
func OpenLocal(stderr *os.File) (_ *Supervisor, returned error) {
	directory, err := os.MkdirTemp("", "frame-runner-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if returned != nil {
			returned = errors.Join(returned, os.RemoveAll(directory))
		}
	}()
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(resolved, "control")
	client, err := runner.NewClient(socket)
	if err != nil {
		return nil, err
	}
	server, err := runner.Open(runner.Config{Directory: directory, Stderr: stderr})
	if err != nil {
		return nil, err
	}
	listener, err := server.Listen(socket)
	if err != nil {
		return nil, errors.Join(err, server.Close())
	}
	served := make(chan struct{})
	var serveErr error
	go func() { serveErr = server.Serve(context.Background(), listener); close(served) }()
	var mu sync.Mutex
	var removed bool
	return &Supervisor{control: client, close: func(ctx context.Context) error {
		if err := server.CloseContext(ctx); err != nil {
			return err
		}
		<-served
		mu.Lock()
		defer mu.Unlock()
		if errors.Is(serveErr, context.Canceled) || errors.Is(serveErr, frame.ErrClosed) {
			serveErr = nil
		}
		if !removed {
			if err := os.RemoveAll(directory); err != nil {
				return errors.Join(serveErr, err)
			}
			removed = true
		}
		return serveErr
	}}, nil
}

// DialSupervisor connects to a runner whose startup and shutdown belong to its operator.
func DialSupervisor(endpoint string) (*Supervisor, error) {
	client, err := runner.NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	return &Supervisor{control: client}, nil
}

// NewDaemon starts the installed runner on first use and joins it on Close.
func NewDaemon(executable, directory string, startTimeout time.Duration) (*Supervisor, error) {
	daemon, err := runner.NewDaemon(runner.DaemonConfig{Executable: executable, Directory: directory, StartTimeout: startTimeout})
	if err != nil {
		return nil, err
	}
	return &Supervisor{control: daemon.Client(), close: daemon.Close}, nil
}

func (s *Supervisor) Close(ctx context.Context) error {
	if s.close == nil {
		return nil
	}
	return s.close(ctx)
}

func (s *Supervisor) Identity(ctx context.Context) (string, error) {
	identity, err := s.control.Identity(ctx)
	return identity.ID, err
}

// ProcessState is the original runner's view of one attempt's direct child.
type ProcessState string

const (
	ProcessStarting   = ProcessState(runner.Starting)
	ProcessRunning    = ProcessState(runner.Running)
	ProcessNotCreated = ProcessState(runner.NotCreated)
	ProcessExited     = ProcessState(runner.Exited)
	ProcessUnknown    = ProcessState(runner.Unknown)
)

// Observation reports the original runner's state. Only a verified terminal receipt supplies Exit.
type Observation struct {
	State ProcessState
	Exit  *framehost.ExitProof
}

func (s *Supervisor) Observe(ctx context.Context, attempt framehost.Attempt) (Observation, error) {
	ref := runnerAttempt(attempt)
	observed, err := s.control.Inspect(ctx, ref)
	if err != nil {
		return Observation{}, err
	}
	if observed.AttemptRef != ref {
		return Observation{}, runner.ErrUnknown
	}
	result := Observation{State: ProcessState(observed.State)}
	if observed.State == runner.Exited || observed.State == runner.NotCreated {
		proof, err := runnerExitProof(attempt, observed)
		if err != nil {
			return Observation{}, err
		}
		result.Exit = &proof
	}
	return result, nil
}
