package localfile

import (
	"errors"
)

// ErrLocked reports that another owner holds the lock. It is the only lock
// failure an owner may translate into its own contention category.
var ErrLocked = errors.New("localfile: lock held by another owner")

var errNotOriginal = errors.New("localfile: authority requires an original regular file")
