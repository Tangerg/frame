package document

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

var ErrSourceChanged = errors.New("document: source revision changed")

// FileReader names the source root held by its original setup.
type FileReader struct {
	root     *os.Root
	maxBytes int64
}

// AcquireFileReader keeps the directory handle and its release with Setup.
// A consumer can borrow the reader without gaining the ability to close it.
func AcquireFileReader(setup framehost.Setup, directory string, maxBytes int64) (FileReader, error) {
	if maxBytes <= 0 {
		return FileReader{}, frame.ErrInvalid
	}
	root, _, err := framehost.AcquireResource(setup, "document files", func(context.Context) (*os.Root, error) {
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
	if err := reference.Revision.Validate(); err != nil {
		return "", errors.New("document: exact source identity is required")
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

func (r FileReader) capture(ctx context.Context, path string, text *strings.Builder) (_ value.Digest, err error) {
	if r.root == nil || !fs.ValidPath(path) || path == "." {
		return value.Digest{}, frame.ErrInvalid
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.Digest{}, err
	}
	file, size, err := openRegularIn(r.root, path)
	if err != nil {
		return value.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if size > r.maxBytes {
		return value.Digest{}, errTooLarge
	}
	digest := value.NewDigester()
	var output io.Writer = digest
	if text != nil {
		text.Grow(int(size))
		output = io.MultiWriter(text, digest)
	}
	// A file can grow after Stat. Enforce the byte limit on the stream too.
	var buffer []byte
	if size > 0 {
		buffer = make([]byte, min(size, 32<<10))
	}
	if _, err := copyBounded(ctx, output, file, r.maxBytes, buffer); err != nil {
		return value.Digest{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.Digest{}, err
	}
	return digest.Digest(), nil
}
