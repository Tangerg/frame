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
	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
	check, err := value.AdmitSchema(unique)
	if err != nil || !errors.Is(check.Validate(batch), value.ErrLimit) {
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
		{"source undecided", fixedUnique, text, contractgen.NeedsReview},
		{"destination undecided", fixed, unique, contractgen.NeedsReview},
		{"destination accepts", fixedUnique, array, contractgen.ShapeCompatible},
		{"another value proves a break", withText, jsontext.Value(`{"type":"boolean"}`), contractgen.Breaking},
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

func TestContractComparisonKeepsDirectionSeparateFromExactIdentity(t *testing.T) {
	method := frame.MethodDescriptor{Name: "read", Kind: frame.Query,
		Input: jsontext.Value(`{"type":"string","enum":["text"]}`), Output: jsontext.Value(`{"type":"string","enum":["plain"]}`)}
	before := capability(t, method)
	method.Input = jsontext.Value(`{"type":"string","enum":["text","html"]}`)
	expanded := capability(t, method)
	diff, err := contractgen.Compare(before, expanded)
	if err != nil || diff.Compatibility != contractgen.ShapeCompatible || diff.Before == diff.After ||
		len(diff.Changes) != 1 || diff.Changes[0].Facet != "input" {
		t.Fatalf("input widening lost its shape or identity: %+v, %v", diff, err)
	}
	reverse, err := contractgen.Compare(expanded, before)
	if err != nil || reverse.Compatibility != contractgen.Breaking {
		t.Fatalf("input narrowing was not detected: %+v, %v", reverse, err)
	}
	method.Output = jsontext.Value(`{"type":"string","enum":["plain","styled"]}`)
	widened, err := contractgen.Compare(expanded, capability(t, method))
	if err != nil || widened.Compatibility != contractgen.Breaking || len(widened.Changes) != 1 || widened.Changes[0].Facet != "output" {
		t.Fatalf("new output values were treated as safe for the original caller: %+v, %v", widened, err)
	}

	h, err := host.New(t.Context(), host.Config{})
	testcheck.NoError(t, err)
	defer h.Close(t.Context())
	initial, err := host.NewPortableContract[frame.Service]("1", before)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(initial))
	duplicate, err := host.NewPortableContract[frame.Service]("1", expanded)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, h.Register(duplicate), frame.ErrContractMismatch, "shape-compatible descriptor reused the original identity")
}

func TestContractComparisonExplainsFieldsAndFindsSafeFlatRelaxation(t *testing.T) {
	method := frame.MethodDescriptor{Name: "read", Kind: frame.Query,
		Input:  jsontext.Value(`{"type":"integer","minimum":2,"maximum":40}`),
		Output: jsontext.Value(`{"type":"object","required":["a/b"],"properties":{"a/b":{"type":"string"}},"additionalProperties":false}`)}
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
