package frame

import (
	"fmt"
)

type Bound interface {
	~int | ~int64 | ~uint64
}

// ResolveLimit returns the fallback for zero and refuses a negative value.
func ResolveLimit[N Bound](name string, value, fallback N) (N, error) {
	if value == 0 {
		return fallback, nil
	}
	if value < 1 {
		return 0, fmt.Errorf("%w: %s limit", ErrInvalid, name)
	}
	return value, nil
}
