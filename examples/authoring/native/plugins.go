// Package native demonstrates an authored document plugin using Frame's public
// contracts with its own converter, validation and source configuration.
package native

import (
	"context"
	"embed"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

const (
	maxSourceBytes                         = 1 << 20
	minimumTitleRunes                      = 8
	nonemptyValidationOrder                = 10
	titleValidationOrder                   = 20
	uppercaseConverterPriority             = 50
	textFormat                             = "text"
	textConverterRule                      = "authoring.text-priority/1"
	contentSlot                            = "{{content}}"
	templateFileMode           fs.FileMode = 0o600
)

//go:embed plugins.go release.go
var pluginSources embed.FS

type Configuration struct {
	SourceDirectory string               `json:"sourceDirectory"`
	WorkDirectory   string               `json:"workDirectory"`
	Template        document.DocumentRef `json:"template"`
}

func configuration(setup framehost.Setup) (Configuration, error) {
	var value Configuration
	if err := json.Unmarshal(setup.Configuration(), &value); err != nil {
		return value, err
	}
	if value.SourceDirectory == "" || value.WorkDirectory == "" {
		return value, errors.New("authoring: source and work directories are required")
	}
	return value, nil
}

// Plugin uses the bytes of the authored implementation as its release identity.
// Contract names and identities come from their existing document owner.
func Plugin(contracts document.Contracts) (*framehost.Plugin, error) {
	revision, err := pluginRevision()
	if err != nil {
		return nil, err
	}
	return framehost.Define(framehost.Definition{Revision: revision, Units: []framehost.Unit{filesUnit(contracts), converterUnit(contracts), validationUnit(contracts)}})
}

func filesUnit(contracts document.Contracts) framehost.Unit {
	readOut := framehost.Export("read", contracts.Files)
	return framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "files", Profile: framehost.NativeGo, Exports: framehost.Exports(readOut)},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			config, err := configuration(setup)
			if err != nil {
				return nil, err
			}
			root, _, err := framehost.AcquireResource(setup, "authored file root", func(context.Context) (*os.Root, error) { return os.OpenRoot(config.SourceDirectory) }, (*os.Root).Close)
			if err != nil {
				return nil, err
			}
			reader, err := document.NewFileReader(root, maxSourceBytes)
			if err != nil {
				return nil, err
			}
			return []framehost.ExportValue{readOut.Value(reader)}, nil
		},
	}
}

func converterUnit(contracts document.Contracts) framehost.Unit {
	filesSlot := framehost.Required("files", contracts.Files)
	upper := framehost.Offer("uppercase", contracts.Converters)
	return framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "converter", Profile: framehost.NativeGo, Imports: framehost.Imports(filesSlot), Exports: framehost.Exports(upper)},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			config, err := configuration(setup)
			if err != nil {
				return nil, err
			}
			files, err := filesSlot.Get(setup)
			if err != nil {
				return nil, err
			}
			workspace, _, err := framehost.AcquireResource(setup, "authored converter workspace", func(context.Context) (string, error) { return os.MkdirTemp(config.WorkDirectory, "converter-") }, os.RemoveAll)
			if err != nil {
				return nil, err
			}
			// Loading a missing or stale template fails after a real resource
			// was acquired. Its original Setup still owns the workspace.
			template, err := files.Read(setup.Context(), config.Template)
			if err != nil {
				return nil, err
			}
			if strings.Count(template.Text, contentSlot) != 1 {
				return nil, errors.New("authoring: template requires one content slot")
			}
			preparedTemplate := filepath.Join(workspace, "template.html")
			if err := os.WriteFile(preparedTemplate, []byte(template.Text), templateFileMode); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{upper.Value(document.ConverterMetadata{Format: textFormat, Priority: uppercaseConverterPriority}, uppercaseConverter(files, preparedTemplate))}, nil
		},
	}
}

func uppercaseConverter(files document.FileReader, preparedTemplate string) document.Converter {
	return func(ctx context.Context, ref document.DocumentRef) (document.Converted, error) {
		source, err := files.Read(ctx, ref)
		if err != nil {
			return document.Converted{}, err
		}
		compiled, err := os.ReadFile(preparedTemplate)
		if err != nil {
			return document.Converted{}, err
		}
		content := html.EscapeString(strings.ToUpper(source.Text))
		output := strings.Replace(string(compiled), contentSlot, content, 1)
		if err := frame.ContextError(ctx); err != nil {
			return document.Converted{}, err
		}
		heading, _, _ := strings.Cut(source.Text, "\n")
		return document.Converted{Source: ref, HTML: output, Title: strings.TrimSpace(heading)}, nil
	}
}

func validationUnit(contracts document.Contracts) framehost.Unit {
	nonempty := validationRule{
		metadata:   document.ValidatorMetadata{Name: "nonempty", Order: nonemptyValidationOrder},
		message:    "conversion produced no output",
		violatedBy: func(value document.Converted) bool { return strings.TrimSpace(value.HTML) == "" },
	}
	title := validationRule{
		metadata:   document.ValidatorMetadata{Name: "title", Order: titleValidationOrder},
		message:    fmt.Sprintf("title is shorter than %d characters", minimumTitleRunes),
		violatedBy: func(value document.Converted) bool { return utf8.RuneCountInString(value.Title) < minimumTitleRunes },
	}
	nonemptyOut := framehost.Offer(nonempty.metadata.Name, contracts.Validators)
	titleOut := framehost.Offer(title.metadata.Name, contracts.Validators)
	return framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "validation", Profile: framehost.NativeGo, Exports: framehost.Exports(nonemptyOut, titleOut)},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{
				nonemptyOut.Value(nonempty.metadata, nonempty.validate),
				titleOut.Value(title.metadata, title.validate),
			}, nil
		},
	}
}

type validationRule struct {
	metadata   document.ValidatorMetadata
	message    string
	violatedBy func(document.Converted) bool
}

func (r validationRule) validate(ctx context.Context, value document.Converted) ([]document.Diagnostic, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	if r.violatedBy(value) {
		return []document.Diagnostic{{Rule: r.metadata.Name, Message: r.message}}, nil
	}
	return nil, nil
}
