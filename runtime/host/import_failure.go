package host

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
)

// ImportFailure retains the exact slot and providers that a declaration plan
// refused. It is an immutable observation, not a plan or permission to execute.
// Its value and returned slices cannot rewrite the original failure.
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

// Providers returns the candidates for ambiguous automatic resolution, or the
// chosen providers for an invalid explicit choice. Missing imports return none.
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
	return fmt.Sprintf("%v: unit %s import %s", f.cause, f.consumer, f.requirement.Slot)
}

// MarshalJSON projects the captured facts. The enclosing error delivery keeps
// its existing category by inspecting Unwrap, rather than parsing this data.
func (f ImportFailure) MarshalJSON() ([]byte, error) {
	if f.cause == nil {
		return nil, frame.ErrInvalid
	}
	return json.Marshal(struct {
		Consumer  frame.UnitRef           `json:"consumer"`
		Import    frame.ImportRequirement `json:"import"`
		Providers []frame.ExportRef       `json:"providers"`
	}{Consumer: f.consumer, Import: f.requirement, Providers: f.providers})
}
