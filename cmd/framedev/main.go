// Command framedev builds, runs and reloads a plugin project while its author
// edits it.
package main

import (
	jsonv1 "encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/internal/localfile"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const authorRealm = "realm.mjs"

func run(args []string) error {
	if len(args) > 0 && args[0] == processCommand {
		return runProcess(args[1:])
	}
	flags := flag.NewFlagSet("framedev", flag.ContinueOnError)
	generate := flags.String("generate", "", "write the TypeScript types of the Realm program to this file and exit")
	author := flags.String("author", ".", "directory of the browser project")
	lockfile := flags.String("lockfile", "", "npm lockfile of the build dependencies (default: "+authorLockfile+" in the project)")
	realm := flags.String("realm", "", "program that runs the units (default: "+authorRealm+" in the project)")
	requestedState := flags.String("state", "", "new directory for the database and the builds (default: a temporary one)")
	once := flags.Bool("once", false, "build, query and stop")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("framedev takes only options, not the argument %q", flags.Arg(0))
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
	realmPath := filepath.Join(authorPath, authorRealm)
	if *realm != "" {
		realmPath, err = filepath.Abs(*realm)
		if err != nil {
			return err
		}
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
	if _, err := localfile.ReadRegular(realmPath, maxAuthorInputBytes); err != nil {
		return err
	}
	state, err := claimState(*requestedState, "", "frame-development-")
	if err != nil {
		return err
	}
	d, observed, err := build.open(state, node, realmPath)
	if err != nil {
		return state.release(err)
	}
	return runDevelopment(d, observed, *once, state)
}

func (b authorBuild) open(state developmentState, node, realm string) (*development, observedReload, error) {
	b.state = state.path
	observed, err := b.observeReload()
	if err != nil {
		return nil, observedReload{}, err
	}
	d, err := openDevelopment(options{build: b, node: node, realmScript: realm, emit: eventEmitter()})
	return d, observed, err
}

func eventEmitter() func(event) {
	var writes sync.Mutex
	return func(value event) {
		writes.Lock()
		defer writes.Unlock()
		if err := jsonv1.NewEncoder(os.Stdout).Encode(value); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}
