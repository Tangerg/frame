package host

import (
	"context"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
)

// UseApproval is the stored record of one surviving execution's Use. A store
// may index the JSON names, so changing them breaks stored data.
type UseApproval struct {
	ID              string          `json:"id"`
	ParentID        string          `json:"parentId,omitzero"`
	ExecutionID     string          `json:"executionId"`
	Instances       []string        `json:"instances"`
	Realm           RealmID         `json:"realm"`
	Scope           ScopeID         `json:"scope"`
	ScopeGeneration uint64          `json:"scopeGeneration"`
	Epoch           uint64          `json:"epoch"`
	Binding         BindingSnapshot `json:"binding"`
}

func (a UseApproval) clone() UseApproval {
	a.Instances = slices.Clone(a.Instances)
	a.Binding = a.Binding.Clone()
	return a
}

func (a UseApproval) Validate() error {
	if err := frame.ValidateName("use ID", a.ID); err != nil {
		return err
	}
	if a.ParentID != "" {
		if err := frame.ValidateName("parent use ID", a.ParentID); err != nil {
			return err
		}
		if a.ParentID == a.ID {
			return fmt.Errorf("%w: a use cannot be its own parent", frame.ErrInvalid)
		}
	}
	if err := frame.ValidateName("execution ID", a.ExecutionID); err != nil {
		return err
	}
	if err := a.Realm.Validate(); err != nil {
		return err
	}
	if err := a.Scope.Validate(); err != nil {
		return err
	}
	if a.ScopeGeneration == 0 || a.Epoch == 0 {
		return fmt.Errorf("%w: a use approval needs the generation of its scope and an epoch", frame.ErrInvalid)
	}
	instances := make(map[string]struct{}, len(a.Instances))
	for _, id := range a.Instances {
		if err := frame.ValidateName("instance ID", id); err != nil {
			return err
		}
		if _, duplicate := instances[id]; duplicate {
			return fmt.Errorf("%w: the use approval lists instance %s twice", frame.ErrInvalid, id)
		}
		instances[id] = struct{}{}
	}
	return a.Binding.Validate()
}

// ExecutionProtection stores the approval of a Use before its surviving
// execution may start. ApproveUse may return NotCommitted only when the
// approval can never commit. SettleUse runs after ApproveUse has ended, for
// an approval that committed or may have committed, and must release it or
// prove that it can never commit.
type ExecutionProtection interface {
	ApproveUse(context.Context, UseApproval) (CommitState, error)
	SettleUse(context.Context, UseApproval, frame.ReleaseProof) error
}
