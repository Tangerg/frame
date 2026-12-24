package browser

import "github.com/Tangerg/frame/sdk/go"

// Object names a value that exists only in the Runtime that prepared it.
type Object struct{ ID string }

func (*Bridge) ValidateExport(export frame.ExportValue) error {
	if object, ok := export.Value.(Object); !ok || !frame.ValidName(object.ID) {
		return tell(frame.ErrContractMismatch, "the export %q of a browser unit needs the ID of an object", export.Name)
	}
	return nil
}
