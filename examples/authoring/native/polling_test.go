package native

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestAuthoredPollingJoinsItsOriginalCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = time.Minute
		var calls atomic.Int32
		entered := make(chan context.Context)
		release := make(chan struct{})
		defer close(release)
		failure := errors.New("polling source failed")
		reported := make(chan error, 1)
		poll := func(ctx context.Context) error {
			calls.Add(1)
			select {
			case entered <- ctx:
			case <-ctx.Done():
				return frame.ContextError(ctx)
			}
			// A callback may need to finish real work after observing cancellation.
			<-release
			if calls.Load() == 2 {
				return failure
			}
			return nil
		}
		unit := framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "poll", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				lifetime := setup.Lifetime()
				return nil, setup.OnActivate(func(context.Context) error {
					return lifetime.Go(lifetime.Context(), func(ctx context.Context) {
						timer := time.NewTimer(interval)
						defer timer.Stop()
						for {
							select {
							case <-ctx.Done():
								return
							case <-timer.C:
							}
							if frame.ContextError(ctx) != nil {
								return
							}
							if err := poll(ctx); err != nil {
								reported <- err
								return
							}
							// Reset after completion gives a fixed delay without overlap.
							timer.Reset(interval)
						}
					})
				})
			},
		}
		plugin, err := framehost.Define(framehost.Definition{
			Revision: value.Hash([]byte("authored-polling")),
			Units:    []framehost.Unit{unit},
		})
		if err != nil {
			t.Fatal(err)
		}
		host, err := framehost.New(t.Context(), framehost.Config{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := host.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		installed, err := host.Install(t.Context(), framehost.InstallationConfig{
			ID: "poller", Plugin: plugin, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		scope, err := host.Admission().OpenScope(t.Context(), "polling")
		if err != nil {
			t.Fatal(err)
		}
		running, err := host.StartUnit(t.Context(), scope, installed.Unit("poll"))
		if err != nil {
			t.Fatal(err)
		}
		callbackContext := <-entered
		if err := frame.ContextError(callbackContext); err != nil {
			t.Fatalf("polling retained the finished preparation context: %v", err)
		}
		time.Sleep(3 * interval)
		if calls.Load() != 1 {
			t.Fatal("polling overlapped its unfinished callback")
		}
		release <- struct{}{}
		synctest.Wait()
		time.Sleep(interval - time.Nanosecond)
		if calls.Load() != 1 {
			t.Fatal("polling delay began before the previous callback finished")
		}
		time.Sleep(time.Nanosecond)
		callbackContext = <-entered

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := running.Stop(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("unfinished callback did not retain retirement: %v", err)
		}
		synctest.Wait()
		if frame.ContextError(callbackContext) == nil {
			t.Fatal("original callback did not observe lifetime cancellation")
		}
		copied := running
		stopped := make(chan error, 1)
		go func() { stopped <- copied.Stop(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-stopped:
			t.Fatalf("retirement completed before the callback exited: %v", err)
		default:
		}
		release <- struct{}{}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		if err := <-reported; !errors.Is(err, failure) {
			t.Fatalf("polling lost the original business failure: %v", err)
		}
		if err := running.Stop(t.Context()); err != nil {
			t.Fatalf("original handle did not join the same retirement: %v", err)
		}
		time.Sleep(2 * interval)
		if calls.Load() != 2 {
			t.Fatal("released polling started another callback")
		}
	})
}
