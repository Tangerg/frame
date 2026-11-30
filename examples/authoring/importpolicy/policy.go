package importpolicy

import (
	"context"
	_ "embed"
	"fmt"
	"go/parser"
	"go/token"
	"strconv"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/examples/buildcheck"
	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

const analyzerName = "import-policy"

//go:embed policy.go
var implementation []byte

type Policy struct {
	ForbiddenImport string `json:"forbiddenImport"`
}

func Define(analyzers host.Point[buildcheck.AnalyzerMetadata, buildcheck.Analyzer]) (*host.Plugin, error) {
	offer := host.Offer(analyzerName, analyzers)
	unit, err := host.DefineUnit(host.UnitSpec{
		ID: analyzerName, Exports: host.Exports(offer),
		Prepare: func(setup host.Setup) error {
			var policy Policy
			if err := value.DecodeValue(setup.Configuration(), &policy, analyzerName); err != nil {
				return err
			}
			if policy.ForbiddenImport == "" {
				return fmt.Errorf("%w: import policy requires a forbidden import", frame.ErrInvalid)
			}
			return offer.Bind(setup, buildcheck.AnalyzerMetadata{Name: analyzerName, Required: true}, buildcheck.Analyzer(policy.analyze))
		},
	})
	if err != nil {
		return nil, err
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
