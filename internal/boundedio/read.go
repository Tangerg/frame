package boundedio

import (
	"errors"
	"io"
)

var ErrTooLarge = errors.New("input exceeds its read limit")

// ReadAll admits a complete input of at most limit bytes. It reads beyond the
// admitted range only to distinguish exact length from truncation.
func ReadAll(reader io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) < limit {
		return data, nil
	}
	// A separate probe also admits math.MaxInt64 without overflowing the limit.
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return nil, ErrTooLarge
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return data, nil
}
