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
	"github.com/Tangerg/frame/sdk/go/value"
)

type Compatibility string

const (
	ShapeCompatible Compatibility = "shape_compatible"
	NeedsReview     Compatibility = "needs_review"
	Breaking        Compatibility = "breaking"
)

type ContractDiff struct {
	Before        value.Digest     `json:"before"`
	After         value.Digest     `json:"after"`
	Compatibility Compatibility    `json:"compatibility"`
	Changes       []ContractChange `json:"changes"`
}

type ContractChange struct {
	Method        string        `json:"method,omitempty"`
	Facet         string        `json:"facet"`
	Compatibility Compatibility `json:"compatibility"`
	Edits         []DiffEdit    `json:"edits"`
}

type DiffEdit struct {
	Path   string         `json:"path"`
	Before jsontext.Value `json:"before,omitzero"`
	After  jsontext.Value `json:"after,omitzero"`
}

func CompareFiles(before, after string) (ContractDiff, error) {
	if before == "" || after == "" || (before == StandardInput && after == StandardInput) {
		return ContractDiff{}, fmt.Errorf("%w: two capability descriptors are required", frame.ErrInvalid)
	}
	old, err := readCapability(before)
	if err != nil {
		return ContractDiff{}, fmt.Errorf("previous descriptor: %w", err)
	}
	next, err := readCapability(after)
	if err != nil {
		return ContractDiff{}, fmt.Errorf("new descriptor: %w", err)
	}
	return Compare(old, next)
}

func readCapability(source string) (*frame.Capability, error) {
	bytes, _, err := readDescriptor(source)
	if err != nil {
		return nil, err
	}
	capability, err := frame.ParseCapability(bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return capability, nil
}

// Compare judges declared value shapes from the old caller's perspective.
// Identity, admission and the behavioral meaning of a method remain separate.
func Compare(before, after *frame.Capability) (ContractDiff, error) {
	if before == nil || after == nil || before.Identity().Validate() != nil || after.Identity().Validate() != nil {
		return ContractDiff{}, frame.ErrInvalid
	}
	left, right := before.Descriptor(), after.Descriptor()
	diff := ContractDiff{Before: before.Identity().Digest(), After: after.Identity().Digest(), Compatibility: ShapeCompatible}
	if left.Reference != right.Reference {
		diff.record("", "reference", Breaking, literalEdit(left.Reference, right.Reference))
	}
	for _, original := range left.Methods {
		next, present := after.Method(original.Name)
		if !present {
			raw, _ := value.EncodeJSON(original)
			diff.record(original.Name, "method", Breaking, DiffEdit{Before: raw.Bytes()})
			continue
		}
		diff.compareMethod(original, next.Descriptor())
	}
	for _, added := range right.Methods {
		if _, present := before.Method(added.Name); !present {
			raw, _ := value.EncodeJSON(added)
			diff.record(added.Name, "method", ShapeCompatible, DiffEdit{After: raw.Bytes()})
		}
	}
	return diff, nil
}

func (d *ContractDiff) record(method, facet string, result Compatibility, edits ...DiffEdit) {
	d.Changes = append(d.Changes, ContractChange{method, facet, result, edits})
	if result == Breaking || (result == NeedsReview && d.Compatibility == ShapeCompatible) {
		d.Compatibility = result
	}
}

func literalEdit(before, after string) DiffEdit {
	left, _ := value.EncodeJSON(before)
	right, _ := value.EncodeJSON(after)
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
	a, aErr := value.ParseJSON(left)
	b, bErr := value.ParseJSON(right)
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
		path := "/" + value.PointerToken(key)
		if key != value.KeywordProperties {
			edits = append(edits, DiffEdit{path, previous, current})
			continue
		}
		oldProperties, newProperties := objectFields(previous), objectFields(current)
		for _, name := range fieldNames(oldProperties, newProperties) {
			if a, b := oldProperties[name], newProperties[name]; !sameJSON(a, b) {
				edits = append(edits, DiffEdit{path + "/" + value.PointerToken(name), a, b})
			}
		}
		if len(oldProperties) == 0 && len(newProperties) == 0 {
			edits = append(edits, DiffEdit{path, previous, current})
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
		input, inputErr := value.AdmitSchema(source)
		output, outputErr := value.AdmitSchema(destination)
		if inputErr != nil || outputErr != nil {
			return NeedsReview
		}
		conclusion := ShapeCompatible
		for _, candidate := range candidates {
			sourceErr := input.Validate(candidate)
			if value.IsSchemaMismatch(sourceErr) {
				continue
			}
			destErr := output.Validate(candidate)
			if destErr == nil {
				continue
			}
			if sourceErr == nil && value.IsSchemaMismatch(destErr) {
				return Breaking
			}
			conclusion = NeedsReview
		}
		return conclusion
	}
	// The flat fragment excludes applicators and references, whose meaning can
	// change when another schema member changes. Leave those to the reviewer.
	if source.Kind() == '{' && destination.Kind() == '{' && flatSubset(left, right) {
		return ShapeCompatible
	}
	return NeedsReview
}

func declaredValues(fields map[string]jsontext.Value) ([]jsontext.Value, bool) {
	if single := fields[value.KeywordConst]; len(single) != 0 {
		return []jsontext.Value{single}, true
	}
	var values []jsontext.Value
	if raw := fields[value.KeywordEnum]; len(raw) != 0 && json.Unmarshal(raw, &values) == nil {
		return values, true
	}
	return nil, false
}

func flatSubset(source, destination map[string]jsontext.Value) bool {
	for _, key := range fieldNames(source, destination) {
		from, to := source[key], destination[key]
		switch key {
		case value.KeywordType:
			if !sameJSON(from, to) && len(to) != 0 {
				return false
			}
		case value.KeywordRequired:
			var before, after []string
			if len(from) != 0 && json.Unmarshal(from, &before) != nil || len(to) != 0 && json.Unmarshal(to, &after) != nil {
				return false
			}
			for _, name := range after {
				if !slices.Contains(before, name) {
					return false
				}
			}
		case value.KeywordMinimum, value.KeywordExclusiveMinimum, value.KeywordMinLength, value.KeywordMinItems, value.KeywordMinProperties:
			if !boundIncludes(from, to, 1) {
				return false
			}
		case value.KeywordMaximum, value.KeywordExclusiveMaximum, value.KeywordMaxLength, value.KeywordMaxItems, value.KeywordMaxProperties:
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
