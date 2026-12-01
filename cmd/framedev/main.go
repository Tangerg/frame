// Command framedev runs browser and process author projects through the
// Host's controlled development loop.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/value"
)

type event struct {
	Kind        string      `json:"kind"`
	Operation   *reloadView `json:"operation,omitempty"`
	ObservedAt  time.Time   `json:"observedAt,omitzero"`
	Result      *value.JSON `json:"result,omitempty"`
	Error       string      `json:"error,omitempty"`
	Diagnostics *statusView `json:"diagnostics,omitempty"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == processCommand {
		return runProcess(args[1:])
	}
	flags := flag.NewFlagSet("framedev", flag.ContinueOnError)
	generate := flags.String("generate", "", "write the development application wire projection")
	author := flags.String("author", ".", "browser author project directory")
	lockfile := flags.String("lockfile", "", "npm lockfile used to install the author build dependencies (default: package-lock.json in the author project)")
	realm := flags.String("realm", "examples/authoring/development/realm.mjs", "development application Realm program")
	state := flags.String("state", "", "empty private state directory (default: a new temporary directory)")
	once := flags.Bool("once", false, "build, prepare, query and close once")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("framedev expects flags only")
	}
	if *generate != "" {
		return writeDevelopmentWire(*generate)
	}
	authorPath, err := filepath.Abs(*author)
	if err != nil {
		return err
	}
	authorPath, err = filepath.EvalSymlinks(authorPath)
	if err != nil {
		return err
	}
	realmPath, err := filepath.Abs(*realm)
	if err != nil {
		return err
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return err
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		return err
	}
	lockfilePath := filepath.Join(authorPath, authorLockfile)
	if *lockfile != "" {
		lockfilePath, err = filepath.Abs(*lockfile)
		if err != nil {
			return err
		}
	}
	build := authorBuild{directory: authorPath, lockfile: lockfilePath, npm: npm, diagnostics: os.Stderr}
	if err := build.observeToolchain(node); err != nil {
		return err
	}
	if _, err := browserauthor.ReadFile(realmPath, browserauthor.MaxModuleBytes); err != nil {
		return err
	}
	statePath, err := freshState(*state)
	if err != nil {
		return err
	}
	build.state, err = filepath.EvalSymlinks(statePath)
	var observed observedReload
	if err == nil {
		observed, err = build.observeReload()
	}
	if err != nil {
		if *state == "" {
			err = errors.Join(err, os.RemoveAll(statePath))
		}
		return err
	}
	emit := eventEmitter()
	d, err := openDevelopment(options{build: build, node: node, realmScript: realmPath, emit: emit})
	if err != nil {
		if *state == "" {
			err = errors.Join(err, os.RemoveAll(statePath))
		}
		return err
	}
	return runDevelopment(d, observed, *once, statePath, *state == "")
}

func eventEmitter() func(event) {
	var writes sync.Mutex
	return func(value event) {
		writes.Lock()
		defer writes.Unlock()
		if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}

func runDevelopment(d *development, observed observedReload, once bool, statePath string, temporary bool) error {
	emit := d.emit
	operation, err := d.reload(observed, requestedReload)
	if err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	watching, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	if !once {
		go d.watch(watching)
	}
	commands := make(chan string)
	if !once {
		go func() {
			scanner := bufio.NewScanner(os.Stdin)
			for scanner.Scan() {
				select {
				case commands <- scanner.Text():
				case <-watching.Done():
					return
				}
			}
		}()
	}
	var initialDone <-chan struct{}
	if once {
		initialDone = operation.done
	}
	var operationError error
	for {
		select {
		case <-initialDone:
			_, operationError = operation.wait(context.Background())
		case <-signals:
		case command := <-commands:
			switch command {
			case "status":
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				result := d.status(ctx)
				cancel()
				emit(result)
				continue
			case "reload":
				revision, err := d.observeReload()
				if err == nil {
					_, err = d.reload(revision, requestedReload)
				}
				if err != nil {
					emit(event{Kind: "error", Error: err.Error()})
				}
				continue
			case "query":
				go func() {
					ctx, cancel := context.WithTimeout(watching, 10*time.Second)
					defer cancel()
					result, err := d.query(ctx)
					if err != nil {
						emit(event{Kind: "error", Error: err.Error()})
						return
					}
					emit(event{Kind: "query", Result: result})
				}()
				continue
			case "quit":
			default:
				emit(event{Kind: "error", Error: "commands: status, reload, query, quit"})
				continue
			}
		}
		stopWatch()
		closing, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		released, err := d.close(closing)
		cancel()
		if !released {
			emit(event{Kind: "shutdown_unconfirmed", Error: err.Error()})
			fmt.Fprintf(os.Stderr, "State retained at %s; restore the original resource and interrupt again to rejoin shutdown.\n", statePath)
			initialDone = nil
			continue
		}
		closed := event{Kind: "closed"}
		if err != nil {
			closed.Error = err.Error()
		}
		emit(closed)
		if temporary {
			return errors.Join(operationError, err, os.RemoveAll(statePath))
		}
		return errors.Join(operationError, err)
	}
}
