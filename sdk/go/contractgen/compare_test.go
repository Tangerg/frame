package contractgen_test

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/contractgen"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func capability(t *testing.T, method frame.MethodDescriptor) frame.Capability {
	t.Helper()
	c, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "document.query", Methods: []frame.MethodDescriptor{method}})
	testcheck.NoError(t, err)
	return c
}

func TestFiniteComparisonRequiresAConclusiveValidation(t *testing.T) {
	ids := make([]string, 512)
	for i := range ids {
		ids[i] = "document-" + strconv.Itoa(i)
	}
	encode := func(v any) jsontext.Value {
		t.Helper()
		raw, err := json.Marshal(v)
		testcheck.NoError(t, err)
		return raw
	}
	batch := encode(ids)
	unique := jsontext.Value(`{"type":"array","uniqueItems":true}`)
	check, err := framevalue.AdmitSchema(unique)
	if err != nil || !errors.Is(check.Validate(batch), framevalue.ErrLimit) {
		t.Fatal("fixture must reach the portable equality budget")
	}
	fixed := encode(map[string]any{"const": ids})
	fixedUnique := encode(map[string]any{"const": ids, "uniqueItems": true})
	withText := encode(map[string]any{"enum": []any{ids, "text"}, "uniqueItems": true})
	array := jsontext.Value(`{"type":"array"}`)
	text := jsontext.Value(`{"type":"string"}`)
	for _, test := range []struct {
		name                string
		source, destination jsontext.Value
		want                contractgen.Compatibility
	}{
		{name: "source undecided", source: fixedUnique, destination: text, want: contractgen.NeedsReview},
		{name: "destination undecided", source: fixed, destination: unique, want: contractgen.NeedsReview},
		{name: "destination accepts", source: fixedUnique, destination: array, want: contractgen.ShapeCompatible},
		{name: "another value proves a break", source: withText, destination: jsontext.Value(`{"type":"boolean"}`), want: contractgen.Breaking},
	} {
		t.Run(test.name, func(t *testing.T) {
			method := frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: test.source, Output: text}
			before := capability(t, method)
			method.Input = test.destination
			diff, err := contractgen.Compare(before, capability(t, method))
			if err != nil || diff.Compatibility != test.want {
				t.Fatalf("comparison = %s, %v; want %s", diff.Compatibility, err, test.want)
			}
		})
	}
}

func TestContractComparisonExplainsFieldsAndFindsSafeFlatRelaxation(t *testing.T) {
	method := frame.MethodDescriptor{
		Name:   "read",
		Kind:   frame.Query,
		Input:  jsontext.Value(`{"type":"integer","minimum":2,"maximum":40}`),
		Output: jsontext.Value(`{"type":"object","required":["a/b"],"properties":{"a/b":{"type":"string"}},"additionalProperties":false}`),
	}
	before := capability(t, method)
	method.Kind = frame.Command
	method.Input = jsontext.Value(`{"type":"integer","minimum":1,"maximum":40}`)
	method.Output = jsontext.Value(`{"type":"object","properties":{"summary":{"type":"string"}}}`)
	diff, err := contractgen.Compare(before, capability(t, method))
	if err != nil || diff.Compatibility != contractgen.Breaking || len(diff.Changes) != 3 {
		t.Fatalf("lost method, input or result changes: %+v, %v", diff, err)
	}
	if diff.Changes[0].Facet != "kind" || diff.Changes[0].Compatibility != contractgen.Breaking ||
		diff.Changes[1].Facet != "input" || diff.Changes[1].Compatibility != contractgen.ShapeCompatible ||
		diff.Changes[2].Facet != "output" || diff.Changes[2].Compatibility != contractgen.NeedsReview {
		t.Fatalf("comparison made an unproven or inverted claim: %+v", diff.Changes)
	}
	if !slices.ContainsFunc(diff.Changes[2].Edits, func(edit contractgen.DiffEdit) bool {
		return edit.Path == "/properties/a~1b" && len(edit.Before) > 0 && len(edit.After) == 0
	}) {
		t.Fatalf("removed field was not reported: %+v", diff.Changes[2].Edits)
	}
}
