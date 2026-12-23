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
	Identity(context.Context) (runner.Identity, error)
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
// attempts that a crash leaves behind cannot be recovered.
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
// it, unless another process had started it.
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

type ProcessState string

const (
	ProcessStarting   = ProcessState(runner.Starting)
	ProcessRunning    = ProcessState(runner.Running)
	ProcessNotCreated = ProcessState(runner.NotCreated)
	ProcessExited     = ProcessState(runner.Exited)
	ProcessUnknown    = ProcessState(runner.Unknown)
)

// Exit is set once the process has provably exited or was never created.
type Observation struct {
	State ProcessState
	Exit  *framehost.ExitProof
}

func (s *Supervisor) Observe(ctx context.Context, attempt framehost.Attempt) (Observation, error) {
	observed, err := s.control.Inspect(ctx, runnerAttempt(attempt))
	if err != nil {
		return Observation{}, err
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
