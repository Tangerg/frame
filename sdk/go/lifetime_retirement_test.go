package frame_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"testing/synctest"
	"weak"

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

// interruption is one way a resource callback can end without returning. A
// panic keeps its value as the failure cause; Goexit leaves only the category.
type interruption struct {
	name       string
	interrupt  func(cause error)
	keepsCause bool
}

var interruptions = []interruption{
	{name: "panic", interrupt: func(cause error) { panic(cause) }, keepsCause: true},
	{name: "goexit", interrupt: func(error) { runtime.Goexit() }},
}

func TestCancellationCallbackExitDoesNotAbandonOtherResources(t *testing.T) {
	for _, test := range interruptions {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner := frame.NewLifetime(context.Background())
				causes := owner.ObserveCloseCauses()
				cause := errors.New("original cancellation failure")
				exited, canceled := make(chan struct{}), make(chan struct{})
				closeResource := func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, nil }
				_, err := owner.Own(frame.Resource{Name: "abandoned cancellation",
					Cancel: func(error) { defer close(exited); test.interrupt(cause) },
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
				if !final.Released || !errors.Is(err, frame.ErrCloseFailed) || len(final.Failures) != 1 || errors.Is(causes.Err(), cause) != test.keepsCause {
					t.Errorf("cancellation exit abandoned its retirement or cause: %+v %v", final, causes.Err())
				}
				select {
				case <-canceled:
				default:
					t.Error("following owned cancellation was lost")
				}
			})
		})
	}
}

func TestCleanupCallbackExitLeavesReleaseUnconfirmedUntilProof(t *testing.T) {
	for _, test := range interruptions {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner := frame.NewLifetime(context.Background())
				causes := owner.ObserveCloseCauses()
				testcheck.Equal(t, owner.ObserveCloseCauses(), causes, "lifetime created a competing cause observation")
				cause, proof := errors.New("original cleanup failure"), errors.New("late proof diagnostic")
				exited := make(chan struct{})
				resource, err := owner.Own(frame.Resource{Name: "unconfirmed cleanup", Close: func(context.Context) (frame.ReleaseState, error) {
					defer close(exited)
					test.interrupt(cause)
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
				testcheck.NoError(t, resource.ConfirmReleased(proof))
				synctest.Wait()
				final, err := operation.WaitReleased(observer)
				if !final.Released || final.ID != first.ID || !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("the original proof could not complete retirement: %+v %v", final, err)
				}
				if !errors.Is(causes.Err(), proof) || errors.Is(causes.Err(), cause) != test.keepsCause {
					t.Errorf("late proof replaced the original cause observation: %v", causes.Err())
				}
			})
		})
	}
}

type retainedCause struct{ payload *[1 << 20]byte }

func (*retainedCause) Error() string { return "original cleanup failure" }

func TestTerminalCloseKeepsOnlyBoundedEvidence(t *testing.T) {
	closing, cause, value := func() (frame.Close, weak.Pointer[[1 << 20]byte], weak.Pointer[[1 << 20]byte]) {
		type key struct{}
		value := new([1 << 20]byte)
		owner := frame.NewLifetime(context.WithValue(context.Background(), key{}, value))
		original := &retainedCause{payload: new([1 << 20]byte)}
		owner.ObserveCloseCauses()
		_, err := owner.Own(frame.Resource{Name: "resource", Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, original
		}})
		testcheck.NoError(t, err)
		outcome, err := owner.Close(testContext(t))
		if typed, ok := errors.AsType[*retainedCause](err); !outcome.Released || !ok || typed != original || !errors.Is(err, frame.ErrCloseFailed) {
			t.Fatalf("local close lost its cause: %+v, %v", outcome, err)
		}
		return owner.BeginClose(frame.ErrClosed), weak.Make(original.payload), weak.Make(value)
	}()
	testcheck.Collected(t, cause, "a discarded close cause")
	testcheck.Collected(t, value, "the closed lifetime's context")
	observed, err := closing.WaitReleased(testContext(t))
	if !observed.Released || !errors.Is(err, frame.ErrCloseFailed) || len(observed.Failures) != 1 || observed.Failures[0].Detail != "original cleanup failure" {
		t.Fatalf("terminal observation lost its bounded evidence: %+v, %v", observed, err)
	}
	runtime.KeepAlive(closing)
}
