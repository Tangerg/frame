package managed

import (
	"github.com/Tangerg/frame/runtime/distribution"
	"github.com/Tangerg/frame/sdk/go"
)

var _ distribution.ArchiveDriver = (*Driver)(nil)

// ValidateArchiveUnit admits the same executable archive shape for each stdio protocol.
// Protocol negotiation runs later, against the approved package and live peer.
func (*Driver) ValidateArchiveUnit(_ frame.ReleaseRef, unit distribution.Unit) error {
	return unit.ValidateProcessEntry()
}
