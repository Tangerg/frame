package host

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestCompletedPreparationFailureSurvivesWaiterCancellation(t *testing.T) {
	owner := new(hostState)
	source := frame.UnitRef{InstallationID: "original", UnitID: "main"}
	original := &unitInstance{host: owner, preparation: unitPreparation{done: make(chan struct{})}}
	failure := errors.New("original preparation failed")
	original.preparation.complete(failure)
	plan := bindingPreparation{
		host:      owner,
		binding:   BindingSnapshot{Units: []UnitBinding{{Source: source}}},
		instances: map[frame.UnitRef]*unitInstance{source: original},
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		_, err := plan.prepare(ctx)
		testcheck.ErrorIs(t, err, failure, "observer lost the completed preparation failure")
	}
}
