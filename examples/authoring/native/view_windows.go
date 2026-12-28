package native

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// FILE_FLAG_DELETE_ON_CLOSE deletes this file, not whatever has its name by
// then.
func newViewFile(directory string) (*os.File, error) {
	path := filepath.Join(directory, "view-"+rand.Text()+".html")
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|windows.O_FILE_FLAG_DELETE_ON_CLOSE, 0o600)
}
