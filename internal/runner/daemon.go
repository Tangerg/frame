package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
)

type DaemonConfig struct {
	Executable   string
	Directory    string
	StartTimeout time.Duration
	Stderr       *os.File
}

type Daemon struct {
	client *Client
	config DaemonConfig

	mu      sync.Mutex
	closing bool
	startup *operation.Completion[*daemonProcess]
}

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
		return nil, errors.New("runner: a daemon needs an absolute executable path, an absolute directory and a positive start timeout")
	}
	socket := filepath.Join(config.Directory, controlSocketName)
	client, err := NewClient(socket)
	if err != nil {
		return nil, err
	}
	daemon := &Daemon{client: client, config: config}
	client.ensureStarted = daemon.ensureStarted
	return daemon, nil
}

func (d *Daemon) Client() *Client { return d.client }

func (d *Daemon) ensureStarted(ctx context.Context) error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return fmt.Errorf("%w: the runner daemon", frame.ErrClosed)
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
	direct := Client{socket: d.client.socket}
	if _, err := direct.Identity(ctx); !listenerMissing(err) {
		return nil, err
	}
	command := exec.Command(d.config.Executable, "--"+DirectoryFlag, d.config.Directory, "--"+SocketFlag, d.client.socket)
	if d.config.Stderr != nil {
		command.Stderr = d.config.Stderr
	}
	process, err := startDaemonProcess(command)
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
			return process, errors.Join(fmt.Errorf("runner: %s ended before it was ready; its standard error shows the reason", d.config.Executable), err)
		case <-ticker.C:
		}
	}
}

func listenerMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func (d *Daemon) Close(ctx context.Context) error {
	d.mu.Lock()
	d.closing = true
	startup := d.startup
	d.mu.Unlock()
	if startup == nil {
		return nil
	}
	if _, err := operation.Await(ctx, startup.Done()); err != nil {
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

type daemonProcess struct {
	command *exec.Cmd
	exited  *operation.Completion[struct{}]

	mu          sync.Mutex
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

func (p *daemonProcess) waitStopped(ctx context.Context) error {
	_, err := p.exited.Wait(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.interrupted && interruptedExit(err) {
		return nil
	}
	return err
}
