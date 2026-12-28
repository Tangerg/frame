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

// GoOutput is one Go file. The zero value writes none. Path has to end in .go,
// which no other output does, so that no output can replace another.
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
	Go                  GoOutput
}

const StandardInput = "-"

const (
	methodsFile    = "methods.generated.json"
	capabilityFile = "capability.generated.json"
	referenceFile  = "API_REFERENCE.md"
	typeScriptFile = "methods.generated.ts"
)

// Generate writes nothing unless the descriptor and every projection are valid.
// When a write fails, the files before it are already new: run it again.
func Generate(config GenerateConfig) error {
	if config.Source == "" {
		return fmt.Errorf("%w: a descriptor is required", frame.ErrInvalid)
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
	if config.Go != (GoOutput{}) {
		if filepath.Ext(config.Go.Path) != ".go" {
			return fmt.Errorf("%w: the path of the Go output, %q, does not end in .go", frame.ErrInvalid, config.Go.Path)
		}
		body, err := feature.goProjection(config.Go)
		if err != nil {
			return err
		}
		outputs = append(outputs, artifact{config.Go.Path, body})
	}
	return writeArtifacts(config.Source, file, outputs)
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
	if errors.Is(err, boundedio.ErrTooLarge) {
		return nil, nil, fmt.Errorf("%w: capability: %w", frame.ErrInvalid, framevalue.NewLimitError("the bytes of a descriptor", maximum))
	}
	return data, file, err
}

type artifact struct {
	path string
	body []byte
}

func writeArtifacts(source string, descriptor os.FileInfo, outputs []artifact) error {
	for _, output := range outputs {
		if existing, err := os.Lstat(output.path); err == nil && os.SameFile(descriptor, existing) {
			return fmt.Errorf("%w: %s would overwrite the descriptor %s", frame.ErrInvalid, output.path, source)
		}
	}
	for _, output := range outputs {
		if err := os.MkdirAll(filepath.Dir(output.path), localfile.PublicDirectoryMode); err != nil {
			return err
		}
		if err := localfile.WriteGenerated(output.path, output.body); err != nil {
			return err
		}
	}
	return nil
}
