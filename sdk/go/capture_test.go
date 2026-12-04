package frame_test

import (
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestCapabilityOwnsTheMethodBehindItsIdentity(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("test.capture", method.Descriptor())
	testcheck.NoError(t, err)
	identity := capability.Identity()
	borrowed, ok := capability.Method(method.Name())
	if !ok {
		t.Fatal("admitted method is missing")
	}
	replacement, err := frame.NewMethod[int, bool](frame.MethodConfig{Name: "read", Kind: frame.Command})
	testcheck.NoError(t, err)
	*borrowed = *replacement
	retained, ok := capability.Method(method.Name())
	if !ok || retained.Identity() != method.Identity() || capability.Identity() != identity {
		t.Fatal("method projection replaced the semantics behind the published identity")
	}
	input, err := value.EncodeJSON("content")
	testcheck.NoError(t, err)
	invocation, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	if err := retained.ValidateInvocation(invocation); err != nil {
		t.Fatalf("original invocation was rejected after replacing a projection: %v", err)
	}
}
