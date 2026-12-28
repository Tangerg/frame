package localfile

import (
	"os"
)

// SyncDirectory does nothing, because Windows documents no flush for a
// directory. RenameWriteThrough makes a rename durable instead.
func SyncDirectory(*os.Root, string) error { return nil }
