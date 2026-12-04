package mcp

import (
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func queryInvocation(t *testing.T, member string, input value.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewQueryInvocation(member, input)
	testcheck.NoError(t, err)
	return invocation
}

func commandInvocation(t *testing.T, id, member string, input value.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewCommandInvocation(id, member, input)
	testcheck.NoError(t, err)
	return invocation
}
