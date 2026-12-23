// Package contractgen publishes Go, TypeScript and JSON Schema projections of
// a portable capability descriptor.
package contractgen

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type GoOutput struct{ Path, Package, Prefix string }

// Publication is an admitted descriptor. Metadata adds fields to the
// generated TypeScript constant. Its "contract" field is reserved for the
// digest of Identity.
type Publication struct {
	Service    frame.Capability
	Descriptor framevalue.JSON
	Identity   framevalue.JSON
	Metadata   map[string]string
}

func portablePublication(data []byte) (Publication, error) {
	service, err := frame.ParseCapability(data)
	if err != nil {
		return Publication{}, err
	}
	descriptor := service.Descriptor()
	encoded, err := framevalue.EncodeJSON(descriptor)
	if err != nil {
		return Publication{}, err
	}
	return Publication{Service: service, Descriptor: encoded, Identity: service.Identity(),
		Metadata: map[string]string{"protocol": descriptor.Protocol, "reference": descriptor.Reference}}, nil
}

// GenerateConfig selects the projections to write. An empty directory writes
// none of its files.
type GenerateConfig struct {
	// Source is a regular file or StandardInput.
	Source string
	// Decode admits a descriptor in another format. Nil admits the portable
	// Frame format.
	Decode              func([]byte) (Publication, error)
	ArtifactDirectory   string
	TypeScriptDirectory string
	Go                  []GoOutput
}

const StandardInput = "-"

const (
	methodsFile    = "methods.generated.json"
	capabilityFile = "capability.generated.json"
	referenceFile  = "API_REFERENCE.md"
	typeScriptFile = "methods.generated.ts"
)

// Generate restores the files it has already replaced when a later one fails.
// Until it returns, a reader can see old and new files together.
func Generate(config GenerateConfig) error {
	if config.Source == "" {
		return fmt.Errorf("%w: descriptor source is required", frame.ErrInvalid)
	}
	for _, output := range config.Go {
		if output.Path == "" {
			return fmt.Errorf("%w: Go projection path is required", frame.ErrInvalid)
		}
	}
	input, file, err := readDescriptor(config.Source)
	if err != nil {
		return err
	}
	feature, err := buildFeature(input, config.Decode)
	if err != nil {
		return err
	}
	var outputs []artifact
	if config.ArtifactDirectory != "" {
		schema := struct {
			Schema string                    `json:"$schema"`
			Defs   map[string]jsontext.Value `json:"$defs"`
		}{framevalue.SchemaDialect, feature.definitions}
		for _, document := range []struct {
			name  string
			value any
		}{
			{schemaFile, schema},
			{methodsFile, feature.methods},
			{capabilityFile, feature.publication.Descriptor.Bytes()},
		} {
			body, err := json.Marshal(document.value, jsontext.WithIndent("  "), json.Deterministic(true))
			if err != nil {
				return err
			}
			outputs = append(outputs, artifact{filepath.Join(config.ArtifactDirectory, document.name), append(body, '\n')})
		}
		outputs = append(outputs, artifact{filepath.Join(config.ArtifactDirectory, referenceFile), []byte(feature.reference())})
	}
	if config.TypeScriptDirectory != "" {
		outputs = append(outputs, artifact{filepath.Join(config.TypeScriptDirectory, typeScriptFile), []byte(feature.renderTypeScript())})
	}
	for _, output := range config.Go {
		body, err := feature.goProjection(output)
		if err != nil {
			return err
		}
		outputs = append(outputs, artifact{output.Path, body})
	}
	return publishArtifacts(config.Source, file, outputs)
}

func readDescriptor(source string) (_ []byte, _ os.FileInfo, err error) {
	reader := os.Stdin
	var file os.FileInfo
	if source == StandardInput {
		file, err = reader.Stat()
	} else {
		reader, file, err = localfile.OpenRegular(source)
	}
	if err != nil {
		return nil, nil, err
	}
	if source != StandardInput {
		defer func() { err = errors.Join(err, reader.Close()) }()
	}
	maximum := framevalue.PortableLimits().MaxDescriptorBytes
	data, err := boundedio.ReadAll(reader, file.Size(), int64(maximum))
	if err == boundedio.ErrTooLarge {
		return nil, nil, fmt.Errorf("%w: capability: %w", frame.ErrInvalid, framevalue.NewLimitError("descriptor bytes", maximum))
	}
	return data, file, err
}

type artifact struct {
	path string
	body []byte
}

const (
	stagePattern      = ".frame-contract-"
	nextStageName     = "next"
	originalStageName = "original"
)

type stagedArtifact struct {
	target   string
	original os.FileInfo
	stage    *localfile.TemporaryDirectory
}

func publishArtifacts(source string, input os.FileInfo, outputs []artifact) (err error) {
	stages, err := planStages(source, input, outputs)
	if err != nil {
		return err
	}
	defer func() {
		for _, s := range stages {
			if s.stage != nil {
				err = errors.Join(err, s.stage.Remove())
			}
		}
	}()
	for i := range stages {
		if err := stages[i].prepare(outputs[i].body); err != nil {
			return err
		}
	}
	return commitArtifacts(stages)
}

func planStages(source string, input os.FileInfo, outputs []artifact) ([]stagedArtifact, error) {
	targets := make(map[string]bool, len(outputs))
	stages := make([]stagedArtifact, 0, len(outputs))
	for _, output := range outputs {
		stage, err := resolveStage(output.path)
		if err != nil {
			return nil, err
		}
		if targets[stage.target] {
			return nil, fmt.Errorf("%w: duplicate output %s", frame.ErrInvalid, stage.target)
		}
		targets[stage.target] = true
		if err := stage.checkDistinct(source, input, stages); err != nil {
			return nil, err
		}
		stages = append(stages, stage)
	}
	for _, s := range stages {
		for parent := filepath.Dir(s.target); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			if targets[parent] {
				return nil, fmt.Errorf("%w: output is also a parent: %s", frame.ErrInvalid, parent)
			}
		}
	}
	return stages, nil
}

func resolveStage(path string) (stagedArtifact, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return stagedArtifact{}, err
	}
	parent, err := canonicalParent(filepath.Dir(absolute))
	if err != nil {
		return stagedArtifact{}, err
	}
	target := filepath.Join(parent, filepath.Base(absolute))
	info, err := os.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return stagedArtifact{}, err
	}
	if info != nil && !info.Mode().IsRegular() {
		return stagedArtifact{}, fmt.Errorf("%w: output is not a regular file: %s", frame.ErrInvalid, target)
	}
	return stagedArtifact{target: target, original: info}, nil
}

func (s stagedArtifact) checkDistinct(source string, input os.FileInfo, earlier []stagedArtifact) error {
	if s.original == nil {
		return nil
	}
	if input != nil && os.SameFile(input, s.original) {
		return fmt.Errorf("%w: output would overwrite descriptor input %s", frame.ErrInvalid, source)
	}
	for _, prior := range earlier {
		if prior.original != nil && os.SameFile(s.original, prior.original) {
			return fmt.Errorf("%w: aliased outputs %s and %s", frame.ErrInvalid, prior.target, s.target)
		}
	}
	return nil
}

func commitArtifacts(stages []stagedArtifact) error {
	for i := range stages {
		s := &stages[i]
		if err := os.Rename(filepath.Join(s.stage.Path(), nextStageName), s.target); err != nil {
			for j := i - 1; j >= 0; j-- {
				err = errors.Join(err, stages[j].restore())
			}
			return err
		}
	}
	return nil
}

func (s *stagedArtifact) restore() error {
	if s.original == nil {
		return os.Remove(s.target)
	}
	if err := os.Rename(filepath.Join(s.stage.Path(), originalStageName), s.target); err != nil {
		backup := s.stage.Path()
		s.stage = nil
		return fmt.Errorf("contractgen: restore %s from %s: %w", s.target, backup, err)
	}
	return nil
}

func canonicalParent(directory string) (string, error) {
	resolved, err := filepath.EvalSymlinks(directory)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, e := os.Lstat(directory); e == nil || filepath.Dir(directory) == directory {
		return "", err
	}
	parent, err := canonicalParent(filepath.Dir(directory))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(directory)), nil
}

func (s *stagedArtifact) prepare(body []byte) error {
	directory := filepath.Dir(s.target)
	if err := os.MkdirAll(directory, localfile.PublicDirectoryMode); err != nil {
		return err
	}
	stage, err := localfile.NewTemporaryDirectory(directory, stagePattern)
	if err != nil {
		return err
	}
	s.stage = stage
	mode := localfile.PublicFileMode
	if s.original != nil {
		if err := os.Link(s.target, filepath.Join(stage.Path(), originalStageName)); err != nil {
			return err
		}
		mode = s.original.Mode().Perm()
	}
	return os.WriteFile(filepath.Join(stage.Path(), nextStageName), body, mode)
}
