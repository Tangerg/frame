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

// Workbench state is readable only by the local user that owns it, which is
// also the trust boundary of the Frame Host serving it.
const (
	privateDirectoryMode = fs.FileMode(0o700)
	privateFileMode      = fs.FileMode(0o600)
)

// errTooLarge belongs to the capacity category, so the workbench reports an
// oversized input without translating it.
var errTooLarge = fmt.Errorf("%w: input exceeds its read limit", frame.ErrCapacity)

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

// copyBounded transfers a complete input of at most limit bytes.
func copyBounded(ctx context.Context, writer io.Writer, input io.Reader, limit int64, buffer []byte) (int64, error) {
	reader := contextReader{input, ctx}
	written, err := io.CopyBuffer(writer, io.LimitReader(reader, limit), buffer)
	if err != nil || written < limit {
		return written, err
	}
	return written, requireEnd(reader)
}

// requireEnd probes one byte past a full budget, which tells exact length from
// truncation without writing any byte beyond the limit.
func requireEnd(reader io.Reader) error {
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return errTooLarge
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// A trailing separator on Unix asks the OS to resolve a directory before
// the final open can wait for a FIFO writer.
func openDirectory(path string) (*os.Root, error) {
	if path == "" {
		return nil, frame.ErrInvalid
	}
	if nonblockingOpen != 0 && !os.IsPathSeparator(path[len(path)-1]) {
		path += "/"
	}
	return os.OpenRoot(path)
}

// openRegularIn refuses directories, devices and FIFOs that replaced a checked
// path; the root keeps the open inside the workbench's directory.
func openRegularIn(root *os.Root, path string) (*os.File, int64, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|nonblockingOpen, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open regular file", Path: file.Name(), Err: fs.ErrInvalid}
	}
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	return file, info.Size(), nil
}
