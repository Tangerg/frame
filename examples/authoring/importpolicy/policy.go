package importpolicy

import (
	"context"
	_ "embed"
	"fmt"
	"go/parser"
	"go/token"
	"strconv"

	"github.com/Tangerg/frame/examples/buildcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const analyzerName = "import-policy"

//go:embed policy.go
var implementation []byte

type Policy struct {
	ForbiddenImport string `json:"forbiddenImport"`
}

func Define(analyzers frame.Point[buildcheck.AnalyzerMetadata, buildcheck.Analyzer]) (*frame.Plugin, error) {
	offer := frame.Offer(analyzerName, analyzers)
	unit := frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: analyzerName, Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{offer.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			var policy Policy
			if err := framevalue.DecodeValue(setup.Configuration(), &policy, analyzerName); err != nil {
				return nil, err
			}
			if policy.ForbiddenImport == "" {
				return nil, fmt.Errorf("%w: forbiddenImport is empty in the configuration", frame.ErrInvalid)
			}
			return []frame.ExportValue{offer.Value(buildcheck.AnalyzerMetadata{Name: analyzerName, Required: true}, policy.analyze)}, nil
		},
	}
	return frame.Define(frame.Definition{Revision: framevalue.Hash(implementation), Units: []frame.Unit{unit}})
}

func (p Policy) analyze(ctx context.Context, input buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	files := token.NewFileSet()
	source, err := parser.ParseFile(files, "source.go", input.Text, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var diagnostics []buildcheck.Diagnostic
	for _, spec := range source.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		if path == p.ForbiddenImport {
			diagnostics = append(diagnostics, buildcheck.Diagnostic{
				Analyzer: analyzerName, Message: fmt.Sprintf("import %q is forbidden", path),
				Line: files.Position(spec.Pos()).Line,
			})
		}
	}
	return diagnostics, nil
}
