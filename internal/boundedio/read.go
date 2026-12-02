package boundedio

import (
	"bytes"
	"errors"
	"io"
)

var ErrTooLarge = errors.New("input exceeds its read limit")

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
