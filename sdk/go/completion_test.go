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

func TestCompletionOutlivesAnAbandonedWait(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	failure := errors.New("original failure")
	completion := frame.NewCompletion[int]()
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
		operation := frame.NewRetryable(func() (int, error) {
			runs++
			err := <-outcomes
			return runs, err
		})
		testcheck.Equal(t, operation.Started(), false, "an operation began by itself")
		original := operation.Start()
		joined := make(chan error, 8)
		for range cap(joined) {
			go func() { _, err := operation.Attempt().Wait(t.Context()); joined <- err }()
		}
		synctest.Wait()
		outcomes <- failure
		for range cap(joined) {
			testcheck.ErrorIs(t, <-joined, failure, "joined attempt")
		}
		testcheck.Equal(t, operation.Start(), original, "an observer repeated the failed operation")

		retry := operation.Attempt()
		testcheck.Equal(t, operation.Attempt(), retry, "a second caller began a concurrent attempt")
		testcheck.ErrorIs(t, operation.Failure(), failure, "a running retry hid the failure it has not overcome")
		outcomes <- nil
		result, err := retry.Wait(t.Context())
		testcheck.NoError(t, err)
		testcheck.Equal(t, result, 2, "retried result")
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = frame.AwaitCompletion(ended, operation.Settled())
		testcheck.NoError(t, err)
		testcheck.NoError(t, operation.Failure())
		testcheck.Equal(t, operation.Attempt(), retry, "a settled operation ran again")
		_, err = original.Wait(t.Context())
		testcheck.ErrorIs(t, err, failure, "a later success replaced the original attempt's result")
	})
}

func TestRetryableAttemptThatExitsItsGoroutineCanBeRepeated(t *testing.T) {
	exiting := true
	operation := frame.NewRetryable(func() (string, error) {
		if exiting {
			exiting = false
			runtime.Goexit()
		}
		return "settled", nil
	})
	_, err := operation.Attempt().Wait(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrCallbackExited, "exited attempt")
	result, err := operation.Attempt().Wait(t.Context())
	testcheck.NoError(t, err)
	testcheck.Equal(t, result, "settled", "repeated attempt")
}
