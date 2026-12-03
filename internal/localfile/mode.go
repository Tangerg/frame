// Package localfile owns the private permissions, regular-file admission,
// exclusive authority locks, directory durability and generated-file
// publication shared by the module's local stores and tools.
package localfile

import (
	"io/fs"
)

// State that authorizes or proves work is readable only by the OS user that
// owns it; Frame's trust boundary is that same local user.
const (
	PrivateDirectoryMode = fs.FileMode(0o700)
	PrivateFileMode      = fs.FileMode(0o600)
)

// Generated sources are ordinary files of the consumer's checkout.
const (
	PublicDirectoryMode = fs.FileMode(0o755)
	PublicFileMode      = fs.FileMode(0o644)
)
