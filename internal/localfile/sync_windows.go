package localfile

import (
	"os"
)

// SyncDirectory has nothing to flush: NTFS offers no directory flush, so
// namespace changes that must survive a crash use write-through renames.
func SyncDirectory(*os.Root, string) error { return nil }
