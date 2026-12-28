package frame

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func queryInvocation(t *testing.T, member string, input framevalue.JSON) Invocation {
	t.Helper()
	invocation, err := NewQueryInvocation(member, input)
	testcheck.NoError(t, err)
	return invocation
}

func commandInvocation(t *testing.T, id, member string, input framevalue.JSON) Invocation {
	t.Helper()
	invocation, err := NewCommandInvocation(id, member, input)
	testcheck.NoError(t, err)
	return invocation
}

func TestTypedCallsRejectAbsentServicesBeforeDispatch(t *testing.T) {
	read, err := NewTypedMethod[int64, int64](MethodConfig{Name: "read", Kind: Query})
	testcheck.NoError(t, err)
	_, err = read.Query(t.Context(), Service{}, 1)
	testcheck.ErrorIs(t, err, ErrContractMismatch, "absent service")

	watch, err := NewTypedStreamingMethod[int64, int64, string](MethodConfig{Name: "watch", Kind: Query})
	testcheck.NoError(t, err)
	_, err = watch.Query(t.Context(), Service{}, 1, func(context.Context, int64) error { return nil })
	testcheck.ErrorIs(t, err, ErrContractMismatch, "absent streaming service")
}

func TestImplementationRequiresAnAdmittedCapability(t *testing.T) {
	if service, err := Implement(Capability{}); !errors.Is(err, ErrContractMismatch) || service.Valid() {
		t.Fatalf("unadmitted capability produced a callable service: %v", err)
	}
}

func TestUnaryHandlerCannotImplementAStreamingCapability(t *testing.T) {
	method, err := NewStreamingMethod[string, string, string](MethodConfig{Name: "watch", Kind: Query})
	testcheck.NoError(t, err)
	capability, err := NewCapability("events.watch", method)
	testcheck.NoError(t, err)
	member := method.Handle(func(context.Context, Invocation) (framevalue.JSON, error) {
		t.Fatal("streaming invocation reached a unary handler")
		return framevalue.JSON{}, nil
	})
	if service, err := Implement(capability, member); service.Valid() || !errors.Is(err, ErrContractMismatch) {
		t.Fatalf("streaming capability acquired a unary service: %v", err)
	}
}

func TestTypedMemberConsumesSchemaIntegerSpellings(t *testing.T) {
	type input struct {
		Count int64 `json:"count"`
	}
	member, err := NewTypedMethod[input, int64](MethodConfig{Name: "count", Kind: Query})
	testcheck.NoError(t, err)
	implementation, err := member.ImplementQuery(func(_ context.Context, in input) (int64, error) { return in.Count, nil })
	testcheck.NoError(t, err)
	contract, err := NewCapability("typed-count", member.Method())
	testcheck.NoError(t, err)
	service, err := Implement(contract, implementation)
	testcheck.NoError(t, err)
	for _, spelling := range []string{"9007199254740993.0", "9.007199254740993e15"} {
		input, err := framevalue.ParseJSON([]byte(`{"count":` + spelling + "}"))
		testcheck.NoError(t, err)
		result, err := service.Invoke(t.Context(), queryInvocation(t, "count", input))
		if err != nil || result.String() != "9007199254740993" {
			t.Fatalf("schema-valid integer did not reach handler: %s, %v", result.String(), err)
		}
	}
}

var errReplyDecode = errors.New("reply cannot be represented")

type undecodableReply string

func (*undecodableReply) UnmarshalJSON([]byte) error    { return errReplyDecode }
func (r undecodableReply) MarshalJSON() ([]byte, error) { return json.Marshal(string(r)) }
func (undecodableReply) JSONSchemaModel() any           { return "" }

func TestTypedCommandDecodeFailureKeepsUnknownOutcome(t *testing.T) {
	member, err := NewTypedMethod[string, undecodableReply](MethodConfig{Name: "mutate", Kind: Command})
	testcheck.NoError(t, err)
	var effects atomic.Int32
	service := localTypedService(t, member.Method().Handle(func(context.Context, Invocation) (framevalue.JSON, error) {
		effects.Add(1)
		return framevalue.ParseJSON([]byte(`"completed"`))
	}))
	result, err := member.Command(t.Context(), service, "original-command", "input")
	if effects.Load() != 1 || result != "" || !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, errReplyDecode) {
		t.Fatalf("post-dispatch evidence was lost: effects=%d, result=%q, error=%v", effects.Load(), result, err)
	}
}

var errReplyEncode = errors.New("reply cannot be encoded")

type unencodableReply string

func (r *unencodableReply) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*r = unencodableReply(decoded)
	return nil
}

func (unencodableReply) MarshalJSON() ([]byte, error) { return nil, errReplyEncode }
func (unencodableReply) JSONSchemaModel() any         { return "" }

func TestTypedLocalCommandKeepsPostDispatchFailureUnknown(t *testing.T) {
	mixed := errors.Join(&Refusal{Code: "quota", Message: "no seats"}, errors.New("commit unconfirmed"))
	for _, failure := range []error{context.Canceled, ErrContractMismatch, mixed, nil} {
		name := "output encoding"
		if failure != nil {
			name = failure.Error()
		}
		t.Run(name, func(t *testing.T) {
			member, err := NewTypedMethod[string, unencodableReply](MethodConfig{Name: "mutate", Kind: Command})
			testcheck.NoError(t, err)
			var effects int
			implementation, err := member.ImplementCommand(func(context.Context, string, string) (unencodableReply, error) {
				effects++
				return "completed", failure
			})
			testcheck.NoError(t, err)
			contract, err := NewCapability("typed.local-outcome", member.Method())
			testcheck.NoError(t, err)
			service, err := Implement(contract, implementation)
			testcheck.NoError(t, err)
			_, err = member.Command(t.Context(), service, "original-effect", "input")
			cause := failure
			if cause == nil {
				cause = errReplyEncode
			}
			if effects != 1 || !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, cause) {
				t.Fatalf("local dispatch lost outcome evidence: effects=%d, error=%v", effects, err)
			}
		})
	}
}

func TestTypedInputDecodeFailureRemainsBeforeDispatch(t *testing.T) {
	member, err := NewTypedMethod[undecodableReply, string](MethodConfig{Name: "mutate", Kind: Command})
	testcheck.NoError(t, err)
	implementation, err := member.ImplementCommand(func(context.Context, string, undecodableReply) (string, error) {
		t.Error("undecodable request reached its handler")
		return "", nil
	})
	testcheck.NoError(t, err)
	contract, err := NewCapability("typed.input-decode", member.Method())
	testcheck.NoError(t, err)
	service, err := Implement(contract, implementation)
	testcheck.NoError(t, err)
	_, err = member.Command(t.Context(), service, "original-effect", "input")
	if !errors.Is(err, errReplyDecode) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("input decoding was classified after dispatch: %v", err)
	}
}

func localTypedService(t *testing.T, implementation Implementation) Service {
	t.Helper()
	contract, err := NewCapability("typed.cancellation", implementation.Method())
	testcheck.NoError(t, err)
	service, err := Implement(contract, implementation)
	testcheck.NoError(t, err)
	return service
}

func TestTypedLocalMethodRefusesCancellationBeforeDispatch(t *testing.T) {
	for _, kind := range []MethodKind{Query, Command} {
		t.Run(string(kind), func(t *testing.T) {
			member, err := NewTypedMethod[string, string](MethodConfig{Name: "perform", Kind: kind})
			testcheck.NoError(t, err)
			effects := 0
			var implementation Implementation
			if kind == Query {
				implementation, err = member.ImplementQuery(func(context.Context, string) (string, error) {
					effects++
					return "completed", nil
				})
			} else {
				implementation, err = member.ImplementCommand(func(context.Context, string, string) (string, error) {
					effects++
					return "completed", nil
				})
			}
			testcheck.NoError(t, err)
			service := localTypedService(t, implementation)
			cause := errors.New("caller abandoned operation")
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(cause)
			input, err := framevalue.EncodeJSON("content")
			testcheck.NoError(t, err)
			var invocation Invocation
			if kind == Query {
				invocation = queryInvocation(t, "perform", input)
				_, err = member.Query(ctx, service, "content")
			} else {
				invocation = commandInvocation(t, "original-command", "perform", input)
				_, err = member.Command(ctx, service, "original-command", "content")
			}
			if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("typed caller changed pre-dispatch cancellation: %v", err)
			}
			if _, err := service.Invoke(ctx, invocation); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("direct service changed pre-dispatch cancellation: %v", err)
			}
			if effects != 0 {
				t.Fatalf("cancelled calls entered their handler %d times", effects)
			}
		})
	}
}

type encodingCancellationInput struct{ encode func() }

func (i encodingCancellationInput) MarshalJSON() ([]byte, error) {
	i.encode()
	return []byte(`"content"`), nil
}

func (*encodingCancellationInput) UnmarshalJSON([]byte) error { return nil }
func (encodingCancellationInput) JSONSchemaModel() any        { return "" }

func TestTypedCallerChecksCancellationAroundInputEncoding(t *testing.T) {
	for _, beforeEncoding := range []bool{true, false} {
		name := "during encoding"
		if beforeEncoding {
			name = "before encoding"
		}
		t.Run(name, func(t *testing.T) {
			member, err := NewTypedMethod[encodingCancellationInput, string](MethodConfig{Name: "perform", Kind: Command})
			testcheck.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if beforeEncoding {
				cancel()
			}
			encoded := 0
			input := encodingCancellationInput{func() { encoded++; cancel() }}
			service := localTypedService(t, member.Method().Handle(func(context.Context, Invocation) (framevalue.JSON, error) {
				t.Error("cancelled typed caller dispatched to its service")
				return framevalue.JSON{}, nil
			}))
			_, err = member.Command(ctx, service, "original-command", input)
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("encoding cancellation changed outcome classification: %v", err)
			}
			expected := 1
			if beforeEncoding {
				expected = 0
			}
			if encoded != expected {
				t.Fatalf("cancelled input was encoded %d times, want %d", encoded, expected)
			}
		})
	}
}

type delayedMethodInput string

func (i delayedMethodInput) MarshalJSON() ([]byte, error) { return json.Marshal(string(i)) }

func (i *delayedMethodInput) UnmarshalJSON(raw []byte) error {
	time.Sleep(2 * time.Second)
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	*i = delayedMethodInput(text)
	return nil
}

func (delayedMethodInput) JSONSchemaModel() any { return "" }

func TestTypedLocalMethodChecksCancellationAfterInputDecoding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		member, err := NewTypedMethod[delayedMethodInput, string](MethodConfig{Name: "perform", Kind: Command})
		testcheck.NoError(t, err)
		implementation, err := member.ImplementCommand(func(context.Context, string, delayedMethodInput) (string, error) {
			t.Error("input decoding outlived cancellation and entered its handler")
			return "completed", nil
		})
		testcheck.NoError(t, err)
		service := localTypedService(t, implementation)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err = member.Command(ctx, service, "original-command", "content")
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("input decoding lost pre-dispatch deadline: %v", err)
		}
	})
}

func TestTypedLocalMethodPreservesResultsAfterDispatchCancellation(t *testing.T) {
	for _, fail := range []bool{true, false} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			member, err := NewTypedMethod[string, string](MethodConfig{Name: "perform", Kind: Command})
			testcheck.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			effects := 0
			implementation, err := member.ImplementCommand(func(ctx context.Context, commandID, input string) (string, error) {
				effects++
				if commandID != "original-command" || input != "content" {
					t.Fatalf("dispatch changed command identity or input: %q %q", commandID, input)
				}
				cancel()
				if fail {
					return "", ctx.Err()
				}
				return "completed", nil
			})
			testcheck.NoError(t, err)
			result, err := member.Command(ctx, localTypedService(t, implementation), "original-command", "content")
			if effects != 1 {
				t.Fatalf("command executed %d times", effects)
			}
			if fail {
				if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("post-dispatch failure became pre-dispatch cancellation: %v", err)
				}
			} else if err != nil || result != "completed" {
				t.Fatalf("cancellation discarded the original success: %q, %v", result, err)
			}
		})
	}
}

func TestWireHandlerFailureAfterDispatchIsUnknown(t *testing.T) {
	method, err := NewMethod[string, string](MethodConfig{Name: "perform", Kind: Command})
	testcheck.NoError(t, err)
	input, err := framevalue.EncodeJSON("request")
	testcheck.NoError(t, err)
	original := errors.New("effect may have committed")
	implementation := method.Handle(func(context.Context, Invocation) (framevalue.JSON, error) {
		return input, original
	})
	result, err := localTypedService(t, implementation).Invoke(t.Context(), commandInvocation(t, "original", method.Name(), input))
	if result.Validate() == nil || !errors.Is(err, original) || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("handler failure lost the original uncertainty: %v %v", result, err)
	}
}

func TestTypedCommandRequiresTheDeclaredTarget(t *testing.T) {
	config := MethodConfig{Name: "save", Kind: Command, Target: "invoice"}
	caller, err := NewTypedMethod[string, string](config)
	testcheck.NoError(t, err)
	config.Target = "receipt"
	provider, err := NewTypedMethod[string, string](config)
	testcheck.NoError(t, err)
	effects := 0
	handler, err := provider.ImplementCommand(func(_ context.Context, _ string, input string) (string, error) {
		effects++
		return input, nil
	})
	testcheck.NoError(t, err)
	service := localTypedService(t, handler)
	_, err = caller.Command(t.Context(), service, "original", "input")
	if effects != 0 || !errors.Is(err, ErrContractMismatch) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("wrong target: effects=%d, error=%v", effects, err)
	}
	config.Description = "Local documentation"
	documented, err := NewTypedMethod[string, string](config)
	testcheck.NoError(t, err)
	got, err := documented.Command(t.Context(), service, "original", "input")
	if effects != 1 || err != nil || got != "input" {
		t.Fatalf("matching contract: effects=%d, result=%q, error=%v", effects, got, err)
	}
}

func TestTransportBoundsTypedInputBeforeSchemaValidation(t *testing.T) {
	method, err := NewMethod[int, string](MethodConfig{Name: "read", Kind: Query})
	testcheck.NoError(t, err)
	caller, err := BindTypedMethod[string, string](method)
	testcheck.NoError(t, err)
	contract, err := NewCapability("test.transport", method)
	testcheck.NoError(t, err)
	transport := Transport{MaxInputBytes: 4, Call: func(context.Context, Invocation, Send[framevalue.JSON]) (framevalue.JSON, error) {
		t.Fatal("transport received rejected input")
		return framevalue.JSON{}, nil
	}}
	service, err := transport.Bind(contract)
	testcheck.NoError(t, err)
	_, err = caller.Query(t.Context(), service, "abc")
	testcheck.ErrorIs(t, err, ErrCapacity, "oversized input reached schema validation")
	_, err = caller.Query(t.Context(), service, "ab")
	testcheck.ErrorIs(t, err, ErrContractMismatch, "input at the byte limit skipped validation")
}
