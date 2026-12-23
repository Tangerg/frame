package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
)

// DaemonConfig identifies a separately packaged runner executable and its
// private state. Starting the authority never launches a plugin attempt.
type DaemonConfig struct {
	Executable   string
	Directory    string
	StartTimeout time.Duration
}

// Daemon joins one original startup. The process remains the authority after
// this client or its Host exits; a later Host connects to its original journal.
type Daemon struct {
	client *Client
	config DaemonConfig

	mu      sync.Mutex
	closing bool
	// startup is nil until the first control request. Its result is the process
	// that this Daemon created, ready or not, and nil when another runner already
	// serves the directory.
	startup *operation.Completion[*daemonProcess]
}

// The runner executable's command line belongs to this package: Daemon starts
// it with these flags, and cmd/frame-runner parses exactly the same names.
const (
	DirectoryFlag = "directory"
	SocketFlag    = "socket"
)

const (
	readinessPollInterval = 10 * time.Millisecond
	controlSocketName     = "control.sock"
)

func NewDaemon(config DaemonConfig) (*Daemon, error) {
	if !filepath.IsAbs(config.Executable) || !filepath.IsAbs(config.Directory) || config.StartTimeout <= 0 {
		return nil, errors.New("runner: daemon requires absolute executable and directory and startup limit")
	}
	socket := filepath.Join(config.Directory, controlSocketName)
	client, err := NewClient(socket)
	if err != nil {
		return nil, err
	}
	daemon := &Daemon{client: client, config: config}
	client.ready = daemon.ensureStarted
	return daemon, nil
}

// Client sends control requests that first join this daemon's startup.
func (d *Daemon) Client() *Client { return d.client }

func (d *Daemon) ensureStarted(ctx context.Context) error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return frame.ErrClosed
	}
	if d.startup == nil {
		d.startup = operation.NewCompletion[*daemonProcess]()
		go func() {
			owner, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.config.StartTimeout)
			defer cancel()
			d.startup.Complete(d.start(owner))
		}()
	}
	startup := d.startup
	d.mu.Unlock()
	_, err := startup.Wait(ctx)
	return err
}

func (d *Daemon) start(ctx context.Context) (*daemonProcess, error) {
	// Probing the endpoint must not wait for the startup that runs this probe.
	direct := Client{socket: d.client.socket}
	if _, err := direct.Identity(ctx); !listenerMissing(err) {
		return nil, err
	}
	process, err := startDaemonProcess(exec.Command(d.config.Executable, "--"+DirectoryFlag, d.config.Directory, "--"+SocketFlag, d.client.socket))
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(readinessPollInterval)
	defer ticker.Stop()
	for {
		if _, err := direct.Identity(ctx); !listenerMissing(err) {
			return process, err
		}
		select {
		case <-ctx.Done():
			return process, frame.ContextError(ctx)
		case <-process.exited.Done():
			_, err := process.exited.Wait(ctx)
			return process, errors.Join(errors.New("runner: original daemon exited before readiness"), err)
		case <-ticker.C:
		}
	}
}

// Only a missing listener authorizes starting an authority. A malformed
// response, denied socket or unknown transport failure is not absence.
func listenerMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// Close stops only the daemon this object actually created, after joining its
// startup. A connected pre-existing authority is left with its original owner.
// Consumers order this after all Host resources have actual release proof.
// A daemon that could not confirm its own release waits to be stopped again, so
// every call asks; cancellation abandons only this caller's wait.
func (d *Daemon) Close(ctx context.Context) error {
	d.mu.Lock()
	d.closing = true
	startup := d.startup
	d.mu.Unlock()
	if startup == nil {
		return nil
	}
	if _, err := operation.Await(ctx, startup.Done()); err != nil {
		// Nobody else would stop a process that this startup still creates.
		go func() {
			if process, _ := startup.Wait(context.Background()); process != nil {
				_ = process.requestStop()
			}
		}()
		return err
	}
	process, _ := startup.Wait(ctx)
	if process == nil {
		return nil
	}
	if err := process.requestStop(); err != nil {
		return err
	}
	return process.waitStopped(ctx)
}

// daemonProcess is a runner that its Daemon created and may stop.
type daemonProcess struct {
	command *exec.Cmd
	exited  *operation.Completion[struct{}]

	mu sync.Mutex
	// interrupted records that a stop request reached the process.
	interrupted bool
}

func startDaemonProcess(command *exec.Cmd) (*daemonProcess, error) {
	if err := detachDaemon(command); err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	process := &daemonProcess{command: command, exited: operation.NewCompletion[struct{}]()}
	go func() { process.exited.Complete(struct{}{}, command.Wait()) }()
	return process, nil
}

func (p *daemonProcess) requestStop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.command.Process.Signal(os.Interrupt)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	p.interrupted = p.interrupted || err == nil
	return err
}

// A stop request can arrive before the executable installs its signal handler.
// Only a request that this object delivered makes that exit an ordinary one.
func (p *daemonProcess) waitStopped(ctx context.Context) error {
	_, err := p.exited.Wait(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.interrupted && interruptedExit(err) {
		return nil
	}
	return err
}
