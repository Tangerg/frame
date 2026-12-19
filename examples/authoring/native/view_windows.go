package native

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// NTFS associates deletion with the handle at creation time. Closing a
// View never looks up its old name, which might now belong to another file.
func newViewFile(directory string) (*os.File, error) {
	path := filepath.Join(directory, "view-"+rand.Text()+".html")
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|windows.O_FILE_FLAG_DELETE_ON_CLOSE, 0600)
}
