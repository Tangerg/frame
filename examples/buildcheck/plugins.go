package buildcheck

import (
	"context"
	"fmt"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	normalizePassOrder        = 10
	emitPassOrder             = 20
	trimFormatterPriority     = 10
	identityFormatterPriority = 1
	traceAroundOrder          = 1
	maximumLineBytes          = 80
)

func StandardInstallations(contracts Contracts) ([]framehost.InstallationConfig, error) {
	definitions := []struct {
		installation frame.InstallationID
		revision     string
		unit         frame.Unit
	}{
		{"compiler", "buildcheck/compiler/1", compilerUnit(contracts.Passes)},
		{"analysis", "buildcheck/analysis/1", analysisUnit(contracts.Analyzers)},
		{"format", "buildcheck/format/2", formatterUnit(contracts.Formatters)},
		{"trace", "buildcheck/trace/2", tracingUnit(contracts.Around)},
	}
	installations := make([]framehost.InstallationConfig, 0, len(definitions))
	for _, definition := range definitions {
		plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(definition.revision)), Units: []frame.Unit{definition.unit}})
		if err != nil {
			return nil, err
		}
		installations = append(installations, framehost.InstallationConfig{ID: definition.installation, Plugin: plugin, Enabled: true})
	}
	return installations, nil
}

func compilerUnit(point frame.Point[PassMetadata, CompilerPass]) frame.Unit {
	normalization := PassMetadata{Stage: "normalize", Order: normalizePassOrder}
	emission := PassMetadata{Stage: "emit", Order: emitPassOrder}
	normalize := frame.Offer(normalization.Stage, point)
	emit := frame.Offer(emission.Stage, point)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "compiler", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{normalize.Declaration(), emit.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
				normalize.Value(normalization, func(ctx context.Context, input string) (string, error) {
					if err := frame.ContextError(ctx); err != nil {
						return "", err
					}
					return strings.TrimSpace(input), nil
				}),
				emit.Value(emission, func(ctx context.Context, input string) (string, error) {
					if err := frame.ContextError(ctx); err != nil {
						return "", err
					}
					return "compiled(" + input + ")", nil
				}),
			}, nil
		},
	}
}

type lineAnalyzer struct {
	metadata   AnalyzerMetadata
	message    string
	violatedBy func(string) bool
}

func (a lineAnalyzer) analyze(ctx context.Context, input SourceRevision) ([]Diagnostic, error) {
	var found []Diagnostic
	for line, text := range strings.Split(input.Text, "\n") {
		if err := frame.ContextError(ctx); err != nil {
			return nil, err
		}
		if a.violatedBy(text) {
			found = append(found, Diagnostic{Analyzer: a.metadata.Name, Line: line + 1, Message: a.message})
		}
	}
	return found, nil
}

func analysisUnit(point frame.Point[AnalyzerMetadata, Analyzer]) frame.Unit {
	unfinished := lineAnalyzer{
		metadata:   AnalyzerMetadata{Name: "todo", Required: true},
		message:    "unfinished work",
		violatedBy: func(text string) bool { return strings.Contains(text, "TODO") },
	}
	longLine := lineAnalyzer{
		metadata:   AnalyzerMetadata{Name: "long-line"},
		message:    fmt.Sprintf("line exceeds %d bytes", maximumLineBytes),
		violatedBy: func(text string) bool { return len(text) > maximumLineBytes },
	}
	todo := frame.Offer(unfinished.metadata.Name, point)
	length := frame.Offer(longLine.metadata.Name, point)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "analysis", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{todo.Declaration(), length.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
				todo.Value(unfinished.metadata, unfinished.analyze),
				length.Value(longLine.metadata, longLine.analyze),
			}, nil
		},
	}
}

func formatterUnit(point frame.Point[FormatterMetadata, Formatter]) frame.Unit {
	trimmed := FormatterMetadata{Name: "trim", Priority: trimFormatterPriority}
	unchanged := FormatterMetadata{Name: "identity", Priority: identityFormatterPriority}
	trim := frame.Offer(trimmed.Name, point)
	identity := frame.Offer(unchanged.Name, point)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "format", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{trim.Declaration(), identity.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
				trim.Value(trimmed, func(ctx context.Context, text string) (string, error) {
					if err := frame.ContextError(ctx); err != nil {
						return "", err
					}
					return strings.TrimSpace(text) + "\n", nil
				}),
				identity.Value(unchanged, func(ctx context.Context, text string) (string, error) {
					if err := frame.ContextError(ctx); err != nil {
						return "", err
					}
					return text, nil
				}),
			}, nil
		},
	}
}

func tracingUnit(point frame.Point[AroundMetadata, Around]) frame.Unit {
	metadata := AroundMetadata{Name: "trace", Order: traceAroundOrder}
	trace := frame.Offer(metadata.Name, point)
	return frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "trace", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{trace.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
				trace.Value(metadata, func(ctx context.Context, _ SourceRevision, next Next) (Report, error) {
					report, err := next(ctx)
					report.Trace = append([]string{metadata.Name + ":enter"}, report.Trace...)
					report.Trace = append(report.Trace, metadata.Name+":leave")
					return report, err
				}),
			}, nil
		},
	}
}
