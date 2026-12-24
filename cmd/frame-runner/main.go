// Command frame-runner owns local plugin processes, which outlive the Host that
// started them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Tangerg/frame/internal/runner"
)

func main() {
	directory := flag.String(runner.DirectoryFlag, "", "state directory of the runner")
	cgroup := flag.String("cgroup-root", "", "Linux: delegated cgroup v2 directory; an exit then covers all children of a process")
	windowsJobs := flag.Bool("windows-jobs", false, "Windows: run each process in its own Job Object; an exit then covers all its children")
	socket := flag.String(runner.SocketFlag, "", "control endpoint in the state directory")
	flag.Parse()
	if err := run(runner.Config{Directory: *directory, CgroupRoot: *cgroup, WindowsJobs: *windowsJobs, Stderr: os.Stderr}, *socket); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(config runner.Config, socket string) error {
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stopping)
	return serve(config, socket, stopping, os.Stderr)
}

func serve(config runner.Config, socket string, stopping <-chan os.Signal, diagnostics io.Writer) error {
	server, err := runner.Open(config)
	if err != nil {
		return err
	}
	listener, err := server.Listen(socket)
	if err != nil {
		return errors.Join(err, shutdown(server, stopping, diagnostics))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listener) }()
	select {
	case <-stopping:
		cancel()
		err = <-served
	case err = <-served:
		cancel()
	}
	if errors.Is(err, context.Canceled) {
		err = nil
	}
	return errors.Join(err, shutdown(server, stopping, diagnostics))
}

func shutdown(server *runner.Server, stopping <-chan os.Signal, diagnostics io.Writer) error {
	for {
		err := server.Close()
		if !errors.Is(err, runner.ErrUnknown) {
			return err
		}
		fmt.Fprintf(diagnostics, "The runner cannot stop yet. Repair the cause and send the signal again: %v\n", err)
		<-stopping
	}
}
