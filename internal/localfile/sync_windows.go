package localfile

import (
	"os"
)

// NTFS has no directory flush. RenameWriteThrough makes a rename durable
// instead.
func SyncDirectory(*os.Root, string) error { return nil }
