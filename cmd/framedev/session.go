package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Tangerg/frame/value"
)

// eventKind names one line of framedev's JSON event stream.
type eventKind string

const (
	operationEvent           eventKind = "operation"
	statusEvent              eventKind = "status"
	queryEvent               eventKind = "query"
	errorEvent               eventKind = "error"
	shutdownUnconfirmedEvent eventKind = "shutdown_unconfirmed"
	closedEvent              eventKind = "closed"
)

type event struct {
	Kind        eventKind   `json:"kind"`
	Operation   *reloadView `json:"operation,omitempty"`
	ObservedAt  time.Time   `json:"observedAt,omitzero"`
	Result      *value.JSON `json:"result,omitempty"`
	Error       string      `json:"error,omitempty"`
	Diagnostics *statusView `json:"diagnostics,omitempty"`
}

func errorEventOf(err error) event { return event{Kind: errorEvent, Error: err.Error()} }

// command is one line an interactive session reads from standard input.
type command string

const (
	statusCommand command = "status"
	reloadCommand command = "reload"
	queryCommand  command = "query"
	quitCommand   command = "quit"
)

const (
	commandTimeout  = 10 * time.Second
	shutdownTimeout = 15 * time.Second
)

// runMode decides when a development session ends on its own. It is the value
// of the -once flag.
type runMode uint8

const (
	// interactiveRun watches sources and reads commands until quit or interrupt.
	interactiveRun runMode = iota
	// singleRun ends once the initial reload has concluded.
	singleRun
)

func (m *runMode) Set(text string) error {
	once, err := strconv.ParseBool(text)
	if err != nil {
		return err
	}
	*m = interactiveRun
	if once {
		*m = singleRun
	}
	return nil
}

func (m runMode) String() string { return strconv.FormatBool(m == singleRun) }

func (runMode) IsBoolFlag() bool { return true }

// readCommands forwards input lines until the input ends or stop closes. A read
// failure also ends the commands, so it is reported as an error event.
func readCommands(input io.Reader, commands chan<- command, stop <-chan struct{}, emit func(event)) {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		select {
		case commands <- command(scanner.Text()):
		case <-stop:
			return
		}
	}
	if err := scanner.Err(); err != nil {
		emit(errorEventOf(fmt.Errorf("read commands: %w", err)))
	}
}

func runDevelopment(d *development, observed observedReload, mode runMode, state developmentState) error {
	operation, err := d.reload(observed, requestedReload)
	if err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	watching, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	commands := make(chan command)
	var initialDone <-chan struct{}
	switch mode {
	case singleRun:
		initialDone = operation.done
	case interactiveRun:
		go d.watch(watching)
		go readCommands(os.Stdin, commands, watching.Done(), d.emit)
	}
	var operationError error
	for {
		select {
		case <-initialDone:
			_, operationError = operation.wait(context.Background())
		case <-signals:
		case received := <-commands:
			if received != quitCommand {
				d.perform(watching, received)
				continue
			}
		}
		stopWatch()
		closing, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		released, err := d.close(closing)
		cancel()
		if !released {
			d.emit(event{Kind: shutdownUnconfirmedEvent, Error: err.Error()})
			fmt.Fprintf(os.Stderr, "State retained at %s; restore the original resource and interrupt again to rejoin shutdown.\n", state.path)
			initialDone = nil
			continue
		}
		closed := event{Kind: closedEvent}
		if err != nil {
			closed.Error = err.Error()
		}
		d.emit(closed)
		return state.release(errors.Join(operationError, err))
	}
}

// perform answers one interactive command other than quit. A query runs beside
// the session so a slow realm cannot hold later commands.
func (d *development) perform(watching context.Context, received command) {
	switch received {
	case statusCommand:
		ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
		defer cancel()
		d.emit(d.status(ctx))
	case reloadCommand:
		revision, err := d.observeReload()
		if err == nil {
			_, err = d.reload(revision, requestedReload)
		}
		if err != nil {
			d.emit(errorEventOf(err))
		}
	case queryCommand:
		go func() {
			ctx, cancel := context.WithTimeout(watching, commandTimeout)
			defer cancel()
			result, err := d.query(ctx)
			if err != nil {
				d.emit(errorEventOf(err))
				return
			}
			d.emit(event{Kind: queryEvent, Result: result})
		}()
	default:
		d.emit(event{Kind: errorEvent, Error: fmt.Sprintf("commands: %s, %s, %s, %s", statusCommand, reloadCommand, queryCommand, quitCommand)})
	}
}
