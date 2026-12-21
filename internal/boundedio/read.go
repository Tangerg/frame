package boundedio

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/Tangerg/frame/sdk/go"
)

// ErrTooLarge belongs to the capacity category, so callers report an oversized
// input without translating it.
var ErrTooLarge = fmt.Errorf("%w: input exceeds its read limit", frame.ErrCapacity)

// ReadAll returns the complete input if it fits in limit bytes. A file
// may change after Stat, so its reported size only guides allocation.
func ReadAll(reader io.Reader, sizeHint, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, ErrTooLarge
	}
	if sizeHint >= bytes.MinRead && sizeHint <= limit && sizeHint <= math.MaxInt-bytes.MinRead {
		// Buffer.ReadFrom reserves MinRead even for the read that discovers EOF.
		data := bytes.NewBuffer(make([]byte, 0, sizeHint+bytes.MinRead))
		if _, err := Copy(data, reader, limit); err != nil {
			return nil, err
		}
		return data.Bytes(), nil
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) == limit {
		if err := requireEnd(reader); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// Copy transfers a complete input of at most limit bytes.
func Copy(writer io.Writer, reader io.Reader, limit int64) (int64, error) {
	if limit < 0 {
		return 0, ErrTooLarge
	}
	written, err := io.Copy(writer, io.LimitReader(reader, limit))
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
		return ErrTooLarge
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

const LineDelimiter byte = '\n'

// ReadLine returns one whole line, including its newline, within limit bytes.
// Bytes after the newline belong to the next operation on the same reader.
// Input that ends inside a line is io.ErrUnexpectedEOF, not a clean end.
func ReadLine(reader *bufio.Reader, limit int) ([]byte, error) {
	return ReadLineChecked(reader, func(size int, _ bool) bool { return size <= limit })
}

// ReadLineChecked asks admit to accept each buffered prefix before reading
// more. Size includes the newline, even when it has not arrived yet.
func ReadLineChecked(reader *bufio.Reader, admit func(size int, complete bool) bool) ([]byte, error) {
	var line []byte
	for {
		if _, err := reader.Peek(1); err != nil {
			if len(line) > 0 && errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		// Inspect what this read supplied before asking a peer for more data.
		// A full budget without a newline already rules out a complete frame.
		buffered, _ := reader.Peek(reader.Buffered())
		body, _, terminated := bytes.Cut(buffered, []byte{LineDelimiter})
		if !admit(len(line)+len(body)+1, terminated) {
			return nil, ErrTooLarge
		}
		size := len(body)
		if terminated {
			size++
		}
		line = append(line, buffered[:size]...)
		_, _ = reader.Discard(size)
		if terminated {
			return line, nil
		}
	}
}
