package frame_test

import (
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestInvocationRetainsOriginalCommandIdentityAcrossMethodValidation(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "document.replace", Kind: frame.Command})
	testcheck.NoError(t, err)
	input, err := value.EncodeJSON("original")
	testcheck.NoError(t, err)
	const identity = "caller-owned-effect"
	command, err := frame.NewCommandInvocation(identity, method.Name(), input)
	if err != nil || method.ValidateInvocation(command) != nil {
		t.Fatalf("command admission: %v", err)
	}
	if command.CommandID() != identity || command.Input() != input || command.Kind() != frame.Command {
		t.Fatal("command projection changed its original evidence")
	}
	query, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	if err := method.ValidateInvocation(query); err == nil {
		t.Fatal("query invocation admitted for a command")
	}
	if err := method.ValidateInvocation(frame.Invocation{}); err == nil {
		t.Fatal("zero invocation admitted")
	}
}

func TestInvocationConstructorsRejectInvalidEvidenceAndCountUnicodeCharacters(t *testing.T) {
	input, err := value.EncodeJSON("input")
	testcheck.NoError(t, err)
	maximum := frame.MaxCommandIDCharacters
	for _, id := range []string{"", strings.Repeat("x", maximum+1), strings.Repeat("界", maximum+1), string([]byte{0xff})} {
		if _, err := frame.NewCommandInvocation(id, "write", input); err == nil {
			t.Fatal("invalid command identity admitted")
		}
	}
	for _, id := range []string{strings.Repeat("x", maximum), strings.Repeat("界", maximum), strings.Repeat("𐀀", maximum)} {
		invocation, err := frame.NewCommandInvocation(id, "write", input)
		if err != nil || invocation.CommandID() != id {
			t.Fatalf("valid Unicode identity rejected or changed: %v", err)
		}
	}
	for _, member := range []string{"", "contains space", string([]byte{0xff})} {
		if _, err := frame.NewQueryInvocation(member, input); err == nil {
			t.Fatal("invalid member admitted")
		}
	}
	if _, err := frame.NewQueryInvocation("read", value.JSON{}); err == nil {
		t.Fatal("invalid input admitted")
	}
}
