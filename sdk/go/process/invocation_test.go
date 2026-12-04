package process

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func queryInvocation(t *testing.T, member string, input value.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewQueryInvocation(member, input)
	if err != nil {
		t.Fatal(err)
	}
	return invocation
}

func commandInvocation(t *testing.T, id, member string, input value.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewCommandInvocation(id, member, input)
	if err != nil {
		t.Fatal(err)
	}
	return invocation
}

var errTypedRelayDecode = errors.New("relayed reply cannot be represented")

type relayedReply string

func (*relayedReply) UnmarshalJSON([]byte) error    { return errTypedRelayDecode }
func (r relayedReply) MarshalJSON() ([]byte, error) { return json.Marshal(string(r)) }
func (relayedReply) JSONSchemaModel() any           { return "" }

func TestTypedCommandRelayKeepsDecodeFailureUnknown(t *testing.T) {
	method, err := frame.NewTypedMethod[string, relayedReply](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	if err != nil {
		t.Fatal(err)
	}
	var effects atomic.Int32
	service := connectedService(t, method.Descriptor(), frame.Handler(func(context.Context, frame.Invocation) (value.JSON, error) {
		effects.Add(1)
		return value.ParseJSON([]byte(`"completed"`))
	}))
	result, err := method.Command(t.Context(), service, "original-command", "input")
	if effects.Load() != 1 || result != "" || !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, errTypedRelayDecode) {
		t.Fatalf("typed relay lost post-dispatch evidence: effects=%d, result=%q, error=%v", effects.Load(), result, err)
	}
}

func TestCommandIdentitySurvivesNeutralRelayAndRejectionsDoNotEnterHandler(t *testing.T) {
	input, err := value.EncodeJSON("original")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		t.Run(string(kind), func(t *testing.T) {
			method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "invoke", Kind: kind})
			if err != nil {
				t.Fatal(err)
			}
			seen := make(chan frame.Invocation, 1)
			service := connectedService(t, method.Descriptor(), frame.Handler(func(_ context.Context, invocation frame.Invocation) (value.JSON, error) {
				seen <- invocation
				return invocation.Input(), nil
			}))
			invocation := queryInvocation(t, method.Name(), input)
			if kind == frame.Command {
				invocation = commandInvocation(t, "original-身份", method.Name(), input)
			}
			reply, err := service.Invoke(t.Context(), invocation)
			if err != nil || reply != input {
				t.Fatalf("relay changed outcome: %s %v", reply.String(), err)
			}
			if observed := <-seen; observed != invocation {
				t.Fatal("relay changed original invocation")
			}
			invalid := []jsontext.Value{nil, jsontext.Value(`""`), jsontext.Value(`null`), jsontext.Value(`1`)}
			if kind == frame.Query {
				invalid = invalid[1:]
				invalid = append(invalid, jsontext.Value(`"unexpected"`))
			}
			for _, commandID := range invalid {
				var result value.JSON
				err := service.peer.request(t.Context(), wire.Methods.Call, callParams{Handle: service.handle, Member: method.Name(), Input: input, CommandID: commandID}, &result)
				if err == nil || errors.Is(err, frame.ErrOutcomeUnknown) {
					t.Fatalf("invalid identity reached handler: %s %v", commandID, err)
				}
			}
			select {
			case <-seen:
				t.Fatal("rejected identity reached business code")
			default:
			}
		})
	}
}

func TestTypedCommandHandlerReceivesOriginalIdentity(t *testing.T) {
	member, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "replace", Kind: frame.Command})
	if err != nil {
		t.Fatal(err)
	}
	implementation, err := member.ImplementCommand(func(_ context.Context, id, input string) (string, error) {
		if id != "business-owner" {
			t.Fatal("command identity changed")
		}
		return input, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	contract, err := frame.NewCapability("typed.commands", member.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	service, err := frame.Implement(contract, implementation)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := member.Command(t.Context(), service, "business-owner", "input"); err != nil || output != "input" {
		t.Fatal(output, err)
	}
	if _, err := member.Query(t.Context(), service, "input"); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("query invoked command: %v", err)
	}
	if _, err := member.Command(t.Context(), service, "", "input"); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("empty command identity: %v", err)
	}
}

func TestWireStreamTokenIsAdmittedBeforeDispatch(t *testing.T) {
	config := frame.MethodConfig{Name: "read", Kind: frame.Query}
	unary, err := frame.NewMethod[string, string](config)
	if err != nil {
		t.Fatal(err)
	}
	streaming, err := frame.NewStreamingMethod[string, string, string](config)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	plain := connectedService(t, unary.Descriptor(), frame.Handler(func(_ context.Context, invocation frame.Invocation) (value.JSON, error) {
		calls.Add(1)
		return invocation.Input(), nil
	}))
	stream := connectedService(t, streaming.Descriptor(), testStream{func(_ context.Context, input value.JSON, _ frame.Emit) (value.JSON, error) {
		calls.Add(1)
		return input, nil
	}})
	for _, tc := range []struct {
		name, token string
		service     *remote
	}{
		{"unary with empty token", "", plain},
		{"stream with whitespace", "two words", stream},
		{"stream over name budget", strings.Repeat("a", frame.MaxNameBytes+1), stream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			params := map[string]string{"handle": tc.service.handle, "member": config.Name, "input": "hello", "stream": tc.token}
			var result value.JSON
			err := tc.service.peer.request(t.Context(), wire.Methods.Call, params, &result)
			problem, ok := errors.AsType[*Problem](err)
			if !ok || problem.Code != wire.Errors.Contract || calls.Load() != before {
				t.Fatalf("invalid stream reached dispatch: calls=%d, result=%s, error=%v", calls.Load(), result, err)
			}
		})
	}
}

func TestWireCommandIdentityRejectsExplicitNullAndPreservesUnicode(t *testing.T) {
	input, _ := value.EncodeJSON("input")
	for _, raw := range []jsontext.Value{jsontext.Value(`null`), jsontext.Value(`""`), jsontext.Value(`false`)} {
		if _, err := (callParams{Member: "write", Input: input, CommandID: raw}).invocation(); err == nil {
			t.Fatal("invalid explicit identity admitted")
		}
	}
	identity := "original-𐀀"
	raw, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := (callParams{Member: "write", Input: input, CommandID: raw}).invocation()
	if err != nil || invocation.CommandID() != identity {
		t.Fatal(invocation, err)
	}
}
