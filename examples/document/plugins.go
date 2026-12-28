package document

import (
	"context"
	"fmt"
	"html"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	fileReaderUnitID            frame.UnitID      = "files"
	fileReadExportName                            = "read"
	fileReaderRevision                            = "document/file-reader/2"
	maximumDocumentBytes                          = 4 << 20
	converterUnitID             frame.UnitID      = "converter"
	converterRevisionPrefix                       = "document/markdown/"
	initialConverterRevision    ConverterRevision = "1"
	updatedConverterRevision    ConverterRevision = "2"
	fileImportSlot                                = "files"
	markdownExportName                            = "markdown"
	markdownFormat                                = "markdown"
	defaultMarkdownPriority                       = 10
	validationUnitID            frame.UnitID      = "validation"
	validationRevision                            = "document/validation/2"
	titleValidatorExportName                      = "title"
	titleRuleName                                 = "title"
	defaultTitleValidationOrder                   = 10
)

type FileConfiguration struct {
	Directory string `json:"directory"`
}

type ConverterRevision string

func (ConverterRevision) JSONSchemaEnum() []string {
	return []string{string(initialConverterRevision), string(updatedConverterRevision)}
}

type nativeReleases struct {
	files, initialConverter, updatedConverter, validators *frame.Plugin
}

func newNativeReleases(contracts Contracts) (nativeReleases, error) {
	files, err := FilePlugin(contracts)
	if err != nil {
		return nativeReleases{}, err
	}
	initial, err := converterPlugin(contracts, initialConverterRevision)
	if err != nil {
		return nativeReleases{}, err
	}
	updated, err := converterPlugin(contracts, updatedConverterRevision)
	if err != nil {
		return nativeReleases{}, err
	}
	validators, err := ValidationPlugin(contracts)
	if err != nil {
		return nativeReleases{}, err
	}
	return nativeReleases{files: files, initialConverter: initial, updatedConverter: updated, validators: validators}, nil
}

func (r nativeReleases) definitions() []*frame.Plugin {
	return []*frame.Plugin{r.files, r.initialConverter, r.updatedConverter, r.validators}
}

func (r nativeReleases) converter(revision ConverterRevision) (*frame.Plugin, error) {
	switch revision {
	case initialConverterRevision:
		return r.initialConverter, nil
	case updatedConverterRevision:
		return r.updatedConverter, nil
	default:
		return nil, fmt.Errorf("%w: there is no converter revision %q", frame.ErrInvalid, revision)
	}
}

func FilePlugin(contracts Contracts) (*frame.Plugin, error) {
	read := frame.Export(fileReadExportName, contracts.Files)
	unit := frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID:      fileReaderUnitID,
			Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{read.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			var configuration FileConfiguration
			if err := framevalue.DecodeValue(setup.Configuration(), &configuration, "document files"); err != nil {
				return nil, err
			}
			reader, err := AcquireFileReader(setup, configuration.Directory, maximumDocumentBytes)
			if err != nil {
				return nil, err
			}
			return []frame.ExportValue{read.Value(reader)}, nil
		},
	}
	return frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(fileReaderRevision)), Units: []frame.Unit{unit}})
}

func converterPlugin(contracts Contracts, revision ConverterRevision) (*frame.Plugin, error) {
	filesSlot := frame.Required(fileImportSlot, contracts.Files)
	markdown := frame.Offer(markdownExportName, contracts.Converters)
	unit := frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID:      converterUnitID,
			Profile: frame.NativeGo,
			Imports: []frame.ImportDeclaration{filesSlot.Declaration()},
			Exports: []frame.ExportDeclaration{markdown.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			files, err := filesSlot.Get(setup)
			if err != nil {
				return nil, err
			}
			convert := Converter(func(ctx context.Context, reference DocumentRef) (Converted, error) {
				text, err := files.Read(ctx, reference)
				if err != nil {
					return Converted{}, err
				}
				var result Converted
				var output strings.Builder
				output.Grow(len(text))
				for line := range strings.SplitSeq(text, "\n") {
					if err := frame.ContextError(ctx); err != nil {
						return Converted{}, err
					}
					switch {
					case strings.HasPrefix(line, "# "):
						title := strings.TrimPrefix(line, "# ")
						result.Title = title
						output.WriteString("<h1>")
						output.WriteString(html.EscapeString(title))
						output.WriteString("</h1>\n")
					case line != "":
						output.WriteString("<p>")
						output.WriteString(html.EscapeString(line))
						output.WriteString("</p>\n")
					}
				}
				result.HTML = output.String()
				return result, nil
			})
			return []frame.ExportValue{markdown.Value(ConverterMetadata{Format: markdownFormat, Priority: defaultMarkdownPriority}, convert)}, nil
		},
	}
	return frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(converterRevisionPrefix + string(revision))), Units: []frame.Unit{unit}})
}

func ValidationPlugin(contracts Contracts) (*frame.Plugin, error) {
	title := frame.Offer(titleValidatorExportName, contracts.Validators)
	unit := frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID:      validationUnitID,
			Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{title.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			validate := Validator(func(ctx context.Context, converted Converted) ([]Diagnostic, error) {
				if err := frame.ContextError(ctx); err != nil {
					return nil, err
				}
				if converted.Title == "" {
					return []Diagnostic{{Rule: titleRuleName, Message: "document has no level-one heading"}}, nil
				}
				return nil, nil
			})
			return []frame.ExportValue{title.Value(ValidatorMetadata{Name: titleRuleName, Order: defaultTitleValidationOrder}, validate)}, nil
		},
	}
	return frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(validationRevision)), Units: []frame.Unit{unit}})
}
