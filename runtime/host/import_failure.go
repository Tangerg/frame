package host

import (
	jsonv1 "encoding/json"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
)

// ImportFailure names the slot that Plan could not bind.
type ImportFailure struct {
	consumer    frame.UnitRef
	requirement frame.ImportRequirement
	providers   []frame.ExportRef
	cause       error
}

func importFailure(consumer frame.UnitRef, requirement frame.ImportRequirement, providers []frame.ExportRef, cause error) ImportFailure {
	return ImportFailure{consumer: consumer, requirement: requirement, providers: slices.Clone(providers), cause: cause}
}

func (f ImportFailure) Consumer() frame.UnitRef         { return f.consumer }
func (f ImportFailure) Import() frame.ImportRequirement { return f.requirement }

// Providers returns the candidates of an ambiguous slot or the providers of an
// invalid choice. It is empty for a missing provider.
func (f ImportFailure) Providers() []frame.ExportRef { return slices.Clone(f.providers) }

func (f ImportFailure) Unwrap() error {
	if f.cause == nil {
		return frame.ErrInvalid
	}
	return f.cause
}

func (f ImportFailure) Error() string {
	if f.cause == nil {
		return frame.ErrInvalid.Error()
	}
	return fmt.Sprintf("%v: import %s of unit %s", f.cause, f.requirement.Slot, f.consumer)
}

func (f ImportFailure) MarshalJSON() ([]byte, error) {
	if f.cause == nil {
		return nil, frame.ErrInvalid
	}
	return jsonv1.Marshal(struct {
		Consumer  frame.UnitRef           `json:"consumer"`
		Import    frame.ImportRequirement `json:"import"`
		Providers []frame.ExportRef       `json:"providers"`
	}{Consumer: f.consumer, Import: f.requirement, Providers: f.providers})
}
