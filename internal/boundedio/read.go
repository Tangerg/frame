package boundedio

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/Tangerg/frame/sdk/go"
)

// ErrTooLarge belongs to the capacity category, so callers report an oversized
// input without translating it.
var ErrTooLarge = fmt.Errorf("%w: input exceeds its read limit", frame.ErrCapacity)

// ReadAll returns the complete input if it fits in limit bytes.
func ReadAll(reader io.Reader, limit int64) ([]byte, error) {
	var data bytes.Buffer
	if _, err := Copy(&data, reader, limit); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// Copy transfers a complete input of at most limit bytes. A probe distinguishes
// exact length from truncation without writing any bytes beyond the limit.
func Copy(writer io.Writer, reader io.Reader, limit int64) (int64, error) {
	if limit < 0 {
		return 0, ErrTooLarge
	}
	written, err := io.Copy(writer, io.LimitReader(reader, limit))
	if err != nil || written < limit {
		return written, err
	}
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return written, ErrTooLarge
	} else if !errors.Is(err, io.EOF) {
		return written, err
	}
	return written, nil
}

// ReadLine returns one whole line, including its newline, within limit bytes.
// Bytes after the newline belong to the next operation on the same reader.
// Input that ends inside a line is io.ErrUnexpectedEOF, not a clean end.
func ReadLine(reader *bufio.Reader, limit int) ([]byte, error) {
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
		body, _, terminated := bytes.Cut(buffered, []byte{'\n'})
		if len(body) >= limit-len(line) {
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
