package managed

import (
	"github.com/Tangerg/frame/runtime/distribution"
	"github.com/Tangerg/frame/sdk/go"
)

var _ distribution.ArchiveDriver = (*Driver)(nil)

func (*Driver) ValidateArchiveUnit(_ frame.ReleaseRef, unit distribution.Unit) error {
	return unit.ValidateProcessEntry()
}
