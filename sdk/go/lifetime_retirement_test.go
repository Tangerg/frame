package frame_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestLateResourceCancellationJoinsOriginalClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lifetime := frame.NewLifetime(context.Background())
		work, err := lifetime.Enter(t.Context())
		testcheck.NoError(t, err)
		closing := lifetime.BeginClose(frame.ErrClosed)
		cause := errors.New("original late cancellation failed")
		entered, resume := make(chan struct{}), make(chan struct{})
		cleaned := make(chan struct{})
		registered := make(chan error, 1)
		go func() {
			_, err := work.Own(frame.Resource{Name: "late resource",
				Cancel: func(error) { close(entered); <-resume; panic(cause) },
				Close: func(context.Context) (frame.ReleaseState, error) {
					close(cleaned)
					return frame.ResourceReleased, nil
				},
			})
			registered <- err
		}()
		<-entered
		work.Finish()
		synctest.Wait()
		select {
		case <-cleaned:
			t.Error("cleanup overtook the original cancellation callback")
		default:
		}
		if proof, err := closing.ReleaseProof(); !errors.Is(err, frame.ErrUnconfirmedRelease) {
			t.Errorf("release appeared while cancellation was still running: %+v %v", proof, err)
		}
		close(resume)
		testcheck.NoError(t, <-registered)
		final, err := closing.WaitReleased(t.Context())
		if !final.Released || !errors.Is(err, frame.ErrCloseFailed) || len(final.Failures) != 1 || final.Failures[0].Resource != "late resource" {
			t.Fatalf("the original release lost the cancellation failure: %+v %v", final, err)
		}
	})
}

func TestCancellationCallbackExitDoesNotAbandonOtherResources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := frame.NewLifetime(context.Background())
		exited, canceled := make(chan struct{}), make(chan struct{})
		closeResource := func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, nil }
		_, err := owner.Own(frame.Resource{Name: "abandoned cancellation",
			Cancel: func(error) { defer close(exited); runtime.Goexit() },
			Close:  closeResource,
		})
		testcheck.NoError(t, err)
		_, err = owner.Own(frame.Resource{Name: "following cancellation",
			Cancel: func(error) { close(canceled) }, Close: closeResource,
		})
		testcheck.NoError(t, err)
		operation := owner.BeginClose(frame.ErrClosed)
		<-exited
		synctest.Wait()
		observer, stop := context.WithCancel(t.Context())
		stop()
		final, err := operation.WaitReleased(observer)
		if !final.Released || !errors.Is(err, frame.ErrCloseFailed) || len(final.Failures) != 1 {
			t.Errorf("cancellation exit abandoned its retirement: %+v %v", final, err)
		}
		select {
		case <-canceled:
		default:
			t.Error("following owned cancellation was lost")
		}
	})
}

func TestCleanupCallbackExitLeavesReleaseUnconfirmedUntilProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		owner := frame.NewLifetime(context.Background())
		exited := make(chan struct{})
		resource, err := owner.Own(frame.Resource{Name: "unconfirmed cleanup", Close: func(context.Context) (frame.ReleaseState, error) {
			defer close(exited)
			runtime.Goexit()
			return frame.ResourceReleased, nil
		}})
		testcheck.NoError(t, err)
		operation := owner.BeginClose(frame.ErrClosed)
		<-exited
		synctest.Wait()
		observer, stop := context.WithCancel(t.Context())
		stop()
		first, err := operation.Wait(observer)
		if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || len(first.Failures) != 1 {
			t.Errorf("cleanup exit did not settle an unconfirmed attempt: %+v %v", first, err)
		}
		testcheck.NoError(t, resource.ConfirmReleased(nil))
		synctest.Wait()
		final, err := operation.WaitReleased(observer)
		if !final.Released || !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("the original proof could not complete retirement: %+v %v", final, err)
		}
	})
}
