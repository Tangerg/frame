package localfile

import (
	"io/fs"
)

const (
	PrivateDirectoryMode = fs.FileMode(0o700)
	PrivateFileMode      = fs.FileMode(0o600)
)

const (
	PublicDirectoryMode = fs.FileMode(0o755)
	PublicFileMode      = fs.FileMode(0o644)
)
