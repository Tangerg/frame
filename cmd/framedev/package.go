package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

const (
	installationID   = framehost.InstallationID("author")
	packageFile      = "units.json"
	moduleFile       = "plugin.mjs"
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

func captureCandidate(directory string) (candidate, error) {
	artifact, err := browserauthor.ReadArtifact(filepath.Join(directory, packageFile), filepath.Join(directory, moduleFile))
	if err != nil {
		return candidate{}, err
	}
	client, err := browserauthor.ReadFile(filepath.Join(directory, clientFile), browserauthor.MaxModuleBytes)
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
	Node     string `json:"node"`
	NPM      string `json:"npm"`
	Platform string `json:"platform"`
}

func (b *authorBuild) observeToolchain(node string) error {
	nodeVersion, err := b.toolVersion(node)
	if err != nil {
		return err
	}
	npmVersion, err := b.toolVersion(b.npm)
	if err != nil {
		return err
	}
	b.toolchain = buildToolchain{Node: nodeVersion, NPM: npmVersion, Platform: runtime.GOOS + "/" + runtime.GOARCH}
	return nil
}

func (b authorBuild) toolVersion(executable string) (string, error) {
	command := exec.Command(executable, "--version")
	command.Dir, command.Stderr = b.directory, b.diagnostics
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
	output, err := os.MkdirTemp(b.state, "build-")
	if err != nil {
		return candidate{}, err
	}
	defer func() {
		returned = errors.Join(returned, os.RemoveAll(output))
	}()
	// npm owns its compiler children. Cancelling an observer must not kill only
	// their parent and leave unjoined writers behind; shutdown joins this build.
	command := exec.Command(b.npm, "run", "build", "--prefix", b.directory, "--", output)
	command.Dir = b.directory
	command.Stdout, command.Stderr = b.diagnostics, b.diagnostics
	if err := command.Run(); err != nil {
		return candidate{}, fmt.Errorf("author build: %w", err)
	}
	return captureCandidate(output)
}

// Only author inputs trigger builds. Generated output cannot feed the watch loop.
func (b authorBuild) observedInputs() (value.Digest, error) {
	digest := sha256.New()
	inputs := []string{
		filepath.Join(b.directory, "src"),
		filepath.Join(b.directory, "build.mjs"),
		filepath.Join(b.directory, "package.json"),
		filepath.Join(b.directory, "tsconfig.json"),
		b.lockfile,
	}
	for _, input := range inputs {
		err := filepath.WalkDir(input, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			data, err := browserauthor.ReadFile(path, browserauthor.MaxModuleBytes)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(b.directory, path)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(digest, "%d:%s:%d:", len(relative), relative, len(data))
			_, _ = digest.Write(data)
			return nil
		})
		if err != nil {
			return value.Digest{}, fmt.Errorf("observe author input %s: %w", input, err)
		}
	}
	return value.DigestOf([sha256.Size]byte(digest.Sum(nil))), nil
}

func freshState(path string) (string, error) {
	if path == "" {
		return os.MkdirTemp("", "frame-development-")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, localfile.PrivateDirectoryMode); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	if len(entries) != 0 {
		return "", errors.New("framedev requires an empty state directory")
	}
	return path, nil
}
