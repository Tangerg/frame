package browser_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/browser"
)

func TestWaitingPollIsCancellableAndDeliversTheOriginalPlanAndFence(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "poll.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "wait-realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	wait := browser.PollRequest{Wait: true}
	idle, cancel := context.WithTimeout(e.ctx, 80*time.Millisecond)
	defer cancel()
	if _, err := e.bridge.Poll(idle, credentials.Token, wait); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("idle poll returned before cancellation: %v", err)
	}
	type observation struct {
		poll browser.Poll
		err  error
	}
	next := func() <-chan observation {
		received := make(chan observation, 1)
		go func() { poll, err := e.bridge.Poll(e.ctx, credentials.Token, wait); received <- observation{poll, err} }()
		return received
	}
	plans := next()
	activated := beginBrowserActivation(e, "view")
	observed := <-plans
	if observed.err != nil || len(observed.poll.Plans) != 1 {
		t.Fatalf("plan=%+v error=%v", observed.poll, observed.err)
	}
	plan := observed.poll.Plans[0]
	e.admit(plan)
	if _, err := e.bridge.Ready(e.ctx, credentials.Token, e.readyReport(plan)); err != nil {
		t.Fatal(err)
	}
	testcheck.NoError(t, <-activated)
	e.plans = append(e.plans, plan)
	fences := next()
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	observed = <-fences
	if observed.err != nil {
		t.Fatal(observed.err)
	}

	if len(observed.poll.Fences) != 1 || observed.poll.Fences[0] != plan.ScopeRef {
		t.Fatalf("lost original fence: %+v", observed.poll)
	}
}
