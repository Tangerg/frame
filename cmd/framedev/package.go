package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/browser"
	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

const (
	installationID = framehost.InstallationID("author")
	packageFile    = "units.json"
	moduleFile     = "plugin.mjs"
	clientFile     = "client.mjs"
)

type moduleContent struct {
	body   []byte
	digest value.Digest
}

type candidate struct {
	plugin       *framehost.Plugin
	module       moduleContent
	clientDigest value.Digest
	directory    string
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
	return candidate{plugin: artifact.Plugin, module: moduleContent{artifact.Module, value.Hash(artifact.Module)},
		clientDigest: value.Hash(client), directory: directory}, nil
}

type authorBuild struct {
	directory   string
	state       string
	npm         string
	diagnostics io.Writer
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
		if returned != nil {
			returned = errors.Join(returned, os.RemoveAll(output))
		}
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
func sourceRevision(directory string) (value.Digest, error) {
	digest := sha256.New()
	for _, name := range []string{"src", "build.mjs", "package.json", "tsconfig.json"} {
		err := filepath.WalkDir(filepath.Join(directory, name), func(path string, entry fs.DirEntry, err error) error {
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
			relative, err := filepath.Rel(directory, path)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(digest, "%d:%s:%d:", len(relative), relative, len(data))
			_, _ = digest.Write(data)
			return nil
		})
		if err != nil {
			return value.Digest{}, err
		}
	}
	return value.DigestOf([sha256.Size]byte(digest.Sum(nil))), nil
}

// The source stores immutable distribution content; it never owns instance state.
type moduleSource struct {
	mu      sync.Mutex
	content map[value.Digest]moduleContent
}

func (s *moduleSource) add(value candidate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.content[value.plugin.Revision()] = value.module
}

func (s *moduleSource) remove(release value.Digest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.content, release)
}

func (s *moduleSource) Module(_ context.Context, binding framehost.UnitBinding) (browser.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	module, ok := s.content[binding.Source.Release]
	if !ok || binding.Source.InstallationID != installationID {
		return browser.Artifact{}, framehost.ErrStaleBinding
	}
	return browser.Artifact{Path: modulePath(module.digest), Digest: module.digest}, nil
}

func modulePath(digest value.Digest) string { return "/modules/" + digest.String() + ".mjs" }

func (s *moduleSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	var module []byte
	for _, item := range s.content {
		if modulePath(item.digest) == r.URL.Path {
			module = item.body
			break
		}
	}
	s.mu.Unlock()
	if module == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(module)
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
