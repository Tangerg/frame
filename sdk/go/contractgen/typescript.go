package contractgen

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Tangerg/frame/internal/tsliteral"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const (
	typeScriptNumber       = "JSONNumber"
	typeScriptArray        = "Array"
	typeScriptRecord       = "Record"
	methodInputs           = "MethodInputs"
	methodOutputs          = "MethodOutputs"
	methodChunks           = "MethodChunks"
	methodsConstant        = "METHODS"
	capabilityConstant     = "CAPABILITY"
	capabilityJSONConstant = "CAPABILITY_JSON"
)

type typeScript struct {
	names      map[*projectionNode]string
	usesNumber bool
}

func newTypeScript(graph *projection) *typeScript {
	symbols := newSymbolTable(typeScriptNumber, typeScriptArray, typeScriptRecord, methodInputs, methodOutputs, methodChunks, methodsConstant, capabilityConstant, capabilityJSONConstant)
	emitter := &typeScript{names: make(map[*projectionNode]string, len(graph.declarations))}
	for _, node := range graph.declarations {
		emitter.names[node] = symbols.claim(node.definitionName)
	}
	return emitter
}

func (t *typeScript) numberType() string {
	t.usesNumber = true
	return typeScriptNumber
}

func (t *typeScript) Definition(name string, node *projectionNode) string {
	if node.kind == framevalue.SchemaTypeObject && !node.object.impossible() && node.reference == nil && len(node.allOf) == 0 && len(node.anyOf) == 0 && len(node.literals) == 0 && node.object.openness == objectClosed && !node.object.patterns && len(node.object.properties) > 0 {
		var out strings.Builder
		fmt.Fprintf(&out, "export interface %s {\n", name)
		for _, name := range t.propertyNames(node) {
			fmt.Fprintf(&out, "  %s%s: %s;\n", tsliteral.PropertyKey(name), node.optionalMark(name), t.propertyType(node, name))
		}
		out.WriteString("}\n\n")
		return out.String()
	}
	return fmt.Sprintf("export type %s = %s;\n\n", name, t.TypeOf(node))
}

func (t *typeScript) TypeOf(node *projectionNode) string { return t.expression(node, "") }

func (t *typeScript) expression(node *projectionNode, inherited framevalue.SchemaType) string {
	if node == nil {
		return tsUnknown
	}
	if node.forbidden {
		return tsNever
	}
	if node.kind == framevalue.SchemaTypeString && node.stringValues != nil {
		return unionOf(tsliteral.Strings(node.stringValues))
	}
	if len(node.kinds) > 0 {
		branches := make([]string, len(node.kinds))
		for i, kind := range node.kinds {
			member := *node
			member.kind = kind
			member.kinds = nil
			branches[i] = t.expression(&member, inherited)
		}
		return unionOf(branches)
	}
	kind, contextKind := node.contextualKind(inherited)
	var parts []string
	if node.referencePath != "" {
		name := t.names[node.reference]
		parts = append(parts, name)
	}
	if len(node.literals) > 0 {
		parts = append(parts, unionOf(lo.Map(node.literals, func(value jsontext.Value, _ int) string { return t.literalType(value) })))
	}
	parts = append(parts, t.keyword(kind, contextKind, node))
	expression := func(child *projectionNode, _ int) string { return t.expression(child, contextKind) }
	parts = append(parts, lo.Map(node.allOf, expression)...)
	if len(node.anyOf) > 0 {
		parts = append(parts, unionOf(lo.Map(node.anyOf, expression)))
	}
	return intersectionOf(parts)
}

func (t *typeScript) propertyNames(node *projectionNode) []string {
	names := lo.Union(slices.Collect(maps.Keys(node.object.properties)), node.object.required)
	slices.Sort(names)
	return names
}

func (t *typeScript) keyword(kind, contextKind framevalue.SchemaType, node *projectionNode) string {
	switch kind {
	case framevalue.SchemaTypeString:
		return "string"
	case framevalue.SchemaTypeInteger, framevalue.SchemaTypeNumber:
		return t.numberType()
	case framevalue.SchemaTypeBoolean:
		return "boolean"
	case framevalue.SchemaTypeNull:
		return "null"
	case framevalue.SchemaTypeArray:
		// Generic array syntax owns its grouping even for unions and intersections.
		return typeScriptArray + "<" + t.TypeOf(node.items) + ">"
	case framevalue.SchemaTypeObject:
		return t.object(node)
	default:
		if contextKind != "" {
			return tsUnknown
		}
		var parts []string
		// Applicator keywords constrain only their instance kind. A nullable or
		// unresolved reference must retain both that constraint and the other kinds.
		if node.object.constrained() {
			parts = append(parts, unionOf([]string{"string", t.numberType(), "boolean", "null", typeScriptArray + "<unknown>", t.object(node)}))
		}
		if node.items != nil {
			parts = append(parts, unionOf([]string{"string", t.numberType(), "boolean", "null", typeScriptRecord + "<string, unknown>", typeScriptArray + "<" + t.TypeOf(node.items) + ">"}))
		}
		return intersectionOf(parts)
	}
}

func (t *typeScript) object(node *projectionNode) string {
	if node.object.impossible() {
		return tsNever
	}
	names := t.propertyNames(node)
	fields := lo.Map(names, func(name string, _ int) string {
		return fmt.Sprintf("%s%s: %s", tsliteral.PropertyKey(name), node.optionalMark(name), t.propertyType(node, name))
	})
	object := "{ " + strings.Join(fields, "; ") + " }"
	switch {
	case node.object.patterns || node.object.openness == objectOpen:
		if len(fields) == 0 {
			return typeScriptRecord + "<string, unknown>"
		}
		return object + " & " + typeScriptRecord + "<string, unknown>"
	case node.object.openness == objectTyped:
		members := append([]string{t.TypeOf(node.object.additional)}, lo.Map(names, func(name string, _ int) string { return t.propertyType(node, name) })...)
		index := typeScriptRecord + "<string, " + unionOf(members) + ">"
		if len(fields) == 0 {
			return index
		}
		return object + " & " + index
	default:
		if len(fields) == 0 {
			return typeScriptRecord + "<string, never>"
		}
		return object
	}
}

func (t *typeScript) propertyType(node *projectionNode, name string) string {
	typ := t.TypeOf(node.object.property(name))
	// A required constraint can narrow an optional field declared in another
	// branch. Intersecting it with unknown would leave undefined in the type.
	if typ == tsUnknown && node.required(name) {
		return "{} | null"
	}
	return typ
}

func (n *projectionNode) optionalMark(name string) string {
	if n.required(name) {
		return ""
	}
	return "?"
}

func (t *typeScript) literalType(raw jsontext.Value) string {
	switch raw.Kind() {
	case '0':
		return t.numberType()
	case '[':
		var values []jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			panic(err)
		}
		return "[" + strings.Join(lo.Map(values, func(value jsontext.Value, _ int) string { return t.literalType(value) }), ", ") + "]"
	case '{':
		var values map[string]jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			panic(err)
		}
		fields := lo.Map(slices.Sorted(maps.Keys(values)), func(name string, _ int) string {
			return tsliteral.PropertyKey(name) + ": " + t.literalType(values[name])
		})
		return "{ " + strings.Join(fields, "; ") + " }"
	default:
		return string(raw)
	}
}

// The TypeScript top and bottom types absorb or vanish in unions and
// intersections.
const (
	tsUnknown = "unknown"
	tsNever   = "never"
)

func unionOf(parts []string) string {
	var members []string
	for _, part := range parts {
		if part == tsUnknown {
			return tsUnknown
		}
		if part != tsNever && !slices.Contains(members, part) {
			members = append(members, part)
		}
	}
	if len(members) == 0 {
		return tsNever
	}
	return strings.Join(members, " | ")
}
func intersectionOf(parts []string) string {
	var members []string
	for _, part := range parts {
		if part == tsNever {
			return tsNever
		}
		if part == tsUnknown || slices.Contains(members, part) {
			continue
		}
		members = append(members, part)
	}
	if len(members) == 0 {
		return tsUnknown
	}
	if len(members) == 1 {
		return members[0]
	}
	for i, member := range members {
		members[i] = "(" + member + ")"
	}
	return strings.Join(members, " & ")
}
