package document

import (
	"bytes"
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

// readBounded returns the complete input if it fits in limit bytes.
func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	var data bytes.Buffer
	if _, err := copyBounded(&data, reader, limit); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// copyBounded transfers a complete input of at most limit bytes. A one-byte
// probe distinguishes exact length from truncation without writing past limit.
func copyBounded(writer io.Writer, reader io.Reader, limit int64) (int64, error) {
	written, err := io.Copy(writer, io.LimitReader(reader, limit))
	if err != nil || written < limit {
		return written, err
	}
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return written, errTooLarge
	} else if !errors.Is(err, io.EOF) {
		return written, err
	}
	return written, nil
}

// openRegularIn refuses directories, devices and FIFOs that replaced a checked
// path; the root keeps the open inside the workbench's directory.
func openRegularIn(root *os.Root, path string) (*os.File, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|nonblockingOpen, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open regular file", Path: file.Name(), Err: fs.ErrInvalid}
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}
