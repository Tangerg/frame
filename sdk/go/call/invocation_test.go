package call_test

import (
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/call"
)

func TestInvocationValidation(t *testing.T) {
	valid := call.Invocation{ID: "operation", Origin: "consumer", Parent: "parent", Target: call.Target{Scope: "document", Reference: "/notes/报告.md"}}
	testcheck.NoError(t, valid.Validate())
	for _, change := range []struct {
		name  string
		apply func(*call.Invocation)
	}{
		{"missing identity", func(i *call.Invocation) { i.ID = "" }},
		{"invalid identity", func(i *call.Invocation) { i.ID = "bad identity" }},
		{"self parent", func(i *call.Invocation) { i.Parent = i.ID }},
		{"invalid parent", func(i *call.Invocation) { i.Parent = "bad parent" }},
		{"missing origin", func(i *call.Invocation) { i.Origin = "" }},
		{"invalid origin", func(i *call.Invocation) { i.Origin = "bad origin" }},
		{"missing scope", func(i *call.Invocation) { i.Target.Scope = "" }},
		{"invalid scope", func(i *call.Invocation) { i.Target.Scope = "bad scope" }},
		{"missing reference", func(i *call.Invocation) { i.Target.Reference = "" }},
		{"invalid utf8", func(i *call.Invocation) { i.Target.Reference = string([]byte{0xff}) }},
		{"control reference", func(i *call.Invocation) { i.Target.Reference = "document\nother" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			candidate := valid
			change.apply(&candidate)
			testcheck.Error(t, candidate.Validate(), "invalid calling evidence admitted")
			testcheck.ErrorIs(t, valid.Validate(), nil, "validation changed original evidence")
		})
	}
	valid.Parent = ""
	testcheck.ErrorIs(t, valid.Validate(), nil, "root invocation refused")
}
