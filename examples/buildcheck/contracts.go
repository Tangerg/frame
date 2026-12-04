// Package buildcheck is an independent consumer of Frame. Source revisions,
// compilation phases and diagnostic policies belong to this application.
package buildcheck

import (
	"context"

	framehost "github.com/Tangerg/frame/sdk/go/host"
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
	Passes     framehost.Point[PassMetadata, CompilerPass]
	Analyzers  framehost.Point[AnalyzerMetadata, Analyzer]
	Formatters framehost.Point[FormatterMetadata, Formatter]
	Around     framehost.Point[AroundMetadata, Around]
}

func NewContracts() (Contracts, error) {
	var contracts Contracts
	var err error
	contracts.Passes, err = framehost.NewPoint[PassMetadata, CompilerPass]("build.compiler-passes", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Analyzers, err = framehost.NewPoint[AnalyzerMetadata, Analyzer]("build.analyzers", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Formatters, err = framehost.NewPoint[FormatterMetadata, Formatter]("build.formatters", "2")
	if err != nil {
		return contracts, err
	}
	contracts.Around, err = framehost.NewPoint[AroundMetadata, Around]("build.around", "2")
	return contracts, err
}
