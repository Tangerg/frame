package frame

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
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
	three, err := value.ParseJSON([]byte("3"))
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
