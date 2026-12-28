package contractgen

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type Compatibility string

const (
	ShapeCompatible Compatibility = "shape_compatible"
	NeedsReview     Compatibility = "needs_review"
	Breaking        Compatibility = "breaking"
)

type ContractDiff struct {
	Before        framevalue.Digest `json:"before"`
	After         framevalue.Digest `json:"after"`
	Compatibility Compatibility     `json:"compatibility"`
	Changes       []ContractChange  `json:"changes"`
}

type ContractChange struct {
	Method        string        `json:"method,omitempty"`
	Facet         string        `json:"facet"`
	Compatibility Compatibility `json:"compatibility"`
	Edits         []DiffEdit    `json:"edits"`
}

type DiffEdit struct {
	Path   jsontext.Pointer `json:"path"`
	Before jsontext.Value   `json:"before,omitzero"`
	After  jsontext.Value   `json:"after,omitzero"`
}

func CompareFiles(before, after string) (ContractDiff, error) {
	if before == "" || after == "" || (before == StandardInput && after == StandardInput) {
		return ContractDiff{}, fmt.Errorf("%w: two descriptors are required, and standard input can supply only one of them", frame.ErrInvalid)
	}
	old, err := readCapability(before)
	if err != nil {
		return ContractDiff{}, fmt.Errorf("the previous descriptor: %w", err)
	}
	next, err := readCapability(after)
	if err != nil {
		return ContractDiff{}, fmt.Errorf("the new descriptor: %w", err)
	}
	return Compare(old, next)
}

func readCapability(source string) (frame.Capability, error) {
	bytes, _, err := readDescriptor(source)
	if err != nil {
		return frame.Capability{}, err
	}
	capability, err := frame.ParseCapability(bytes)
	if err != nil {
		return frame.Capability{}, fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return capability, nil
}

// Compare reports whether a caller written against before can use after. It
// compares declared shapes, never behavior.
func Compare(before, after frame.Capability) (ContractDiff, error) {
	if !before.Valid() || !after.Valid() {
		return ContractDiff{}, fmt.Errorf("%w: Compare needs two capabilities", frame.ErrInvalid)
	}
	left, right := before.Descriptor(), after.Descriptor()
	diff := ContractDiff{Before: before.Identity().Digest(), After: after.Identity().Digest(), Compatibility: ShapeCompatible}
	if left.Reference != right.Reference {
		diff.record("", "reference", Breaking, literalEdit(left.Reference, right.Reference))
	}
	for _, original := range left.Methods {
		next, present := after.Method(original.Name)
		if !present {
			raw, _ := framevalue.EncodeJSON(original)
			diff.record(original.Name, "method", Breaking, DiffEdit{Before: raw.Bytes()})
			continue
		}
		diff.compareMethod(original, next.Descriptor())
	}
	for _, added := range right.Methods {
		if _, present := before.Method(added.Name); !present {
			raw, _ := framevalue.EncodeJSON(added)
			diff.record(added.Name, "method", ShapeCompatible, DiffEdit{After: raw.Bytes()})
		}
	}
	return diff, nil
}

func (d *ContractDiff) record(method, facet string, result Compatibility, edits ...DiffEdit) {
	d.Changes = append(d.Changes, ContractChange{Method: method, Facet: facet, Compatibility: result, Edits: edits})
	if result == Breaking || (result == NeedsReview && d.Compatibility == ShapeCompatible) {
		d.Compatibility = result
	}
}

func literalEdit(before, after string) DiffEdit {
	left, _ := framevalue.EncodeJSON(before)
	right, _ := framevalue.EncodeJSON(after)
	return DiffEdit{Before: left.Bytes(), After: right.Bytes()}
}

func (d *ContractDiff) compareMethod(before, after frame.MethodDescriptor) {
	if before.Kind != after.Kind {
		d.record(before.Name, "kind", Breaking, literalEdit(string(before.Kind), string(after.Kind)))
	}
	if before.Target != after.Target {
		d.record(before.Name, "target", NeedsReview, literalEdit(before.Target, after.Target))
	}
	for _, role := range schemaRoles {
		previous, current := role.schema(before), role.schema(after)
		if sameJSON(previous, current) {
			continue
		}
		facet := strings.ToLower(string(role))
		if len(previous) == 0 || len(current) == 0 {
			d.record(before.Name, facet, Breaking, DiffEdit{Before: previous, After: current})
			continue
		}
		source, destination := previous, current
		if role != roleInput {
			source, destination = current, previous
		}
		d.record(before.Name, facet, schemaCompatibility(source, destination), schemaEdits(previous, current)...)
	}
}

func sameJSON(left, right jsontext.Value) bool {
	a, aErr := framevalue.ParseJSON(left)
	b, bErr := framevalue.ParseJSON(right)
	return (aErr == nil && bErr == nil && a == b) || (len(left) == 0 && len(right) == 0)
}

func objectFields(raw jsontext.Value) map[string]jsontext.Value {
	var fields map[string]jsontext.Value
	if raw.Kind() == '{' {
		_ = json.Unmarshal(raw, &fields)
	}
	return fields
}

func schemaEdits(before, after jsontext.Value) []DiffEdit {
	if before.Kind() != '{' || after.Kind() != '{' {
		return []DiffEdit{{Before: before, After: after}}
	}
	left, right := objectFields(before), objectFields(after)
	var edits []DiffEdit
	for _, key := range fieldNames(left, right) {
		previous, current := left[key], right[key]
		if sameJSON(previous, current) {
			continue
		}
		path := jsontext.Pointer("").AppendToken(key)
		if key != framevalue.KeywordProperties {
			edits = append(edits, DiffEdit{Path: path, Before: previous, After: current})
			continue
		}
		oldProperties, newProperties := objectFields(previous), objectFields(current)
		for _, name := range fieldNames(oldProperties, newProperties) {
			if a, b := oldProperties[name], newProperties[name]; !sameJSON(a, b) {
				edits = append(edits, DiffEdit{Path: path.AppendToken(name), Before: a, After: b})
			}
		}
		if len(oldProperties) == 0 && len(newProperties) == 0 {
			edits = append(edits, DiffEdit{Path: path, Before: previous, After: current})
		}
	}
	return edits
}

func fieldNames(left, right map[string]jsontext.Value) []string {
	names := slices.AppendSeq(slices.Collect(maps.Keys(left)), maps.Keys(right))
	slices.Sort(names)
	return slices.Compact(names)
}

func schemaCompatibility(source, destination jsontext.Value) Compatibility {
	left, right := objectFields(source), objectFields(destination)
	if source.Kind() == 'f' || destination.Kind() == 't' {
		return ShapeCompatible
	}
	if candidates, finite := declaredValues(left); finite {
		input, inputErr := framevalue.AdmitSchema(source)
		output, outputErr := framevalue.AdmitSchema(destination)
		if inputErr != nil || outputErr != nil {
			return NeedsReview
		}
		conclusion := ShapeCompatible
		for _, candidate := range candidates {
			inSource, sourceErr := input.Matches(candidate)
			if sourceErr == nil && !inSource {
				continue
			}
			inDestination, destErr := output.Matches(candidate)
			if inDestination {
				continue
			}
			if inSource && destErr == nil {
				return Breaking
			}
			conclusion = NeedsReview
		}
		return conclusion
	}
	if source.Kind() == '{' && destination.Kind() == '{' && flatSubset(left, right) {
		return ShapeCompatible
	}
	return NeedsReview
}

func declaredValues(fields map[string]jsontext.Value) ([]jsontext.Value, bool) {
	if single := fields[framevalue.KeywordConst]; len(single) != 0 {
		return []jsontext.Value{single}, true
	}
	var values []jsontext.Value
	if raw := fields[framevalue.KeywordEnum]; len(raw) != 0 && json.Unmarshal(raw, &values) == nil {
		return values, true
	}
	return nil, false
}

func flatSubset(source, destination map[string]jsontext.Value) bool {
	for _, key := range fieldNames(source, destination) {
		from, to := source[key], destination[key]
		switch key {
		case framevalue.KeywordType:
			if !sameJSON(from, to) && len(to) != 0 {
				return false
			}
		case framevalue.KeywordRequired:
			var before, after []string
			if len(from) != 0 && json.Unmarshal(from, &before) != nil || len(to) != 0 && json.Unmarshal(to, &after) != nil {
				return false
			}
			for _, name := range after {
				if !slices.Contains(before, name) {
					return false
				}
			}
		case framevalue.KeywordMinimum, framevalue.KeywordExclusiveMinimum, framevalue.KeywordMinLength, framevalue.KeywordMinItems, framevalue.KeywordMinProperties:
			if !boundIncludes(from, to, 1) {
				return false
			}
		case framevalue.KeywordMaximum, framevalue.KeywordExclusiveMaximum, framevalue.KeywordMaxLength, framevalue.KeywordMaxItems, framevalue.KeywordMaxProperties:
			if !boundIncludes(from, to, -1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func boundIncludes(from, to jsontext.Value, direction int) bool {
	if len(to) == 0 {
		return true
	}
	left, leftOK := new(big.Rat).SetString(string(from))
	right, rightOK := new(big.Rat).SetString(string(to))
	return leftOK && rightOK && direction*left.Cmp(right) >= 0
}
