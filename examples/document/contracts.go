// Package document is a document-workbench consumer of Frame. Document identity,
// source revisions, conversion policy and task results belong to this application.
package document

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go/browser"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

var ErrTaskFinished = errors.New("document: task is already terminal")

type DocumentRef struct {
	Path     string       `json:"path"`
	Revision value.Digest `json:"revision"`
}
type Document struct {
	Ref  DocumentRef `json:"ref"`
	Text string      `json:"text"`
}
type Converted struct {
	Source DocumentRef `json:"source"`
	HTML   string      `json:"html"`
	Title  string      `json:"title"`
}
type Diagnostic struct {
	Rule    string `json:"rule"`
	Message string `json:"message"`
}
type ConverterMetadata struct {
	Format   string `json:"format"`
	Priority int    `json:"priority"`
}
type ValidatorMetadata struct {
	Name  string `json:"name"`
	Order int    `json:"order"`
}
type PreviewMetadata struct {
	Format   string `json:"format"`
	Priority int    `json:"priority"`
}
type Converter func(context.Context, DocumentRef) (Converted, error)
type Validator func(context.Context, Converted) ([]Diagnostic, error)

type Contracts struct {
	Files      framehost.Contract[FileReader]
	Converters framehost.Point[ConverterMetadata, Converter]
	Validators framehost.Point[ValidatorMetadata, Validator]
	Previews   framehost.Point[PreviewMetadata, browser.Object]
	Theme      framehost.Contract[*distribution.Resources]
}

func NewContracts() (Contracts, error) {
	var contracts Contracts
	var err error
	contracts.Files, err = framehost.NewContract[FileReader]("documents.file-reader", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Converters, err = framehost.NewPoint[ConverterMetadata, Converter]("documents.converters", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Validators, err = framehost.NewPoint[ValidatorMetadata, Validator]("documents.validators", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Previews, err = framehost.NewPoint[PreviewMetadata, browser.Object]("documents.previews", "1")
	if err != nil {
		return contracts, err
	}
	contracts.Theme, err = framehost.NewContract[*distribution.Resources]("documents.theme", "1")
	return contracts, err
}

// Selection rules name the consumer policies a capture applies. A rule name
// identifies exactly one ordering, so a changed policy needs a new name.
const (
	markdownConverterRule = "documents.markdown-priority/1"
	ValidationOrderRule   = "documents.validation-order/1"
)

// PreferredConverter selects the highest-priority converter for format. Equal
// priorities keep snapshot order, which is the catalog's stable source order.
func PreferredConverter(format string) func([]framehost.Candidate[ConverterMetadata, Converter]) (framehost.Candidate[ConverterMetadata, Converter], error) {
	return func(candidates []framehost.Candidate[ConverterMetadata, Converter]) (framehost.Candidate[ConverterMetadata, Converter], error) {
		matching := slices.DeleteFunc(candidates, func(candidate framehost.Candidate[ConverterMetadata, Converter]) bool {
			return candidate.Metadata.Format != format
		})
		if len(matching) == 0 {
			return framehost.Candidate[ConverterMetadata, Converter]{}, fmt.Errorf("%w: no %s converter", framehost.ErrUnavailable, format)
		}
		return slices.MinFunc(matching, func(a, b framehost.Candidate[ConverterMetadata, Converter]) int {
			return cmp.Compare(b.Metadata.Priority, a.Metadata.Priority)
		}), nil
	}
}

// OrderValidators runs validators by declared order, then name. Equal metadata
// keeps snapshot order.
func OrderValidators(candidates []framehost.Candidate[ValidatorMetadata, Validator]) ([]framehost.Candidate[ValidatorMetadata, Validator], error) {
	slices.SortStableFunc(candidates, func(a, b framehost.Candidate[ValidatorMetadata, Validator]) int {
		return cmp.Or(cmp.Compare(a.Metadata.Order, b.Metadata.Order), cmp.Compare(a.Metadata.Name, b.Metadata.Name))
	})
	return candidates, nil
}
