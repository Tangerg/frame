package operation_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestCompletionOutlivesAnAbandonedWait(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	failure := errors.New("original failure")
	completion := operation.NewCompletion[int]()
	_, err := completion.Wait(ended)
	testcheck.ErrorIs(t, err, context.Canceled, "wait before the result")
	testcheck.Equal(t, completion.Completed(), false, "an abandoned wait completed the operation")
	completion.Complete(7, failure)
	for range 32 {
		result, err := completion.Wait(ended)
		testcheck.Equal(t, result, 7, "published result")
		testcheck.ErrorIs(t, err, failure, "cancellation hid the published failure")
	}
}

func TestRetryableSharesOneAttemptUntilACallerAsksAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("first attempt failed")
		outcomes := make(chan error)
		runs := 0
		shared := operation.NewRetryable(func() (int, error) {
			runs++
			err := <-outcomes
			return runs, err
		})
		testcheck.Equal(t, shared.Started(), false, "an operation began by itself")
		original := shared.Start()
		joined := make(chan error, 8)
		for range cap(joined) {
			go func() { _, err := shared.Attempt().Wait(t.Context()); joined <- err }()
		}
		synctest.Wait()
		outcomes <- failure
		for range cap(joined) {
			testcheck.ErrorIs(t, <-joined, failure, "joined attempt")
		}
		testcheck.Equal(t, shared.Start(), original, "an observer repeated the failed operation")

		retry := shared.Attempt()
		testcheck.Equal(t, shared.Attempt(), retry, "a second caller began a concurrent attempt")
		testcheck.ErrorIs(t, shared.Failure(), failure, "a running retry hid the failure it has not overcome")
		outcomes <- nil
		result, err := retry.Wait(t.Context())
		testcheck.NoError(t, err)
		testcheck.Equal(t, result, 2, "retried result")
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = operation.Await(ended, shared.Settled())
		testcheck.NoError(t, err)
		testcheck.NoError(t, shared.Failure())
		testcheck.Equal(t, shared.Attempt(), retry, "a settled operation ran again")
		_, err = original.Wait(t.Context())
		testcheck.ErrorIs(t, err, failure, "a later success replaced the original attempt's result")
	})
}

func TestRetryableAttemptThatForeignCodeInterruptsCanBeRepeated(t *testing.T) {
	for _, test := range []struct {
		name      string
		interrupt func()
		want      error
	}{
		{"exit", runtime.Goexit, frame.ErrCallbackExited},
		{"panic", func() { panic("foreign defect") }, frame.ErrCallbackPanic},
	} {
		t.Run(test.name, func(t *testing.T) {
			interrupted := false
			shared := operation.NewRetryable(func() (string, error) {
				err := frame.InvokeCallback("foreign callback", func() error {
					if !interrupted {
						interrupted = true
						test.interrupt()
					}
					return nil
				})
				return "settled", err
			})
			_, err := shared.Attempt().Wait(t.Context())
			testcheck.ErrorIs(t, err, test.want, "interrupted attempt")
			result, err := shared.Attempt().Wait(t.Context())
			testcheck.NoError(t, err)
			testcheck.Equal(t, result, "settled", "repeated attempt")
		})
	}
}
