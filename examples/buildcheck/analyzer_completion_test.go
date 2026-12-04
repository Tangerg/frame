package buildcheck_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/examples/buildcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestAnalyzerCompletion(t *testing.T) {
	for _, required := range []bool{true, false} {
		name := "optional"
		if required {
			name = "required"
		}
		t.Run(name, func(t *testing.T) {
			e, ctx := engine(t, "source input")
			failure := errors.New("analyzer failed")
			install(t, ctx, e, "completion-analyzer", framehost.Offer("completion", e.Contracts().Analyzers).Value(
				buildcheck.AnalyzerMetadata{Name: "completion", Required: required},
				buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
					return nil, failure
				})))
			result, err := e.Run(ctx)
			if required && !errors.Is(err, failure) {
				t.Fatalf("required analyzer failure was not returned: %v", err)
			}
			if !required && len(result.Failures) == 0 {
				t.Error("optional analyzer failure was omitted")
			}
		})
	}
}
