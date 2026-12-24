package document

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/sdk/go"
)

const (
	privateDirectoryMode = fs.FileMode(0o700)
	privateFileMode      = fs.FileMode(0o600)
)

var errTooLarge = fmt.Errorf("%w: the document or file is too large", frame.ErrCapacity)

type contextReader struct {
	io.Reader
	ctx context.Context
}

func (r contextReader) Read(chunk []byte) (int, error) {
	if err := frame.ContextError(r.ctx); err != nil {
		return 0, err
	}
	return r.Reader.Read(chunk)
}

func copyBounded(ctx context.Context, writer io.Writer, input io.Reader, limit int64, buffer []byte) (int64, error) {
	reader := contextReader{input, ctx}
	written, err := io.CopyBuffer(writer, io.LimitReader(reader, limit), buffer)
	if err != nil || written < limit {
		return written, err
	}
	return written, requireEnd(reader)
}

func requireEnd(reader io.Reader) error {
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return errTooLarge
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// A trailing slash makes open refuse a FIFO. Without it, os.OpenRoot waits
// for a writer.
func openDirectory(path string) (*os.Root, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: the path of a directory is empty", frame.ErrInvalid)
	}
	if nonblockingOpen != 0 && !os.IsPathSeparator(path[len(path)-1]) {
		path += "/"
	}
	return os.OpenRoot(path)
}

func openRegularIn(root *os.Root, path string) (*os.File, int64, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|nonblockingOpen, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%w: %s is not a regular file", frame.ErrInvalid, path)
	}
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	return file, info.Size(), nil
}
