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
	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

const analyzerName = "import-policy"

//go:embed policy.go
var implementation []byte

type Policy struct {
	ForbiddenImport string `json:"forbiddenImport"`
}

func Define(analyzers host.Point[buildcheck.AnalyzerMetadata, buildcheck.Analyzer]) (*host.Plugin, error) {
	offer := host.Offer(analyzerName, analyzers)
	unit := host.Unit{
		Declaration: host.UnitDeclaration{
			ID: analyzerName, Profile: host.NativeGo,
			Exports: []host.ExportDeclaration{offer.Declaration()},
		},
		Setup: func(_ context.Context, setup host.Setup) ([]host.ExportValue, error) {
			var policy Policy
			if err := value.DecodeValue(setup.Configuration(), &policy, analyzerName); err != nil {
				return nil, err
			}
			if policy.ForbiddenImport == "" {
				return nil, fmt.Errorf("%w: import policy requires a forbidden import", frame.ErrInvalid)
			}
			return []host.ExportValue{offer.Value(buildcheck.AnalyzerMetadata{Name: analyzerName, Required: true}, policy.analyze)}, nil
		},
	}
	return host.Define(host.Definition{Revision: value.Hash(implementation), Units: []host.Unit{unit}})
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
