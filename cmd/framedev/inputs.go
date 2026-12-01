package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"

	browserauthor "github.com/Tangerg/frame/examples/authoring/browser"
	"github.com/Tangerg/frame/value"
)

const authorManifest = "package.json"
const authorLockfile = "package-lock.json"

type inputKind string

const (
	inputFile      inputKind = "file"
	inputDirectory inputKind = "directory"
	inputLink      inputKind = "link"
	inputMissing   inputKind = "missing"
)

type buildInput struct {
	kind   inputKind
	target string
}

type buildInputs map[string]buildInput

func (b authorBuild) observedInputs() (value.Digest, error) {
	manifestPath := filepath.Join(b.directory, authorManifest)
	manifest, err := browserauthor.ReadFile(manifestPath, browserauthor.MaxModuleBytes)
	if err != nil {
		return value.Digest{}, err
	}
	var project struct {
		Framedev struct {
			BuildInputs []string `json:"buildInputs"`
		} `json:"framedev"`
	}
	if err := json.Unmarshal(manifest, &project); err != nil {
		return value.Digest{}, fmt.Errorf("read %s: %w", manifestPath, err)
	}

	roots := []string{
		filepath.Join(b.directory, "src"),
		filepath.Join(b.directory, "build.mjs"),
		filepath.Join(b.directory, "tsconfig.json"),
		b.lockfile,
	}
	for _, name := range project.Framedev.BuildInputs {
		if name == "" || filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
			return value.Digest{}, fmt.Errorf("%s: framedev.buildInputs requires a project-relative path, got %q", manifestPath, name)
		}
		roots = append(roots, filepath.Join(b.directory, name))
	}

	inputs := buildInputs{manifestPath: {kind: inputFile}}
	for _, root := range roots {
		if err := inputs.collect(root, b.state); err != nil {
			return value.Digest{}, fmt.Errorf("observe author input %s: %w", root, err)
		}
	}
	return inputs.digest(map[string][]byte{manifestPath: manifest})
}

func (inputs buildInputs) digest(captured map[string][]byte) (value.Digest, error) {
	digest := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(inputs)) {
		input := inputs[path]
		data, ready := captured[path]
		switch {
		case ready:
		case input.kind == inputFile:
			var err error
			data, err = browserauthor.ReadFile(path, browserauthor.MaxModuleBytes)
			if err != nil {
				return value.Digest{}, fmt.Errorf("observe author input %s: %w", path, err)
			}
		case input.kind == inputLink:
			data = []byte(input.target)
		}
		_, _ = fmt.Fprintf(digest, "%d:%s:%s:%d:", len(path), path, input.kind, len(data))
		_, _ = digest.Write(data)
	}
	return value.DigestOf([sha256.Size]byte(digest.Sum(nil))), nil
}

func (inputs buildInputs) collect(root, state string) error {
	if _, observed := inputs[root]; observed {
		return nil
	}
	path, err := filepath.EvalSymlinks(root)
	if errors.Is(err, fs.ErrNotExist) {
		inputs[root] = buildInput{kind: inputMissing}
		return nil
	}
	if err != nil {
		return err
	}
	if relative, err := filepath.Rel(state, path); err == nil && filepath.IsLocal(relative) {
		return nil
	}
	if root != path {
		inputs[root] = buildInput{kind: inputLink, target: path}
	}
	return filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, observed := inputs[path]; observed || path == state {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case entry.IsDir():
			inputs[path] = buildInput{kind: inputDirectory}
		case entry.Type()&fs.ModeSymlink != 0:
			return inputs.collect(path, state)
		default:
			inputs[path] = buildInput{kind: inputFile}
		}
		return nil
	})
}
