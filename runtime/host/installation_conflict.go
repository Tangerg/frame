package host

import (
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
)

// InstallationUseConflict preserves the exact Use and its admitted graph so
// the original refusal remains explainable after that Use retires.
type InstallationUseConflict struct {
	useID      string
	dependency frame.ReleaseRef
	binding    BindingSnapshot
}

func (e *InstallationUseConflict) UseID() string                { return e.useID }
func (e *InstallationUseConflict) Dependency() frame.ReleaseRef { return e.dependency }
func (e *InstallationUseConflict) Binding() BindingSnapshot     { return e.binding.Clone() }

func (e *InstallationUseConflict) Error() string {
	return fmt.Sprintf("%v: use %s retains %s release %s", ErrInUse, e.useID, e.dependency.InstallationID, e.dependency.Release)
}

func (e *InstallationUseConflict) Unwrap() error { return ErrInUse }

// RetainedDependencyConflict carries one original business owner's reply from
// the admission that refused the change.
type RetainedDependencyConflict struct {
	retention RetainedDependency
}

func (e *RetainedDependencyConflict) Retention() RetainedDependency { return e.retention }

func (e *RetainedDependencyConflict) Error() string {
	dependency := e.retention.Dependency
	return fmt.Sprintf("%v: business owner %s retains %s release %s", ErrInUse, e.retention.OwnerID, dependency.InstallationID, dependency.Release)
}

func (e *RetainedDependencyConflict) Unwrap() error { return ErrInUse }
