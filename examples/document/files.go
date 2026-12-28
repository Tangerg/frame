package document

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

var ErrSourceChanged = errors.New("document: the file has changed since its digest was taken")

type FileReader struct {
	root     *os.Root
	maxBytes int64
}

func AcquireFileReader(setup frame.Setup, directory string, maxBytes int64) (FileReader, error) {
	if maxBytes <= 0 {
		return FileReader{}, fmt.Errorf("%w: the size limit of a document is %d bytes; use a positive value", frame.ErrInvalid, maxBytes)
	}
	root, _, err := frame.AcquireResource(setup, "document files", func(context.Context) (*os.Root, error) {
		return openDirectory(directory)
	}, (*os.Root).Close)
	if err != nil {
		return FileReader{}, err
	}
	return FileReader{root: root, maxBytes: maxBytes}, nil
}

func (r FileReader) Reference(ctx context.Context, path string) (DocumentRef, error) {
	revision, err := r.capture(ctx, path, nil)
	if err != nil {
		return DocumentRef{}, err
	}
	return DocumentRef{Path: path, Revision: revision}, nil
}

func (r FileReader) Read(ctx context.Context, reference DocumentRef) (string, error) {
	if err := reference.validate(); err != nil {
		return "", err
	}
	var text strings.Builder
	revision, err := r.capture(ctx, reference.Path, &text)
	if err != nil {
		return "", err
	}
	if revision != reference.Revision {
		return "", ErrSourceChanged
	}
	return text.String(), nil
}

func (r FileReader) capture(ctx context.Context, path string, text *strings.Builder) (_ framevalue.Digest, err error) {
	if err := validateDocumentPath(path); err != nil {
		return framevalue.Digest{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return framevalue.Digest{}, err
	}
	file, size, err := openRegularIn(r.root, path)
	if err != nil {
		return framevalue.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if size > r.maxBytes {
		return framevalue.Digest{}, errTooLarge
	}
	digest := framevalue.NewDigester()
	var output io.Writer = digest
	if text != nil {
		text.Grow(int(size))
		output = io.MultiWriter(text, digest)
	}
	var buffer []byte
	if size > 0 {
		buffer = make([]byte, min(size, 32<<10))
	}
	if _, err := copyBounded(ctx, output, file, r.maxBytes, buffer); err != nil {
		return framevalue.Digest{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return framevalue.Digest{}, err
	}
	return digest.Digest(), nil
}
