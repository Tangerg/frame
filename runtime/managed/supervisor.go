package managed

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	framehost "github.com/Tangerg/frame/runtime/host"
)

type runnerControl interface {
	Identity(context.Context) (string, error)
	Fence(context.Context, uint64) error
	Launch(context.Context, runner.LaunchRequest) (runner.Observation, error)
	Attach(context.Context, runner.AttemptRef) (io.ReadWriteCloser, error)
	Inspect(context.Context, runner.AttemptRef) (runner.Observation, error)
	CloseAttempt(context.Context, runner.AttemptRef) (runner.Observation, error)
	AcknowledgeExit(context.Context, runner.ExitReceipt) error
	ProveAbsent(context.Context, runner.AttemptRef) (runner.AbsenceProof, error)
}

// Supervisor connects a Driver to its runner.
type Supervisor struct {
	control runnerControl
	close   func(context.Context) error
}

// OpenLocal starts a runner inside this process. Its journal is temporary, so
// attempts that a crash leaves behind cannot be recovered. The standard error of
// the plugin processes goes to stderr. Nil discards it.
func OpenLocal(stderr *os.File) (*Supervisor, error) {
	server, client, err := runner.OpenTemporary(stderr)
	if err != nil {
		return nil, err
	}
	return &Supervisor{control: client, close: server.CloseContext}, nil
}

// DialSupervisor connects to a runner that something else starts and stops.
func DialSupervisor(endpoint string) (*Supervisor, error) {
	client, err := runner.NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	return &Supervisor{control: client}, nil
}

// NewDaemon starts the installed runner when it is first needed. Close stops
// it, unless another process had started it. The standard error of the runner and
// of the plugin processes goes to stderr. Nil discards it. Do not pass a pipe:
// these processes can outlive this one, and most programs end when they write to
// a pipe without a reader.
func NewDaemon(executable, directory string, startTimeout time.Duration, stderr *os.File) (*Supervisor, error) {
	daemon, err := runner.NewDaemon(runner.DaemonConfig{Executable: executable, Directory: directory, StartTimeout: startTimeout, Stderr: stderr})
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

func (s *Supervisor) Identity(ctx context.Context) (string, error) { return s.control.Identity(ctx) }

type ProcessState string

const (
	ProcessStarting   = ProcessState(runner.Starting)
	ProcessRunning    = ProcessState(runner.Running)
	ProcessNotCreated = ProcessState(runner.NotCreated)
	ProcessExited     = ProcessState(runner.Exited)
	ProcessUnknown    = ProcessState(runner.Unknown)
)

// Observation has an Exit once the process has provably exited or was never
// created. Reason explains the state to a person.
type Observation struct {
	State  ProcessState
	Reason string
	Exit   *framehost.ExitProof
}

func (s *Supervisor) Observe(ctx context.Context, attempt framehost.Attempt) (Observation, error) {
	observed, err := s.control.Inspect(ctx, runnerAttempt(attempt))
	if err != nil {
		return Observation{}, err
	}
	result := Observation{State: ProcessState(observed.State), Reason: observed.Reason}
	if observed.State == runner.Exited || observed.State == runner.NotCreated {
		proof, err := runnerExitProof(attempt, observed)
		if err != nil {
			return Observation{}, err
		}
		result.Exit = &proof
	}
	return result, nil
}
