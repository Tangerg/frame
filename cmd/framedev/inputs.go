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

	files := map[string]bool{manifestPath: true}
	for _, root := range roots {
		if relative, err := filepath.Rel(b.state, root); err == nil && filepath.IsLocal(relative) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if path == b.state {
				return fs.SkipDir
			}
			if err != nil {
				if path == root && errors.Is(err, fs.ErrNotExist) {
					files[path] = false
					return nil
				}
				return err
			}
			if !entry.IsDir() {
				files[path] = true
			}
			return nil
		})
		if err != nil {
			return value.Digest{}, fmt.Errorf("observe author input %s: %w", root, err)
		}
	}

	digest := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		relative, err := filepath.Rel(b.directory, path)
		if err != nil {
			return value.Digest{}, err
		}
		if !files[path] {
			_, _ = fmt.Fprintf(digest, "%d:%s:missing:", len(relative), relative)
			continue
		}
		data := manifest
		if path != manifestPath {
			data, err = browserauthor.ReadFile(path, browserauthor.MaxModuleBytes)
			if err != nil {
				return value.Digest{}, fmt.Errorf("observe author input %s: %w", path, err)
			}
		}
		_, _ = fmt.Fprintf(digest, "%d:%s:%d:", len(relative), relative, len(data))
		_, _ = digest.Write(data)
	}
	return value.DigestOf([sha256.Size]byte(digest.Sum(nil))), nil
}
