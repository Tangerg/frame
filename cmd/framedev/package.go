package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
	browserauthor "github.com/Tangerg/frame/sdk/go/browser/author"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

const (
	installationID   = framehost.InstallationID("author")
	clientFile       = "client.mjs"
	clientPathPrefix = "/_development/clients/"
)

type candidate struct {
	artifact     browserauthor.Artifact
	client       []byte
	clientDigest value.Digest
}

func (c candidate) clientPath() string {
	return clientPathPrefix + c.clientDigest.String() + ".mjs"
}

func captureCandidate(ctx context.Context, directory string) (candidate, error) {
	artifact, err := browserauthor.ReadArtifact(ctx, directory)
	if err != nil {
		return candidate{}, err
	}
	client, err := localfile.ReadRegular(filepath.Join(directory, clientFile), browserauthor.MaxModuleBytes)
	if err != nil {
		return candidate{}, err
	}
	return candidate{artifact: artifact, client: client, clientDigest: value.Hash(client)}, nil
}

type authorBuild struct {
	directory   string
	lockfile    string
	state       string
	npm         string
	diagnostics io.Writer
	toolchain   buildToolchain
}

type buildToolchain struct {
	Node     string `json:"node,omitempty"`
	NPM      string `json:"npm,omitempty"`
	Python   string `json:"python,omitempty"`
	Platform string `json:"platform"`
}

func (b *authorBuild) observeToolchain(node string) error {
	nodeVersion, err := toolVersion(node, b.directory, b.diagnostics)
	if err != nil {
		return err
	}
	npmVersion, err := toolVersion(b.npm, b.directory, b.diagnostics)
	if err != nil {
		return err
	}
	b.toolchain = buildToolchain{Node: nodeVersion, NPM: npmVersion, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	return nil
}

func toolVersion(executable, directory string, diagnostics io.Writer) (string, error) {
	command := exec.Command(executable, "--version")
	command.Dir, command.Stderr = directory, diagnostics
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("observe %s version: %w", filepath.Base(executable), err)
	}
	return strings.TrimSpace(string(output)), nil
}

func (b authorBuild) build(ctx context.Context) (_ candidate, returned error) {
	if err := ctx.Err(); err != nil {
		return candidate{}, err
	}
	output, err := localfile.NewTemporaryDirectory(b.state, "build-")
	if err != nil {
		return candidate{}, err
	}
	defer func() {
		returned = errors.Join(returned, output.Remove())
	}()
	// npm owns its compiler children. Cancelling an observer must not kill only
	// their parent and leave unjoined writers behind; shutdown joins this build.
	command := exec.Command(b.npm, "run", "build", "--prefix", b.directory, "--", output.Path())
	command.Dir = b.directory
	command.Stdout, command.Stderr = b.diagnostics, b.diagnostics
	if err := command.Run(); err != nil {
		return candidate{}, fmt.Errorf("author build: %w", err)
	}
	return captureCandidate(ctx, output.Path())
}

// developmentState is the private directory a run owns. A temporary directory
// is removed once shutdown confirms release; a requested one is kept.
type developmentState struct {
	path    string
	cleanup func() error
}

// The successful creation is the only claim to a development state directory.
// Process state has to stay in the project so its staged script can import from it.
func claimState(requested, project, pattern string) (developmentState, error) {
	parent := project
	switch {
	case requested != "":
		requested = filepath.Clean(requested)
		parent = filepath.Dir(requested)
	case parent == "":
		parent = os.TempDir()
	}
	parent, err := filepath.Abs(parent)
	if err != nil {
		return developmentState{}, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return developmentState{}, err
	}
	if requested == "" {
		directory, err := localfile.NewTemporaryDirectory(parent, pattern)
		if err != nil {
			return developmentState{}, err
		}
		return developmentState{path: directory.Path(), cleanup: directory.Remove}, nil
	}
	path := filepath.Join(parent, filepath.Base(requested))
	if project != "" {
		relative, err := filepath.Rel(project, path)
		if err != nil || relative == "." || !filepath.IsLocal(relative) {
			return developmentState{}, errors.New("development state must be inside the author project")
		}
	}
	if err := os.Mkdir(path, localfile.PrivateDirectoryMode); err != nil {
		return developmentState{}, fmt.Errorf("claim new development state: %w", err)
	}
	return developmentState{path: path}, nil
}

func (s developmentState) release(err error) error {
	if s.cleanup == nil {
		return err
	}
	return errors.Join(err, s.cleanup())
}
