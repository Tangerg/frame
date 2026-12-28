package frame

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestBoundMethodKeepsItsOwnersWireIdentity(t *testing.T) {
	type published struct {
		Count int64 `json:"count"`
	}
	if _, err := BindTypedMethod[published, int64](Method{}); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("bound an unadmitted method: %v", err)
	}
	owner, err := NewMethod[published, int64](MethodConfig{Name: "count", Kind: Query, Description: "Count."})
	testcheck.NoError(t, err)
	type domain struct {
		Count int64  `json:"count"`
		Extra string `json:"extra,omitzero"`
	}
	bound, err := BindTypedMethod[domain, int64](owner)
	testcheck.NoError(t, err)
	if bound.Method().Identity() != owner.Identity() {
		t.Fatal("binding Go codecs changed the owner's wire identity")
	}
	streaming, err := NewStreamingMethod[published, int64, int64](MethodConfig{Name: "watch", Kind: Query})
	testcheck.NoError(t, err)
	if _, err := BindTypedMethod[domain, int64](streaming); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("a unary binding adopted a streaming method: %v", err)
	}
	if _, err := BindTypedStreamingMethod[domain, int64, int64](owner); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("a streaming binding adopted a unary method: %v", err)
	}
	if _, err := BindTypedMethod[func(), int64](owner); err == nil {
		t.Fatal("an inadmissible Go codec bound a published method")
	}
}

func TestTypedStreamingMemberDeliversChunksBeforeItsOutcome(t *testing.T) {
	member, err := NewTypedStreamingMethod[int64, int64, string](MethodConfig{Name: "count", Kind: Command})
	testcheck.NoError(t, err)
	refused := &Refusal{Code: "exhausted", Message: "no budget"}
	implementation, err := member.ImplementCommand(func(ctx context.Context, commandID string, limit int64, send Send[int64]) (string, error) {
		if limit == 0 {
			return "", refused
		}
		for index := range limit {
			if err := send(ctx, index); err != nil {
				return "", err
			}
		}
		return commandID, nil
	})
	testcheck.NoError(t, err)
	contract, err := NewCapability("typed.stream", member.Method())
	testcheck.NoError(t, err)
	service, err := Implement(contract, implementation)
	testcheck.NoError(t, err)
	three, err := framevalue.ParseJSON([]byte("3"))
	testcheck.NoError(t, err)
	if _, err := service.Invoke(t.Context(), commandInvocation(t, "unary", "count", three)); !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("a streaming member answered a unary call: %v", err)
	}
	var received []int64
	output, err := member.Command(t.Context(), service, "original", 3, func(_ context.Context, chunk int64) error {
		received = append(received, chunk)
		return nil
	})
	if err != nil || output != "original" || !slices.Equal(received, []int64{0, 1, 2}) {
		t.Fatalf("stream lost order or outcome: %v %q %v", received, output, err)
	}
	_, err = member.Command(t.Context(), service, "refused", 0, func(context.Context, int64) error { return nil })
	if got, ok := RefusalOf(err); !ok || *got != *refused || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("business refusal did not stay definite: %v", err)
	}
	stopped := errors.New("receiver stopped")
	_, err = member.Command(t.Context(), service, "stopped", 3, func(context.Context, int64) error { return stopped })
	if !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, stopped) {
		t.Fatalf("an interrupted stream claimed a known outcome: %v", err)
	}
}

func TestIgnoredDeliveryFailureCannotSettleALocalCommand(t *testing.T) {
	method, err := NewTypedStreamingMethod[string, string, string](MethodConfig{Name: "publish", Kind: Command})
	testcheck.NoError(t, err)
	rejected := &Refusal{Code: "quota", Message: "receiver refused the chunk"}
	for _, scenario := range []string{"success", "refusal", "receiver refusal", "wire handler"} {
		t.Run(scenario, func(t *testing.T) {
			cause := errors.New("receiver disconnected")
			if scenario == "receiver refusal" {
				cause = rejected
			}
			handler, err := method.ImplementCommand(func(ctx context.Context, _, input string, send Send[string]) (string, error) {
				_ = send(ctx, input)
				if scenario == "refusal" {
					return "", rejected
				}
				return "done", nil
			})
			testcheck.NoError(t, err)
			if scenario == "wire handler" {
				handler = method.Method().HandleStream(func(ctx context.Context, inv Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
					_ = emit(ctx, inv.Input())
					return inv.Input(), nil
				})
			}
			var calls int
			got, err := method.Command(t.Context(), localTypedService(t, handler), "original", "chunk", func(context.Context, string) error {
				calls++
				return cause
			})
			_, refused := RefusalOf(err)
			if calls != 1 || got != "" || !errors.Is(err, cause) || !errors.Is(err, ErrOutcomeUnknown) || refused {
				t.Fatalf("ignored rejection settled the command: calls=%d result=%q error=%v", calls, got, err)
			}
		})
	}
}

func TestStreamRejectsAnotherSendBeforeAcknowledgement(t *testing.T) {
	var sendAgain Send[int]
	result, err := RunStream(t.Context(), func(ctx context.Context, send Send[int]) (int, error) {
		sendAgain = send
		_ = send(ctx, 1)
		return 2, nil
	}, func(ctx context.Context, chunk int) error {
		testcheck.Equal(t, chunk, 1, "overlapping chunk reached the receiver")
		testcheck.ErrorIs(t, sendAgain(ctx, 2), errConcurrentDelivery, "overlapping send")
		testcheck.ErrorIs(t, context.Cause(ctx), ErrOutcomeUnknown, "active delivery was not canceled")
		return nil
	})
	testcheck.ErrorIs(t, err, ErrOutcomeUnknown, "producer ignored the rejection")
	testcheck.Equal(t, result, 0, "overlapping deliveries settled a result")
}

func TestLocalStreamJoinsPendingDeliveryAndRevokesSender(t *testing.T) {
	method, err := NewTypedStreamingMethod[string, string, string](MethodConfig{Name: "publish", Kind: Query})
	testcheck.NoError(t, err)
	entered := make(chan struct{})
	finished := make(chan struct{})
	var escaped Send[string]
	handler, err := method.ImplementQuery(func(ctx context.Context, input string, send Send[string]) (string, error) {
		escaped = send
		go func() { _ = send(ctx, input) }()
		<-entered
		return "early", nil
	})
	testcheck.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got, err := method.Query(ctx, localTypedService(t, handler), "chunk", func(ctx context.Context, _ string) error {
		close(entered)
		<-ctx.Done()
		close(finished)
		return nil
	})
	if got != "" || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("final result overtook pending delivery: %q %v", got, err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("stream returned before the consumer")
	}
	testcheck.ErrorIs(t, escaped(t.Context(), "late"), ErrClosed, "escaped sender retained its call")
}

func TestIgnoredChunkEncodingErrorKeepsOutcomeUnknown(t *testing.T) {
	method, err := NewTypedStreamingMethod[string, unencodableReply, string](MethodConfig{Name: "publish", Kind: Query})
	testcheck.NoError(t, err)
	handler, err := method.ImplementQuery(func(ctx context.Context, input string, send Send[unencodableReply]) (string, error) {
		_ = send(ctx, unencodableReply(input))
		return "done", nil
	})
	testcheck.NoError(t, err)
	got, err := method.Query(t.Context(), localTypedService(t, handler), "chunk", func(context.Context, unencodableReply) error {
		t.Error("unencodable chunk reached consumer")
		return nil
	})
	if got != "" || !errors.Is(err, errReplyEncode) || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("chunk encoding failure lost: %q %v", got, err)
	}
}

func TestStreamCancellationPreservesCategoryAndCause(t *testing.T) {
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, timing := range []struct {
			name   string
			before bool
			wait   bool
		}{
			{name: "before-call", before: true},
			{name: "before-wait", before: true, wait: true},
			{name: "inside-consumer"},
			{name: "inside-wait", wait: true},
		} {
			t.Run(category.Error()+"/"+timing.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					cause := errors.New("consumer stopped waiting for the original chunk")
					var selected context.Context
					var trigger, cleanup func()
					if category == context.Canceled {
						var cancel context.CancelCauseFunc
						selected, cancel = context.WithCancelCause(t.Context())
						trigger = func() { cancel(cause) }
						cleanup = func() { cancel(nil) }
					} else {
						duration := time.Second
						if timing.before {
							duration = 0
						}
						selected, cleanup = context.WithTimeoutCause(t.Context(), duration, cause)
						trigger = func() {}
					}
					defer cleanup()
					if timing.before {
						trigger()
					}
					call, wait := t.Context(), t.Context()
					if timing.wait {
						wait = selected
					} else {
						call = selected
					}
					called := false
					_, err := RunStream(call, func(_ context.Context, send Send[string]) (string, error) {
						return "", send(wait, "chunk")
					}, func(ctx context.Context, _ string) error {
						called = true
						trigger()
						<-ctx.Done()
						return nil
					})
					if !errors.Is(err, category) || !errors.Is(err, cause) || !errors.Is(err, ErrOutcomeUnknown) {
						t.Fatalf("chunk rejection lost outcome, cancellation category, or cause: %v", err)
					}
					if called == timing.before {
						t.Fatalf("consumer called=%t before=%t", called, timing.before)
					}
				})
			})
		}
	}
}
