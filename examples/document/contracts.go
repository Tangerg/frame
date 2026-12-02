// Package document is a document-workbench consumer of Frame. Document identity,
// source revisions, conversion policy and task results belong to this application.
package document

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/browser"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

var ErrSourceChanged = errors.New("document: source revision changed")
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
type FileReader func(context.Context, DocumentRef) (Document, error)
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

func readDocument(ctx context.Context, root *os.Root, reference DocumentRef) (Document, error) {
	if reference.Revision.Validate() != nil {
		return Document{}, errors.New("document: exact source identity is required")
	}
	source, err := loadDocument(ctx, root, reference.Path)
	if err != nil {
		return Document{}, err
	}
	if source.Ref.Revision != reference.Revision {
		return Document{}, ErrSourceChanged
	}
	return source, nil
}

const maximumDocumentBytes = 4 << 20

func loadDocument(ctx context.Context, root *os.Root, path string) (Document, error) {
	if !fs.ValidPath(path) || path == "." {
		return Document{}, frame.ErrInvalid
	}
	file, err := localfile.OpenRegularIn(root, path)
	if err != nil {
		return Document{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Document{}, err
	}
	if info.Size() > maximumDocumentBytes {
		return Document{}, frame.ErrCapacity
	}
	if err := frame.ContextError(ctx); err != nil {
		return Document{}, err
	}
	data, err := boundedio.ReadAll(file, maximumDocumentBytes)
	if err == boundedio.ErrTooLarge {
		return Document{}, frame.ErrCapacity
	}
	if err != nil {
		return Document{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return Document{}, err
	}
	return Document{Ref: DocumentRef{Path: path, Revision: value.Hash(data)}, Text: string(data)}, nil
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
