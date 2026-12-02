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

	"github.com/Tangerg/frame/internal/localfile"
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

// maxAuthorInputBytes bounds each author source file framedev reads: scripts,
// descriptors, manifests and build inputs. Browser modules keep their own limit.
const maxAuthorInputBytes = 16 << 20

type buildInputs map[string]buildInput

func (b authorBuild) observeReload() (observedReload, error) {
	manifestPath := filepath.Join(b.directory, authorManifest)
	manifest, err := localfile.ReadRegular(manifestPath, maxAuthorInputBytes)
	if err != nil {
		return observedReload{}, err
	}
	var project struct {
		Framedev struct {
			BuildInputs []string `json:"buildInputs"`
		} `json:"framedev"`
	}
	if err := json.Unmarshal(manifest, &project); err != nil {
		return observedReload{}, fmt.Errorf("read %s: %w", manifestPath, err)
	}

	roots := []string{
		filepath.Join(b.directory, "src"),
		filepath.Join(b.directory, "build.mjs"),
		filepath.Join(b.directory, "tsconfig.json"),
		b.lockfile,
	}
	for _, name := range project.Framedev.BuildInputs {
		if name == "" || filepath.IsAbs(name) || filepath.VolumeName(name) != "" {
			return observedReload{}, fmt.Errorf("%s: framedev.buildInputs requires a project-relative path, got %q", manifestPath, name)
		}
		roots = append(roots, filepath.Join(b.directory, name))
	}

	inputs := buildInputs{manifestPath: {kind: inputFile}}
	for _, root := range roots {
		if err := inputs.collect(root, b.state); err != nil {
			return observedReload{}, fmt.Errorf("observe author input %s: %w", root, err)
		}
	}
	digest := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(inputs)) {
		input := inputs[path]
		var data []byte
		switch {
		case path == manifestPath:
			data = manifest
		case input.kind == inputFile:
			var err error
			data, err = localfile.ReadRegular(path, maxAuthorInputBytes)
			if err != nil {
				return observedReload{}, fmt.Errorf("observe author input %s: %w", path, err)
			}
		case input.kind == inputLink:
			data = []byte(input.target)
		}
		_, _ = fmt.Fprintf(digest, "%d:%s:%s:%d:", len(path), path, input.kind, len(data))
		_, _ = digest.Write(data)
	}
	return observedReload{revision: value.DigestOf([sha256.Size]byte(digest.Sum(nil))), run: (*development).reloadBrowser}, nil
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
