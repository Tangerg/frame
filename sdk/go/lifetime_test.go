package frame_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

type lifetimeDiagnostic struct{ owner frame.Lifetime }

func (e lifetimeDiagnostic) Error() string {
	_ = e.owner.Context()
	return strings.Repeat("界", 1000)
}

func TestCleanupDiagnosticsCanObserveTheirOwnerAndRemainValidJSON(t *testing.T) {
	for _, test := range []struct {
		name  string
		proof bool
	}{{"close", false}, {"late proof", true}} {
		t.Run(test.name, func(t *testing.T) {
			ctx := testContext(t)
			owner := frame.NewLifetime(context.Background())
			resource, err := owner.Own(frame.Resource{Name: "original", Close: func(context.Context) (frame.ReleaseState, error) {
				if test.proof {
					return frame.ResourceUnconfirmed, nil
				}
				return frame.ResourceReleased, lifetimeDiagnostic{owner}
			}})
			testcheck.NoError(t, err)
			completed := make(chan frame.CloseOutcome, 1)
			go func() {
				closing := owner.BeginClose(frame.ErrClosed)
				if test.proof {
					_, _ = closing.Wait(ctx)
					_ = resource.ConfirmReleased(lifetimeDiagnostic{owner})
				}
				outcome, _ := closing.WaitReleased(ctx)
				completed <- outcome
			}()
			select {
			case outcome := <-completed:
				if !outcome.Released || len(outcome.Failures) != 1 || !utf8.ValidString(outcome.Failures[0].Detail) || len(outcome.Failures[0].Detail) >= len(lifetimeDiagnostic{owner}.Error()) {
					t.Fatalf("cleanup diagnostic lost its bounded JSON representation: %+v", outcome)
				}
			case <-ctx.Done():
				t.Fatal("error formatting blocked its own lifetime")
			}
		})
	}
}

func TestUnconfirmedConsumerPinsProviderAndLateProofResumesOriginalClose(t *testing.T) {
	ctx := testContext(t)
	lifetime := frame.NewLifetime(context.Background())
	var providerClosed, consumerClosed, independentClosed atomic.Int64
	provider, err := lifetime.Own(frame.Resource{Name: "provider", Close: func(context.Context) (frame.ReleaseState, error) {
		providerClosed.Add(1)
		return frame.ResourceReleased, nil
	}})
	testcheck.NoError(t, err)
	consumer, err := lifetime.Own(frame.Resource{Name: "consumer", Close: func(context.Context) (frame.ReleaseState, error) {
		consumerClosed.Add(1)
		return frame.ResourceUnconfirmed, errors.New("connection lost")
	}}, provider)
	testcheck.NoError(t, err)
	_, err = lifetime.Own(frame.Resource{Name: "independent", Close: func(context.Context) (frame.ReleaseState, error) {
		independentClosed.Add(1)
		return frame.ResourceReleased, nil
	}})
	testcheck.NoError(t, err)
	closing := lifetime.BeginClose(frame.ErrClosed)
	first, err := closing.Wait(ctx)
	if !errors.Is(err, frame.ErrUnconfirmedRelease) || first.Released {
		t.Fatalf("unknown release became final: %+v %v", first, err)
	}
	if providerClosed.Load() != 0 || consumerClosed.Load() != 1 || independentClosed.Load() != 1 {
		t.Fatalf("incorrect close order: %d %d %d", providerClosed.Load(), consumerClosed.Load(), independentClosed.Load())
	}
	testcheck.NoError(t, consumer.ConfirmReleased(nil))
	final, err := closing.WaitReleased(ctx)
	if !final.Released || final.ID != first.ID || providerClosed.Load() != 1 || consumerClosed.Load() != 1 {
		t.Fatalf("late proof restarted or skipped original close: %+v %v", final, err)
	}
}

func TestCanceledWaiterDoesNotCancelOwnerAndLateAcquisitionIsCanceled(t *testing.T) {
	ctx := testContext(t)
	lifetime := frame.NewLifetime(context.Background())
	work, err := lifetime.Enter(ctx)
	testcheck.NoError(t, err)
	closing := lifetime.BeginClose(errors.New("owner shutdown"))
	waitCtx, cancel := context.WithCancelCause(ctx)
	cause := errors.New("caller stopped waiting")
	cancel(cause)
	if outcome, err := closing.Wait(waitCtx); outcome.Released || !errors.Is(err, context.Canceled) {
		t.Fatalf("wait result: %+v %v", outcome, err)
	}
	var canceled, closed atomic.Int64
	_, err = work.Own(frame.Resource{Name: "late", Cancel: func(error) { canceled.Add(1) }, Close: func(context.Context) (frame.ReleaseState, error) { closed.Add(1); return frame.ResourceReleased, nil }})
	testcheck.NoError(t, err)
	testcheck.Equal(t, canceled.Load(), 1, "late resource missed cancellation")
	for _, wait := range []func(context.Context) (frame.CloseOutcome, error){closing.Wait, closing.WaitReleased} {
		outcome, err := wait(waitCtx)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || outcome.ActiveWork != 1 ||
			outcome.Released || len(outcome.Pending) != 1 || outcome.Pending[0] != "late" {
			t.Fatalf("cancelled wait lost current evidence: %+v, %v", outcome, err)
		}
		outcome.Pending[0] = "edited"
	}
	work.Finish()
	final, err := closing.WaitReleased(ctx)
	if err != nil || !final.Released || closed.Load() != 1 {
		t.Fatalf("owner failed to finish: %+v %v", final, err)
	}
	_, err = lifetime.Enter(ctx)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "work admitted after seal")
}

func TestCloseFailureHistoryIsBoundedAndErrorsDoNotNegateReleasedEvidence(t *testing.T) {
	lifetime := frame.NewLifetime(context.Background())
	for range 80 {
		if _, err := lifetime.Own(frame.Resource{Name: "released with diagnostic", Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, errors.New("diagnostic")
		}}); err != nil {
			t.Fatal(err)
		}
	}
	final, err := lifetime.Close(testContext(t))
	if !final.Released || err == nil || len(final.Failures) != 32 || final.OmittedFailures != 48 {
		t.Fatalf("incorrect bounded conclusion: %+v %v", final, err)
	}
}

func TestResourceNamesRemainBoundedInCloseEvidence(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "cleanup diagnostic"
		if late {
			name = "late resource cancellation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			lifetime := frame.NewLifetime(context.Background())
			label := "\xff" + strings.Repeat("界", 1024)
			diagnostic := errors.New("resource diagnostic")
			resource := frame.Resource{Name: label, Close: func(context.Context) (frame.ReleaseState, error) {
				if late {
					return frame.ResourceUnconfirmed, nil
				}
				return frame.ResourceReleased, diagnostic
			}}
			var handle frame.ResourceHandle
			var closing frame.Close
			var err error
			if late {
				work, err := lifetime.Enter(ctx)
				testcheck.NoError(t, err)
				closing = lifetime.BeginClose(frame.ErrClosed)
				resource.Cancel = func(error) { panic(diagnostic) }
				handle, err = work.Own(resource)
				work.Finish()
				testcheck.NoError(t, err)
			} else {
				handle, err = lifetime.Own(resource)
				testcheck.NoError(t, err)
				closing = lifetime.BeginClose(frame.ErrClosed)
			}
			first, err := closing.Wait(ctx)
			if len(first.Failures) != 1 || !errors.Is(err, frame.ErrCloseFailed) {
				t.Fatalf("missing diagnostic: %+v, %v", first, err)
			}
			bounded := first.Failures[0].Resource
			if !utf8.ValidString(bounded) || len(bounded) > 2048 || len(bounded) >= len(label) {
				t.Fatalf("unbounded resource name: bytes=%d, valid=%v", len(bounded), utf8.ValidString(bounded))
			}
			if late {
				if first.Released || len(first.Pending) != 1 || first.Pending[0] != bounded {
					t.Fatalf("pending resource lost its bounded label: %+v", first)
				}
				testcheck.NoError(t, handle.ConfirmReleased(diagnostic))
			}
			final, err := closing.WaitReleased(ctx)
			if !final.Released || !errors.Is(err, frame.ErrCloseFailed) {
				t.Fatalf("release failed: %+v, %v", final, err)
			}
			for _, failure := range final.Failures {
				if failure.Resource != bounded {
					t.Fatalf("late proof restored an unbounded label: bytes=%d", len(failure.Resource))
				}
			}
		})
	}
}

func TestReleaseProofRequiresTheOriginalCloseToRelease(t *testing.T) {
	ctx := testContext(t)
	lifetime := frame.NewLifetime(context.Background())
	resource, err := lifetime.Own(frame.Resource{Name: "original resource", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.NoError(t, err)
	closing := lifetime.BeginClose(frame.ErrClosed)
	first, err := closing.Wait(ctx)
	if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatalf("unconfirmed close: %+v, %v", first, err)
	}
	if proof, err := closing.ReleaseProof(); proof.CloseID != 0 || !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatalf("unconfirmed close issued release proof: %+v, %v", proof, err)
	}
	wait, cancel := context.WithCancel(ctx)
	cancel()
	if pending, err := closing.WaitReleased(wait); pending.ID != first.ID || pending.Released || !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting for the original proof: %+v, %v", pending, err)
	}
	testcheck.NoError(t, resource.ConfirmReleased(errors.New("release diagnostic")))
	final, err := closing.WaitReleased(ctx)
	if !final.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("late release: %+v, %v", final, err)
	}
	proof, err := closing.ReleaseProof()
	if err != nil || proof.CloseID != first.ID || final.ID != first.ID {
		t.Fatalf("diagnostic changed the original release proof: %+v, %v", proof, err)
	}
}

func TestLifetimeCloseKeepsOriginalCancellation(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	for _, parentCancels := range []bool{false, true} {
		name := "local"
		if parentCancels {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			parent, cancelParent := context.WithCancelCause(context.Background())
			defer cancelParent(frame.ErrClosed)
			owner := frame.NewLifetime(parent)
			work, err := owner.Enter(t.Context())
			testcheck.NoError(t, err)
			defer func() {
				work.Finish()
				if outcome, err := owner.Close(context.Background()); !outcome.Released || err != nil {
					t.Errorf("original close: %+v, %v", outcome, err)
				}
			}()
			originalContext := owner.Context()
			resourceNames := []string{"original resource", "late resource"}
			type cancellation struct {
				resource string
				cause    error
			}
			notifications := make(chan cancellation, len(resourceNames))
			var cleanups atomic.Int32
			resource := func(name string) frame.Resource {
				return frame.Resource{
					Name:   name,
					Cancel: func(cause error) { notifications <- cancellation{name, cause} },
					Close: func(context.Context) (frame.ReleaseState, error) {
						cleanups.Add(1)
						return frame.ResourceReleased, nil
					},
				}
			}
			_, err = owner.Own(resource(resourceNames[0]))
			testcheck.NoError(t, err)
			cause := errors.New("original cancellation")
			if parentCancels {
				cancelParent(cause)
			} else {
				owner.Cancel(cause)
			}
			exit := owner.BeginClose(frame.ErrClosed)
			if !errors.Is(context.Cause(originalContext), cause) {
				t.Errorf("close replaced the original context cause: %v", context.Cause(originalContext))
			}
			if !errors.Is(context.Cause(work.Context()), cause) {
				t.Errorf("work received another cancellation cause: %v", context.Cause(work.Context()))
			}
			_, err = work.Own(resource(resourceNames[1]))
			testcheck.NoError(t, err)
			work.Finish()
			if outcome, err := exit.WaitReleased(t.Context()); !outcome.Released || err != nil || cleanups.Load() != int32(len(resourceNames)) {
				t.Fatalf("original close lost actual cleanup: %+v, cleanups=%d error=%v", outcome, cleanups.Load(), err)
			}
			for range resourceNames {
				select {
				case notification := <-notifications:
					if !errors.Is(notification.cause, cause) {
						t.Errorf("%s received another cancellation cause: %v", notification.resource, notification.cause)
					}
				default:
					t.Fatal("original cancellation notification was lost")
				}
			}
		})
	}
}

func TestLifetimeDeadlineKeepsParentCategoryAndCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("original parent deadline")
		parent, cancel := context.WithTimeoutCause(context.Background(), time.Second, cause)
		defer cancel()
		owner := frame.NewLifetime(parent)
		work, err := owner.Enter(context.Background())
		testcheck.NoError(t, err)
		defer func() {
			work.Finish()
			if outcome, err := owner.Close(context.Background()); !outcome.Released || err != nil {
				t.Errorf("original close: %+v, %v", outcome, err)
			}
		}()
		original := owner.Context()
		time.Sleep(time.Second)
		synctest.Wait()
		failure := frame.ContextError(original)
		if !errors.Is(failure, context.DeadlineExceeded) || !errors.Is(failure, cause) {
			t.Fatalf("parent deadline changed its original category or cause: %v", failure)
		}
		exit := owner.BeginClose(frame.ErrClosed)
		if !errors.Is(context.Cause(work.Context()), cause) {
			t.Fatalf("work lost the original deadline cause: %v", context.Cause(work.Context()))
		}
		work.Finish()
		if outcome, err := exit.WaitReleased(t.Context()); !outcome.Released || err != nil {
			t.Fatalf("original deadline exit: %+v, %v", outcome, err)
		}
	})
}

func TestCompletedReleaseWinsOverWaitCancellation(t *testing.T) {
	owner := frame.NewLifetime(context.Background())
	exit := owner.BeginClose(frame.ErrClosed)
	_, err := exit.WaitReleased(t.Context())
	testcheck.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, wait := range []func(context.Context) (frame.CloseOutcome, error){exit.Wait, exit.WaitReleased} {
		if outcome, err := wait(ctx); err != nil || !outcome.Released {
			t.Fatalf("wait cancellation replaced original release evidence: %+v, %v", outcome, err)
		}
	}
}

func TestLifetimeCopiesShareTheOriginalResourceAndCloseOwner(t *testing.T) {
	original := frame.NewLifetime(context.Background())
	copied := original
	closed := 0
	_, err := copied.Cleanup("copied resource", func() error { closed++; return nil })
	testcheck.NoError(t, err)
	first := original.BeginClose(frame.ErrClosed)
	if outcome, err := first.WaitReleased(t.Context()); err != nil || !outcome.Released || closed != 1 {
		t.Fatalf("copied resource escaped original owner: %#v %v, closed=%d", outcome, err, closed)
	}
	testcheck.Equal(t, copied.BeginClose(frame.ErrClosed).Outcome().ID, first.Outcome().ID, "copy originated another close operation")
	copied = frame.Lifetime{}
	_, err = copied.Enter(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued lifetime accepted work")
	if !original.Valid() || original.BeginClose(frame.ErrClosed).Outcome().ID != first.Outcome().ID {
		t.Fatal("handle replacement changed the original owner")
	}
}

func TestLateProofRetainsDependenciesUntilRunningCleanupJoins(t *testing.T) {
	ctx := testContext(t)
	owner := frame.NewLifetime(context.Background())
	providerClosed := make(chan struct{})
	var cleanupJoined atomic.Bool
	provider, err := owner.Own(frame.Resource{Name: "provider", Close: func(context.Context) (frame.ReleaseState, error) {
		if !cleanupJoined.Load() {
			t.Error("provider released before its consumer cleanup returned")
		}
		close(providerClosed)
		return frame.ResourceReleased, nil
	}})
	testcheck.NoError(t, err)
	entered, finish := make(chan struct{}), make(chan struct{})
	consumer, err := owner.Own(frame.Resource{Name: "consumer", Close: func(context.Context) (frame.ReleaseState, error) {
		close(entered)
		<-finish
		cleanupJoined.Store(true)
		return frame.ResourceUnconfirmed, nil
	}}, provider, provider)
	testcheck.NoError(t, err)
	closing := owner.BeginClose(frame.ErrClosed)
	select {
	case <-entered:
	case <-ctx.Done():
		close(finish)
		t.Fatal("consumer cleanup did not begin")
	}
	testcheck.NoError(t, consumer.ConfirmReleased(nil))
	select {
	case <-providerClosed:
		t.Error("late proof released a provider still used by running cleanup")
	default:
	}
	close(finish)
	if outcome, err := closing.WaitReleased(ctx); err != nil || !outcome.Released {
		t.Fatalf("cleanup did not join its original close: %+v, %v", outcome, err)
	}
	select {
	case <-providerClosed:
	default:
		t.Fatal("duplicate dependency retained a released consumer")
	}
}

func TestRetirementReleasesSharedProvidersExactlyOnce(t *testing.T) {
	ctx := testContext(t)
	owner := frame.NewLifetime(context.Background())
	var closed atomic.Int64
	provider, err := owner.Own(frame.Resource{Name: "shared", Close: func(context.Context) (frame.ReleaseState, error) {
		closed.Add(1)
		return frame.ResourceReleased, nil
	}})
	testcheck.NoError(t, err)
	var retained frame.ResourceHandle
	for index := range 128 {
		consumer, err := owner.Own(frame.Resource{Name: fmt.Sprintf("consumer-%d", index), Close: func(context.Context) (frame.ReleaseState, error) {
			if index == 0 {
				return frame.ResourceUnconfirmed, nil
			}
			return frame.ResourceReleased, nil
		}}, provider)
		testcheck.NoError(t, err)
		if index == 0 {
			retained = consumer
		}
	}
	closing := owner.BeginClose(frame.ErrClosed)
	if outcome, _ := closing.Wait(ctx); outcome.Released || closed.Load() != 0 {
		t.Fatalf("unconfirmed consumer lost its provider: %+v", outcome)
	}
	testcheck.NoError(t, retained.ConfirmReleased(nil))
	if outcome, err := closing.WaitReleased(ctx); err != nil || !outcome.Released || closed.Load() != 1 {
		t.Fatalf("provider was skipped or released twice: %+v, %v, closes=%d", outcome, err, closed.Load())
	}
}

func TestCloseWaitJoinsCleanupUnlockedByLateProof(t *testing.T) {
	for _, independentPending := range []bool{false, true} {
		name := "all resources released"
		if independentPending {
			name = "independent proof still pending"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner := frame.NewLifetime(t.Context())
				var providerCloses, consumerCloses atomic.Int64
				entered, finish := make(chan struct{}), make(chan struct{})
				provider, err := owner.Own(frame.Resource{Name: "provider", Close: func(context.Context) (frame.ReleaseState, error) {
					providerCloses.Add(1)
					close(entered)
					<-finish
					return frame.ResourceReleased, nil
				}})
				testcheck.NoError(t, err)
				consumer, err := owner.Own(frame.Resource{Name: "consumer", Close: func(context.Context) (frame.ReleaseState, error) {
					consumerCloses.Add(1)
					return frame.ResourceUnconfirmed, nil
				}}, provider)
				testcheck.NoError(t, err)
				var independent frame.ResourceHandle
				if independentPending {
					independent, err = owner.Own(frame.Resource{Name: "independent", Close: func(context.Context) (frame.ReleaseState, error) {
						return frame.ResourceUnconfirmed, nil
					}})
					testcheck.NoError(t, err)
				}
				closing := owner.BeginClose(frame.ErrClosed)
				first, err := closing.Wait(t.Context())
				if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || providerCloses.Load() != 0 {
					t.Fatalf("stationary proof did not settle as pending: %+v, %v", first, err)
				}
				_, err = closing.Wait(t.Context())
				testcheck.ErrorIs(t, err, frame.ErrUnconfirmedRelease, "observing pending proof changed its conclusion")
				testcheck.NoError(t, consumer.ConfirmReleased(nil))
				type result struct {
					outcome frame.CloseOutcome
					err     error
				}
				closed := make(chan result, 1)
				go func() {
					outcome, err := closing.Wait(t.Context())
					closed <- result{outcome: outcome, err: err}
				}()
				<-entered
				synctest.Wait()
				select {
				case result := <-closed:
					t.Errorf("wait returned before the original provider finished: %+v, %v", result.outcome, result.err)
					closed <- result
				default:
				}
				wait, cancel := context.WithCancel(t.Context())
				cancel()
				if outcome, err := closing.Wait(wait); outcome.Released || !errors.Is(err, context.Canceled) {
					t.Errorf("cancelled wait invented release: %+v, %v", outcome, err)
				}
				close(finish)
				final := <-closed
				if final.outcome.ID != first.ID || final.outcome.Released == independentPending {
					t.Errorf("late proof changed close identity or pending evidence: %+v, %v", final.outcome, final.err)
				}
				if independentPending {
					if !errors.Is(final.err, frame.ErrUnconfirmedRelease) {
						t.Errorf("stationary independent proof did not return promptly: %v", final.err)
					}
					testcheck.NoError(t, independent.ConfirmReleased(nil))
				} else if final.err != nil {
					t.Error(final.err)
				}
				if outcome, err := closing.WaitReleased(t.Context()); err != nil || !outcome.Released || providerCloses.Load() != 1 || consumerCloses.Load() != 1 {
					t.Fatalf("late proof repeated or abandoned original cleanup: %+v, %v, providers=%d, consumers=%d", outcome, err, providerCloses.Load(), consumerCloses.Load())
				}
			})
		})
	}
}

func BenchmarkLifetimeDependencyChain(b *testing.B) {
	for _, size := range []int{256, 1024, 4096} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			for b.Loop() {
				owner, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxResources: size})
				testcheck.NoError(b, err)
				var dependencies []frame.ResourceHandle
				for range size {
					handle, err := owner.Own(frame.Resource{Name: "chain", Close: func(context.Context) (frame.ReleaseState, error) {
						return frame.ResourceReleased, nil
					}}, dependencies...)
					testcheck.NoError(b, err)
					dependencies = []frame.ResourceHandle{handle}
				}
				if outcome, err := owner.Close(context.Background()); err != nil || !outcome.Released {
					b.Fatalf("close: %+v, %v", outcome, err)
				}
			}
		})
	}
}

func TestCloseCopiesObserveOriginalLateCleanup(t *testing.T) {
	ctx := testContext(t)
	owner := frame.NewLifetime(context.Background())
	entered, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	provider, err := owner.Own(frame.Resource{Name: "provider", Close: func(context.Context) (frame.ReleaseState, error) {
		close(entered)
		<-resume
		return frame.ResourceReleased, nil
	}})
	testcheck.NoError(t, err)
	consumer, err := owner.Own(frame.Resource{Name: "consumer", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceUnconfirmed, nil
	}}, provider)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		release.Do(func() { close(resume) })
		_ = consumer.ConfirmReleased(nil)
		_, err := owner.Close(testContext(t))
		testcheck.Check(t, err)
	})
	operation := owner.BeginClose(frame.ErrClosed)
	if _, err := operation.Wait(ctx); !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatal(err)
	}
	copied := operation
	testcheck.NoError(t, consumer.ConfirmReleased(nil))
	testcheck.Await(t, ctx, entered, "entered")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = copied.Wait(cancelled)
	testcheck.ErrorIs(t, err, context.Canceled, "copy ignored the original running cleanup")
	release.Do(func() { close(resume) })
	if outcome, err := copied.WaitReleased(ctx); err != nil || !outcome.Released {
		t.Fatalf("copy lost original release: %+v, %v", outcome, err)
	}
}

func TestReplacingCloseHandleCannotResetOriginalRetirement(t *testing.T) {
	ctx := testContext(t)
	owner := frame.NewLifetime(context.Background())
	resource, err := owner.Own(frame.Resource{Name: "late proof", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_ = resource.ConfirmReleased(nil)
		_, err := owner.Close(testContext(t))
		testcheck.Check(t, err)
	})
	operation := owner.BeginClose(frame.ErrClosed)
	if _, err := operation.Wait(ctx); !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatal(err)
	}
	original := operation
	operation = frame.Close{}
	_, err = operation.ReleaseProof()
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued handle produced release evidence")
	_, proofErr := owner.BeginClose(frame.ErrClosed).ReleaseProof()
	testcheck.ErrorIs(t, proofErr, frame.ErrUnconfirmedRelease, "caller replacement rewrote the original retirement")
	testcheck.Equal(t, original.Outcome().ID, owner.BeginClose(frame.ErrClosed).Outcome().ID, "caller replacement changed the original close identity")
}

func TestUnissuedCloseHandleCannotObserveOrProveRelease(t *testing.T) {
	var operation frame.Close
	if outcome := operation.Outcome(); outcome.ID != 0 || outcome.Released {
		t.Errorf("unissued handle reported release: %+v", outcome)
	}
	_, err := operation.Wait(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued handle observed settlement")
	_, err = operation.WaitReleased(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued handle observed release")
}

func TestWorkCopiesShareTheOriginalInterval(t *testing.T) {
	lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxWork: 1})
	testcheck.NoError(t, err)
	work, err := lifetime.Enter(t.Context())
	testcheck.NoError(t, err)
	defer work.Finish()
	duplicate := work
	duplicate.Finish()
	next, err := lifetime.Enter(t.Context())
	testcheck.ErrorIs(t, err, nil, "finishing the copied handle did not release the original interval")
	next.Finish()
	_, err = work.Cleanup("late", func() error { return nil })
	testcheck.ErrorIs(t, err, frame.ErrClosed, "original handle accepted a resource after its interval finished")
}

func TestFinishedIntervalsCannotReleaseSuccessorWork(t *testing.T) {
	for _, acquisition := range []struct {
		name    string
		acquire func(frame.Lifetime) (frame.Work, error)
	}{
		{"work", func(lifetime frame.Lifetime) (frame.Work, error) { return lifetime.Enter(t.Context()) }},
		{"hold", frame.Lifetime.Hold},
	} {
		t.Run(acquisition.name, func(t *testing.T) {
			ctx := testContext(t)
			lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxWork: 1})
			testcheck.NoError(t, err)
			original, err := acquisition.acquire(lifetime)
			testcheck.NoError(t, err)
			copied := original
			copied.Finish()
			successor, err := acquisition.acquire(lifetime)
			testcheck.NoError(t, err)
			defer successor.Finish()
			original.Finish()
			if extra, err := lifetime.Enter(t.Context()); !errors.Is(err, frame.ErrCapacity) || extra.Valid() {
				extra.Finish()
				t.Fatalf("finished interval released its successor's capacity: %v", err)
			}
			_, err = original.Cleanup("late resource", func() error { return nil })
			testcheck.ErrorIs(t, err, frame.ErrClosed, "finished interval accepted a resource")
			successor.Finish()
			original.Finish()
			testcheck.NoError(t, lifetime.AwaitUnheld(ctx))
			if outcome, err := lifetime.Close(ctx); !outcome.Released || err != nil {
				t.Fatalf("original interval prevented close: %+v, %v", outcome, err)
			}
		})
	}
}

type holdWaitContext struct {
	context.Context
	beforeWait func()
}

func (ctx holdWaitContext) Done() <-chan struct{} {
	ctx.beforeWait()
	return ctx.Context.Done()
}

func TestReleasedLastHoldSurvivesObserverCancellation(t *testing.T) {
	stillHeld := frame.NewLifetime(t.Context())
	hold, err := stillHeld.Hold()
	testcheck.NoError(t, err)
	defer hold.Finish()
	cancelled, abandon := context.WithCancel(t.Context())
	abandon()
	testcheck.ErrorIs(t, stillHeld.AwaitUnheld(cancelled), context.Canceled, "unfinished hold looked released")

	for range 32 {
		lifetime := frame.NewLifetime(t.Context())
		hold, err := lifetime.Hold()
		testcheck.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		observed := holdWaitContext{ctx, sync.OnceFunc(func() { hold.Finish(); cancel() })}
		testcheck.NoError(t, lifetime.AwaitUnheld(observed))
	}
}

func TestFinishedWorkCannotBeReopenedThroughACopy(t *testing.T) {
	lifetime := frame.NewLifetime(t.Context())
	work, err := lifetime.Enter(t.Context())
	testcheck.NoError(t, err)
	duplicate := work
	work.Finish()
	_, err = duplicate.Cleanup("late", func() error { return nil })
	testcheck.ErrorIs(t, err, frame.ErrClosed, "copied handle accepted a resource after its interval finished")
	_, err = lifetime.Close(context.Background())
	testcheck.NoError(t, err)
}

type opaqueCloseFailure struct{ inspections atomic.Int32 }

func (*opaqueCloseFailure) Error() string { return "opaque original failure" }

func (e *opaqueCloseFailure) Unwrap() []error {
	e.inspections.Add(1)
	return []error{frame.ErrUnconfirmedRelease, errors.New("original failure detail")}
}

func TestResourceStatePreservesOpaqueFailure(t *testing.T) {
	original := &opaqueCloseFailure{}
	state, err := (frame.CloseOutcome{}).ResourceState(original)
	if state != frame.ResourceUnconfirmed || err != original || original.inspections.Load() != 0 {
		t.Fatalf("close projection reinterpreted an opaque failure: state=%s original=%t inspections=%d", state, err == original, original.inspections.Load())
	}
}

func TestCloseConclusionsDoNotCreateOriginalFailures(t *testing.T) {
	for _, released := range []bool{false, true} {
		for _, failures := range []uint64{0, 1} {
			outcome := frame.CloseOutcome{Released: released, OmittedFailures: failures}
			owner := frame.NewLifetime(t.Context())
			causes := owner.ObserveCloseCauses()
			resource, err := owner.Own(frame.Resource{Name: "child conclusion", Close: func(context.Context) (frame.ReleaseState, error) {
				return outcome.ResourceState(outcome.Err())
			}})
			testcheck.NoError(t, err)
			closing := owner.BeginClose(frame.ErrClosed)
			first, err := closing.Wait(t.Context())
			if first.Released != released || errors.Is(err, frame.ErrCloseFailed) != (failures > 0) || errors.Is(err, frame.ErrUnconfirmedRelease) == released {
				t.Errorf("parent lost original close conclusion: released=%t failed=%t outcome=%+v error=%v", released, failures > 0, first, err)
			}
			if causes.Err() != nil {
				t.Errorf("derived close conclusion became another original failure: %v", causes.Err())
			}
			if !released {
				testcheck.NoError(t, resource.ConfirmReleased(nil))
				if outcome, _ := closing.WaitReleased(t.Context()); !outcome.Released {
					t.Errorf("original late proof did not conclude close: %+v", outcome)
				}
			}
		}
	}
}

func TestCloseCompositionPreservesSharedFailureIdentities(t *testing.T) {
	first, second := errors.New("first original failure"), errors.New("second original failure")
	var observations []*frame.CloseCauses
	var failures []error
	for _, original := range []error{first, second} {
		owner := frame.NewLifetime(t.Context())
		causes := owner.ObserveCloseCauses()
		if _, err := owner.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, original
		}}); err != nil {
			t.Fatal(err)
		}
		if outcome, err := owner.Close(t.Context()); !outcome.Released || !errors.Is(err, original) {
			t.Fatalf("original close lost its failure: outcome=%+v error=%v", outcome, err)
		} else {
			failures = append(failures, err)
		}
		observations = append(observations, causes)
	}
	combined := observations[0].Join(failures...)
	combined = observations[0].Join(combined, failures[0])
	for _, original := range []error{first, second} {
		if !errors.Is(combined, original) || strings.Count(combined.Error(), original.Error()) != 1 {
			t.Errorf("composition lost or duplicated an original failure: original=%v combined=%v", original, combined)
		}
	}
	if errors.Is(observations[0].Err(), second) {
		t.Error("composing a projection advanced the original observation")
	}
	owner := frame.NewLifetime(t.Context())
	causes := owner.ObserveCloseCauses()
	if _, err := owner.Own(frame.Resource{Name: "composed close", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, combined
	}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := owner.Close(t.Context()); !outcome.Released || !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("parent discarded composed original failures: outcome=%+v error=%v", outcome, err)
	}
	for _, original := range []error{first, second} {
		if strings.Count(causes.Err().Error(), original.Error()) != 1 {
			t.Errorf("parent created another failure identity: %v", causes.Err())
		}
	}
}

func TestLifetimeWorkCapacityDoesNotCancelAcceptedWork(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxWork: 2, MaxResources: 1})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := lifetime.Close(testContext(t))
		testcheck.Check(t, err)
	})
	type result struct {
		work frame.Work
		err  error
	}
	completed := make(chan result, 16)
	for range 16 {
		go func() {
			work, err := lifetime.Enter(ctx)
			completed <- result{work, err}
		}()
	}
	var accepted []frame.Work
	for range 16 {
		result := <-completed
		if result.err == nil {
			accepted = append(accepted, result.work)
		} else if !errors.Is(result.err, frame.ErrCapacity) {
			t.Fatalf("unexpected work refusal: %v", result.err)
		}
	}
	testcheck.Equal(t, len(accepted), 2, "concurrent admission exceeded work budget")
	for _, work := range accepted {
		testcheck.ErrorIs(t, work.Context().Err(), nil, "capacity refusal canceled accepted work")
	}
	accepted[0].Finish()
	replacement, err := lifetime.Enter(ctx)
	testcheck.ErrorIs(t, err, nil, "original completion did not release work capacity")
	replacement.Finish()
	accepted[1].Finish()
}

func TestLifetimeResourceCapacityWaitsForOriginalProof(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxWork: 1, MaxResources: 1})
	testcheck.NoError(t, err)
	var originalCloses, rejectedCloses atomic.Int64
	original, err := lifetime.Own(frame.Resource{Name: "original", Close: func(context.Context) (frame.ReleaseState, error) {
		originalCloses.Add(1)
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.NoError(t, err)
	rejected := frame.Resource{Name: "new", Close: func(context.Context) (frame.ReleaseState, error) {
		rejectedCloses.Add(1)
		return frame.ResourceReleased, nil
	}}
	_, err = lifetime.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "resource capacity was not enforced")
	work, err := lifetime.Enter(ctx)
	testcheck.NoError(t, err)
	_, err = work.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "work ownership bypassed the resource budget")
	if originalCloses.Load() != 0 || rejectedCloses.Load() != 0 {
		t.Fatal("capacity admission evicted or closed a resource")
	}
	testcheck.NoError(t, original.ConfirmReleased(nil))
	pending, err := lifetime.Own(frame.Resource{Name: "pending", Close: func(context.Context) (frame.ReleaseState, error) {
		originalCloses.Add(1)
		return frame.ResourceUnconfirmed, nil
	}})
	testcheck.ErrorIs(t, err, nil, "original proof did not release capacity")
	closing := lifetime.BeginClose(frame.ErrClosed)
	_, err = work.Own(rejected)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "closing work dropped an unconfirmed resource to admit another")
	work.Finish()
	first, err := closing.Wait(ctx)
	if !errors.Is(err, frame.ErrUnconfirmedRelease) || first.Released || len(first.Pending) != 1 || first.Pending[0] != "pending" || originalCloses.Load() != 1 {
		t.Fatalf("original unknown resource was lost: %+v, %v; closes=%d", first, err, originalCloses.Load())
	}
	testcheck.NoError(t, pending.ConfirmReleased(nil))
	final, err := closing.WaitReleased(ctx)
	if err != nil || !final.Released || final.ID != first.ID || originalCloses.Load() != 1 {
		t.Fatalf("proof did not finish the original retirement: %+v, %v", final, err)
	}
}

func TestNegativeLifetimeBudgetsAreRejected(t *testing.T) {
	for _, limits := range []frame.LifetimeLimits{{MaxWork: -1}, {MaxResources: -1}} {
		if lifetime, err := frame.NewLifetimeWithLimits(t.Context(), limits); !errors.Is(err, frame.ErrInvalid) || lifetime.Valid() {
			t.Fatalf("invalid lifetime budget was accepted: %v, %v", lifetime, err)
		}
	}
}
