package localfile

import (
	"errors"
)

var ErrLocked = errors.New("localfile: lock held by another owner")

var errNotOriginal = errors.New("localfile: authority requires an original regular file")
