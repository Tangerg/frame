package document

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

var ErrSourceChanged = errors.New("document: source revision changed")

// FileReader names the source root held by its original setup.
type FileReader struct {
	root     *os.Root
	maxBytes int64
}

// NewFileReader borrows a source root. The setup that opened it owns its close.
func NewFileReader(root *os.Root, maxBytes int64) (FileReader, error) {
	if root == nil || maxBytes <= 0 {
		return FileReader{}, frame.ErrInvalid
	}
	return FileReader{root: root, maxBytes: maxBytes}, nil
}

func (r FileReader) Reference(ctx context.Context, path string) (DocumentRef, error) {
	source, err := r.load(ctx, path)
	return source.Ref, err
}

func (r FileReader) Read(ctx context.Context, reference DocumentRef) (Document, error) {
	if err := reference.Revision.Validate(); err != nil {
		return Document{}, errors.New("document: exact source identity is required")
	}
	source, err := r.load(ctx, reference.Path)
	if err != nil {
		return Document{}, err
	}
	if source.Ref.Revision != reference.Revision {
		return Document{}, ErrSourceChanged
	}
	return source, nil
}

func (r FileReader) load(ctx context.Context, path string) (_ Document, err error) {
	if !fs.ValidPath(path) || path == "." {
		return Document{}, frame.ErrInvalid
	}
	if err := frame.ContextError(ctx); err != nil {
		return Document{}, err
	}
	file, err := localfile.OpenRegularIn(r.root, path)
	if err != nil {
		return Document{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data, err := boundedio.ReadAll(file, r.maxBytes)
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
