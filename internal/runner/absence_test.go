package runner

import (
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestAbsentProofRequiresTheOriginalDurableFence(t *testing.T) {
	_, client, ctx := serveFixture(t)
	testcheck.NoError(t, client.Fence(ctx, 1))
	identity, err := client.Identity(ctx)
	testcheck.NoError(t, err)
	request := AttemptRef{AttemptID: "approved-not-dispatched", Epoch: 1, RunnerID: identity.ID}
	_, err = client.ProveAbsent(ctx, request)
	testcheck.ErrorIs(t, err, ErrUnknown, "absence in an open creation epoch became proof")
	testcheck.NoError(t, client.Fence(ctx, 2))
	proof, err := client.ProveAbsent(ctx, request)
	if err != nil || proof.Validate(request) != nil || proof.FenceEpoch != 2 {
		t.Fatalf("sealed original absence: %+v %v", proof, err)
	}
	replayed, err := client.ProveAbsent(ctx, request)
	if err != nil || replayed != proof {
		t.Fatalf("repeated observation changed original evidence: %+v %v", replayed, err)
	}
	wrongOwner := request
	wrongOwner.RunnerID = "another-authority"
	_, err = client.ProveAbsent(ctx, wrongOwner)
	testcheck.ErrorIs(t, err, ErrUnknown, "replacement authority was permitted to prove non-creation")
	late := launchFixture(t, client, request.AttemptID, request.Epoch, t.TempDir())
	_, err = client.Launch(ctx, late)
	testcheck.ErrorIs(t, err, ErrFenced, "an old launch entered after its absence proof")
	current := launchFixture(t, client, "actually-launched", 2, t.TempDir())
	_, err = client.Launch(ctx, current)
	testcheck.NoError(t, err)
	testcheck.NoError(t, client.Fence(ctx, 3))
	_, err = client.ProveAbsent(ctx, AttemptRef{AttemptID: current.AttemptID, Epoch: current.Epoch, RunnerID: identity.ID})
	testcheck.ErrorIs(t, err, ErrUnknown, "a recorded creation became non-creation evidence")
	_, err = client.CloseAttempt(ctx, current.AttemptRef)
	testcheck.NoError(t, err)
}

func TestAnotherRunnerCannotLaunchOrControlOriginalAttempt(t *testing.T) {
	_, original, ctx := serveFixture(t)
	_, other, _ := serveFixture(t)
	for _, c := range []*Client{original, other} {
		testcheck.NoError(t, c.Fence(ctx, 1))
	}
	req := launchFixture(t, original, "original", 1, t.TempDir())
	_, err := other.Launch(ctx, req)
	testcheck.ErrorIs(t, err, ErrFenced, "foreign launch")
	_, err = other.Inspect(ctx, req.AttemptRef)
	testcheck.ErrorIs(t, err, ErrNotFound, "foreign creation")
	_, err = original.Launch(ctx, req)
	testcheck.NoError(t, err)
	replacement, err := other.Identity(ctx)
	testcheck.NoError(t, err)
	foreign := req.AttemptRef
	foreign.RunnerID = replacement.ID
	if _, err = original.Attach(ctx, foreign); !errors.Is(err, ErrFenced) {
		t.Fatalf("foreign attach: %v", err)
	}
	if _, err = original.CloseAttempt(ctx, foreign); !errors.Is(err, ErrFenced) {
		t.Fatalf("foreign close: %v", err)
	}
}
