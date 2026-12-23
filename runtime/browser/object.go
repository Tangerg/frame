package browser

import frame "github.com/Tangerg/frame/sdk/go"

// Object names a value that exists only in the Runtime that prepared it.
type Object struct{ ID string }

func (*Bridge) ValidateExport(export frame.ExportValue) error {
	if object, ok := export.Value.(Object); !ok || !frame.ValidName(object.ID) {
		return mismatch("an export of this Realm requires a named object")
	}
	return nil
}
