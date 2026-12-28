package main

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestRejectedCommandsCannotCreateApplicationState(t *testing.T) {
	for _, args := range [][]string{
		{"-command", "unknown"},
		{"-command", "run"},
		{"-command", "status"},
		{"-command", "generate"},
		{"-unknown"},
		{"unexpected"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "unopened")
			args := append([]string{"-state", state, "-documents", t.TempDir()}, args...)
			testcheck.Error(t, run(t.Context(), args, io.Discard), "invalid command was admitted")
			_, err := os.Stat(state)
			testcheck.ErrorIs(t, err, os.ErrNotExist, "rejected command opened application state")
		})
	}
}

func TestGenerateDoesNotOpenTheApplication(t *testing.T) {
	root := t.TempDir()
	state, documents := filepath.Join(root, "state"), filepath.Join(root, "documents")
	target := filepath.Join(root, "api.ts")
	testcheck.NoError(t, run(t.Context(), []string{
		"-command", "generate", "-out", target, "-state", state, "-documents", documents,
	}, io.Discard))
	data, err := os.ReadFile(target)
	if err != nil || len(data) == 0 {
		t.Fatalf("API projection was not written: %v", err)
	}
	for _, path := range []string{state, documents} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("generation opened the application at %s: %v", path, err)
		}
	}
}

func TestEachInvocationOwnsItsFlags(t *testing.T) {
	for range 2 {
		var output bytes.Buffer
		testcheck.ErrorIs(t, run(t.Context(), []string{"-help"}, &output), flag.ErrHelp, "help failed")
		if !strings.Contains(output.String(), "-command") {
			t.Fatal("help omitted command usage")
		}
	}
}

func TestCancelledInvocationCannotOpenTheApplication(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	state := filepath.Join(t.TempDir(), "unopened")
	err := run(ctx, []string{"-command", "queue", "-state", state}, io.Discard)
	testcheck.ErrorIs(t, err, context.Canceled, "cancellation was lost")
	_, err = os.Stat(state)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "cancelled command opened application state")
}

func TestCommandsObserveTheOriginalTaskAcrossReopening(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(func() {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, privateDirectoryMode)
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	documents := filepath.Join(root, "documents")
	testcheck.NoError(t, os.Mkdir(documents, privateDirectoryMode))
	testcheck.NoError(t, os.WriteFile(filepath.Join(documents, "hello.md"), []byte("# Original\nHello\n"), privateFileMode))
	arguments := []string{
		"-state", filepath.Join(root, "state"), "-documents", documents,
		"-document", "hello.md", "-task", "original-task",
	}
	var original *document.TaskResult
	for _, sample := range []struct {
		command command
		state   document.TaskState
	}{
		{commandQueue, document.Queued},
		{commandStatus, document.Queued},
		{commandRun, document.Completed},
		{commandStatus, document.Completed},
		{commandConvert, document.Completed},
	} {
		var output bytes.Buffer
		args := append(append([]string(nil), arguments...), "-command", string(sample.command))
		testcheck.NoError(t, run(t.Context(), args, &output))
		var task document.Task
		testcheck.NoError(t, jsonv1.Unmarshal(output.Bytes(), &task))
		if task.Definition.ID != "original-task" || task.State != sample.state {
			t.Fatalf("%s changed task identity or state: %#v", sample.command, task)
		}
		if sample.command == commandRun {
			original = task.Result
		}
		if sample.state == document.Completed && !reflect.DeepEqual(task.Result, original) {
			t.Fatalf("%s replaced the original result", sample.command)
		}
	}
	var output bytes.Buffer
	missing := append(arguments, "-command", string(commandQueue), "-task", "missing", "-document", "missing.md")
	testcheck.ErrorIs(t, run(t.Context(), missing, &output), fs.ErrNotExist, "queued a missing document")
	testcheck.Equal(t, output.String(), "", "printed a task that does not exist")
}
