package contractgen_test

import (
	"encoding/json/jsontext"
	"errors"
	"slices"
	"testing"

	"github.com/Tangerg/frame/sdk/go/contractgen"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/host"
)

func capability(t *testing.T, method frame.MethodDescriptor) *frame.Capability {
	t.Helper()
	c, err := frame.NewCapability("document.query", method)
	if err != nil {
		t.Fatal(err)
	}
	return c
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
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(t.Context())
	initial, err := host.NewPortableContract[frame.Service]("1", before)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Register(initial); err != nil {
		t.Fatal(err)
	}
	duplicate, err := host.NewPortableContract[frame.Service]("1", expanded)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Register(duplicate); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("shape-compatible descriptor reused the original identity: %v", err)
	}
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
