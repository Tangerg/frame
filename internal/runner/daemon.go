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
	client        *Client
	config        DaemonConfig
	ready         chan struct{}
	err           error
	mu            sync.Mutex
	closing       bool
	command       *exec.Cmd
	exited        chan struct{}
	exitErr       error
	closeRequests chan chan error
	closeDone     chan struct{}
	closeErr      error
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
	daemon := &Daemon{client: client, config: config, closeRequests: make(chan chan error), closeDone: make(chan struct{})}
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
	if d.ready == nil {
		d.ready = make(chan struct{})
		go func() {
			owner, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.config.StartTimeout)
			defer cancel()
			d.err = d.start(owner)
			close(d.ready)
		}()
	}
	d.mu.Unlock()
	if _, err := frame.AwaitCompletion(ctx, d.ready); err != nil {
		return err
	}
	return d.err
}

func (d *Daemon) start(ctx context.Context) error {
	// Probing the endpoint must not wait for the startup that runs this probe.
	direct := Client{socket: d.client.socket}
	_, err := direct.Identity(ctx)
	if err == nil {
		return nil
	}
	// Only a missing listener authorizes starting an authority. A malformed
	// response, denied socket or unknown transport failure is not absence.
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	command := exec.Command(d.config.Executable, "--"+DirectoryFlag, d.config.Directory, "--"+SocketFlag, d.client.socket)
	if err := detachDaemon(command); err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	d.command = command
	d.exited = make(chan struct{})
	go func() { d.exitErr = command.Wait(); close(d.exited) }()
	ticker := time.NewTicker(readinessPollInterval)
	defer ticker.Stop()
	for {
		_, err := direct.Identity(ctx)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
			return err
		}
		select {
		case <-ctx.Done():
			return frame.ContextError(ctx)
		case <-d.exited:
			return errors.Join(errors.New("runner: original daemon exited before readiness"), d.exitErr)
		case <-ticker.C:
		}
	}
}

// Close stops only the daemon this object actually created, after joining its
// startup. A connected pre-existing authority is left with its original owner.
// Consumers order this after all Host resources have actual release proof.
// A later call advances the same shutdown if the daemon retained an unconfirmed
// release; cancellation abandons only this caller's wait.
func (d *Daemon) Close(ctx context.Context) error {
	result := make(chan error, 1)
	d.mu.Lock()
	first := !d.closing
	if first {
		d.closing = true
		go func() {
			if d.ready != nil {
				d.closeErr = d.closeOriginal(result)
			}
			close(d.closeDone)
		}()
	}
	d.mu.Unlock()
	if !first {
		select {
		case <-d.closeDone:
			return d.closeErr
		case d.closeRequests <- result:
		case <-ctx.Done():
			return d.awaitShutdown(ctx, nil)
		}
	}
	return d.awaitShutdown(ctx, result)
}

func (d *Daemon) awaitShutdown(ctx context.Context, result <-chan error) error {
	var observed error
	select {
	case <-d.closeDone:
		return d.closeErr
	case observed = <-result:
	case <-ctx.Done():
		select {
		case observed = <-result:
		default:
			observed = frame.ContextError(ctx)
		}
	}
	// An observed process exit settles the original shutdown even if this
	// waiter also received a diagnostic from a stop request.
	select {
	case <-d.closeDone:
		return d.closeErr
	default:
		return observed
	}
}

func (d *Daemon) closeOriginal(result chan error) error {
	<-d.ready
	if d.command == nil {
		return nil
	}
	stopIssued := false
	for {
		select {
		case <-d.exited:
			// Startup can end before the executable installs a signal handler. Only
			// normalize our delivered stop after the original Wait proves that exit.
			if stopIssued && interruptedExit(d.exitErr) {
				return nil
			}
			return d.exitErr
		default:
		}
		err := d.command.Process.Signal(os.Interrupt)
		if err == nil {
			stopIssued = true
		} else if !errors.Is(err, os.ErrProcessDone) {
			result <- err
		}
		select {
		case <-d.exited:
		case result = <-d.closeRequests:
		}
	}
}
