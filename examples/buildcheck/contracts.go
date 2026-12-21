// Package buildcheck is an independent consumer of Frame. Source revisions,
// compilation phases and diagnostic policies belong to this application.
package buildcheck

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

type Diagnostic struct {
	Analyzer string `json:"analyzer"`
	Message  string `json:"message"`
	Line     int    `json:"line"`
}
type Report struct {
	Output      string       `json:"output"`
	Diagnostics []Diagnostic `json:"diagnostics"`
	Failures    []string     `json:"failures"`
	Trace       []string     `json:"trace"`
}
type Result struct {
	Source SourceRevision `json:"source"`
	Report
	Patch Patch `json:"patch"`
}

type CompilerPass func(context.Context, string) (string, error)
type Analyzer func(context.Context, SourceRevision) ([]Diagnostic, error)
type Formatter func(context.Context, string) (string, error)
type Next func(context.Context) (Report, error)
type Around func(context.Context, SourceRevision, Next) (Report, error)

type PassMetadata struct {
	Stage string `json:"stage"`
	Order int    `json:"order"`
}
type AnalyzerMetadata struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}
type FormatterMetadata struct {
	Name     string `json:"name"`
	Priority int    `json:"priority"`
}
type AroundMetadata struct {
	Name  string `json:"name"`
	Order int    `json:"order"`
}

type Contracts struct {
	Passes     frame.Point[PassMetadata, CompilerPass]
	Analyzers  frame.Point[AnalyzerMetadata, Analyzer]
	Formatters frame.Point[FormatterMetadata, Formatter]
	Around     frame.Point[AroundMetadata, Around]
}

func NewContracts() (Contracts, error) {
	var contracts Contracts
	var err error
	contracts.Passes, err = frame.NewPoint[PassMetadata, CompilerPass]("build.compiler-passes", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Analyzers, err = frame.NewPoint[AnalyzerMetadata, Analyzer]("build.analyzers", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Formatters, err = frame.NewPoint[FormatterMetadata, Formatter]("build.formatters", "2")
	if err != nil {
		return contracts, err
	}
	contracts.Around, err = frame.NewPoint[AroundMetadata, Around]("build.around", "2")
	return contracts, err
}
