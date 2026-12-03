package document

import (
	"context"
	json "encoding/json/v2"
	"html"
	"os"
	"strings"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

const (
	fileReaderUnitID            framehost.UnitID  = "files"
	fileReadExportName                            = "read"
	fileReaderRevision                            = "document/file-reader/1"
	maximumDocumentBytes                          = 4 << 20
	converterUnitID             framehost.UnitID  = "converter"
	converterRevisionPrefix                       = "document/converter/"
	initialConverterRevision    ConverterRevision = "1"
	updatedConverterRevision    ConverterRevision = "2"
	fileImportSlot                                = "files"
	markdownExportName                            = "markdown"
	markdownFormat                                = "markdown"
	defaultMarkdownPriority                       = 10
	validationUnitID            framehost.UnitID  = "validation"
	validationRevision                            = "document/validation/1"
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
	files, initialConverter, updatedConverter, validators *framehost.Plugin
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

func (r nativeReleases) definitions() []*framehost.Plugin {
	return []*framehost.Plugin{r.files, r.initialConverter, r.updatedConverter, r.validators}
}

func (r nativeReleases) converter(revision ConverterRevision) (*framehost.Plugin, error) {
	switch revision {
	case initialConverterRevision:
		return r.initialConverter, nil
	case updatedConverterRevision:
		return r.updatedConverter, nil
	default:
		return nil, frame.ErrInvalid
	}
}

func FilePlugin(contracts Contracts) (*framehost.Plugin, error) {
	unit := framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID:      fileReaderUnitID,
			Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: fileReadExportName, Contract: contracts.Files.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			var configuration FileConfiguration
			if err := json.Unmarshal(setup.Configuration(), &configuration); err != nil {
				return nil, err
			}
			root, _, err := framehost.AcquireResource(setup, "document files", func(context.Context) (*os.Root, error) {
				return os.OpenRoot(configuration.Directory)
			}, (*os.Root).Close)
			if err != nil {
				return nil, err
			}
			reader, err := NewFileReader(root, maximumDocumentBytes)
			if err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Export(fileReadExportName, contracts.Files).Value(reader)}, nil
		},
	}
	return framehost.Define(framehost.Definition{Revision: value.Hash([]byte(fileReaderRevision)), Units: []framehost.Unit{unit}})
}

func converterPlugin(contracts Contracts, revision ConverterRevision) (*framehost.Plugin, error) {
	unit := framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID:      converterUnitID,
			Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: fileImportSlot, Contract: contracts.Files.Ref()}},
			Exports: []framehost.ExportDeclaration{{Name: markdownExportName, Contract: contracts.Converters.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			files, err := framehost.Import(setup, fileImportSlot, contracts.Files)
			if err != nil {
				return nil, err
			}
			convert := Converter(func(ctx context.Context, reference DocumentRef) (Converted, error) {
				document, err := files.Read(ctx, reference)
				if err != nil {
					return Converted{}, err
				}
				result := Converted{Source: reference}
				var output strings.Builder
				for _, line := range strings.Split(document.Text, "\n") {
					if err := frame.ContextError(ctx); err != nil {
						return Converted{}, err
					}
					switch {
					case strings.HasPrefix(line, "# "):
						title := strings.TrimPrefix(line, "# ")
						result.Title = title
						output.WriteString("<h1>" + html.EscapeString(title) + "</h1>\n")
					case line != "":
						output.WriteString("<p>" + html.EscapeString(line) + "</p>\n")
					}
				}
				result.HTML = output.String()
				return result, nil
			})
			return []framehost.ExportValue{framehost.Offer(markdownExportName, contracts.Converters).Value(ConverterMetadata{Format: markdownFormat, Priority: defaultMarkdownPriority}, convert)}, nil
		},
	}
	return framehost.Define(framehost.Definition{Revision: value.Hash([]byte(converterRevisionPrefix + string(revision))), Units: []framehost.Unit{unit}})
}

func ValidationPlugin(contracts Contracts) (*framehost.Plugin, error) {
	unit := framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID:      validationUnitID,
			Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: titleValidatorExportName, Contract: contracts.Validators.Ref()}},
		},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer(titleValidatorExportName, contracts.Validators).Value(ValidatorMetadata{Name: titleRuleName, Order: defaultTitleValidationOrder}, Validator(func(ctx context.Context, converted Converted) ([]Diagnostic, error) {
				if err := frame.ContextError(ctx); err != nil {
					return nil, err
				}
				if converted.Title == "" {
					return []Diagnostic{{Rule: titleRuleName, Message: "document has no level-one heading"}}, nil
				}
				return nil, nil
			}))}, nil
		},
	}
	return framehost.Define(framehost.Definition{Revision: value.Hash([]byte(validationRevision)), Units: []framehost.Unit{unit}})
}
