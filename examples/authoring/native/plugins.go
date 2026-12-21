// Package native demonstrates an authored document plugin using Frame's public
// contracts with its own converter, validation and source configuration.
package native

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html"
	"strings"
	"unicode/utf8"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

const (
	maxSourceBytes             = 1 << 20
	minimumTitleRunes          = 8
	nonemptyValidationOrder    = 10
	titleValidationOrder       = 20
	uppercaseConverterPriority = 50
	textFormat                 = "text"
	textConverterRule          = "authoring.text-priority/1"
	contentSlot                = "{{content}}"
)

//go:embed plugins.go release.go
var pluginSources embed.FS

type Configuration struct {
	SourceDirectory string               `json:"sourceDirectory"`
	Template        document.DocumentRef `json:"template"`
}

func configuration(setup frame.Setup) (Configuration, error) {
	var config Configuration
	err := value.DecodeValue(setup.Configuration(), &config, "authored documents")
	return config, err
}

// Plugin uses the bytes of the authored implementation as its release identity.
// Contract names and identities come from their existing document owner.
func Plugin(contracts document.Contracts) (*frame.Plugin, error) {
	revision, err := pluginRevision()
	if err != nil {
		return nil, err
	}
	return frame.Define(frame.Definition{Revision: revision, Units: []frame.Unit{filesUnit(contracts), converterUnit(contracts), validationUnit(contracts)}})
}

func filesUnit(contracts document.Contracts) frame.Unit {
	readOut := frame.Export("read", contracts.Files)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "files", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{readOut.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			config, err := configuration(setup)
			if err != nil {
				return nil, err
			}
			reader, err := document.AcquireFileReader(setup, config.SourceDirectory, maxSourceBytes)
			if err != nil {
				return nil, err
			}
			return []frame.ExportValue{readOut.Value(reader)}, nil
		},
	}
}

func converterUnit(contracts document.Contracts) frame.Unit {
	filesSlot := frame.Required("files", contracts.Files)
	upper := frame.Offer("uppercase", contracts.Converters)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "converter", Profile: frame.NativeGo,
			Imports: []frame.ImportDeclaration{filesSlot.Declaration()},
			Exports: []frame.ExportDeclaration{upper.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			config, err := configuration(setup)
			if err != nil {
				return nil, err
			}
			files, err := filesSlot.Get(setup)
			if err != nil {
				return nil, err
			}
			template, err := files.Read(setup.Context(), config.Template)
			if err != nil {
				return nil, err
			}
			prefix, suffix, found := strings.Cut(template, contentSlot)
			if !found || strings.Contains(suffix, contentSlot) {
				return nil, errors.New("authoring: template requires one content slot")
			}
			return []frame.ExportValue{upper.Value(document.ConverterMetadata{Format: textFormat, Priority: uppercaseConverterPriority}, uppercaseConverter(files, prefix, suffix))}, nil
		},
	}
}

func uppercaseConverter(files document.FileReader, prefix, suffix string) document.Converter {
	return func(ctx context.Context, ref document.DocumentRef) (document.Converted, error) {
		source, err := files.Read(ctx, ref)
		if err != nil {
			return document.Converted{}, err
		}
		content := html.EscapeString(strings.ToUpper(source))
		output := prefix + content + suffix
		if err := frame.ContextError(ctx); err != nil {
			return document.Converted{}, err
		}
		heading, _, _ := strings.Cut(source, "\n")
		return document.Converted{HTML: output, Title: strings.Clone(strings.TrimSpace(heading))}, nil
	}
}

func validationUnit(contracts document.Contracts) frame.Unit {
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
	nonemptyOut := frame.Offer(nonempty.metadata.Name, contracts.Validators)
	titleOut := frame.Offer(title.metadata.Name, contracts.Validators)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "validation", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{nonemptyOut.Declaration(), titleOut.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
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
