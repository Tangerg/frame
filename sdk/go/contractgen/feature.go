package contractgen

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type featureMethod struct {
	Name        string           `json:"name"`
	Kind        frame.MethodKind `json:"kind"`
	Target      string           `json:"target"`
	Description string           `json:"description"`
	Input       string           `json:"input"`
	Output      string           `json:"output"`
	Stream      string           `json:"stream,omitempty"`
}

type featureArtifacts struct {
	definitions map[string]jsontext.Value
	stringEnums map[jsontext.Pointer][]string
	methods     []featureMethod
	publication Publication
	projection  *projection
}

// schemaFile is the published JSON Schema document that method references
// address.
const schemaFile = "schema.json"

func schemaReference(definition string) string { return schemaFile + RefPrefix + definition }

// schemaRole is one schema position of a method. Its suffix qualifies the
// method's root symbol, so the frames of one method claim names as a family.
type schemaRole string

const (
	roleInput  schemaRole = "Input"
	roleOutput schemaRole = "Output"
	roleChunk  schemaRole = "Chunk"
)

var schemaRoles = []schemaRole{roleInput, roleOutput, roleChunk}

func (r schemaRole) definition(root string) string { return root + string(r) }

// schema returns the schema in this role; an absent chunk schema is empty.
func (r schemaRole) schema(descriptor frame.MethodDescriptor) jsontext.Value {
	switch r {
	case roleInput:
		return descriptor.Input
	case roleOutput:
		return descriptor.Output
	default:
		return descriptor.Stream
	}
}

// Local definition names identify nodes only within their original schema role.
// Equal spellings or bodies cannot establish identity across reference scopes.
type schemaDefinition struct {
	root string
	name string
}

func (d schemaDefinition) compare(other schemaDefinition) int {
	return cmp.Or(strings.Compare(d.root, other.root), strings.Compare(d.name, other.name))
}

func buildFeature(data []byte, decode func([]byte) (Publication, error)) (*featureArtifacts, error) {
	if decode == nil {
		decode = portablePublication
	}
	publication, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("%w: capability: %w", frame.ErrInvalid, err)
	}
	if !publication.Service.Valid() || publication.Descriptor.Validate() != nil || publication.Identity.Validate() != nil {
		return nil, fmt.Errorf("%w: a publication requires its method service, descriptor and identity", frame.ErrInvalid)
	}
	if _, reserved := publication.Metadata["contract"]; reserved {
		return nil, fmt.Errorf("%w: contract metadata is derived from the published identity", frame.ErrInvalid)
	}
	artifacts, err := projectMethods(publication.Service)
	if err != nil {
		return nil, err
	}
	artifacts.publication = publication
	return artifacts, nil
}

func projectMethods(service frame.Capability) (*featureArtifacts, error) {
	descriptors := service.Descriptor().Methods
	artifacts := &featureArtifacts{definitions: make(map[string]jsontext.Value), stringEnums: make(map[jsontext.Pointer][]string)}
	roots, renamed, err := featureNames(descriptors)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range descriptors {
		root := roots[descriptor.Name]
		method := featureMethod{Name: descriptor.Name, Kind: descriptor.Kind, Target: descriptor.Target, Description: descriptor.Description, Input: schemaReference(roleInput.definition(root)), Output: schemaReference(roleOutput.definition(root))}
		if len(descriptor.Stream) != 0 {
			method.Stream = schemaReference(roleChunk.definition(root))
		}
		for _, role := range schemaRoles {
			if raw := role.schema(descriptor); len(raw) != 0 {
				if err := artifacts.addSchema(role.definition(root), raw, renamed); err != nil {
					return nil, err
				}
			}
		}
		artifacts.methods = append(artifacts.methods, method)
	}
	artifacts.projection, err = newProjection(artifacts.definitions)
	if err != nil {
		return nil, err
	}
	for pointer, members := range artifacts.stringEnums {
		node := artifacts.projection.paths[pointer]
		if node == nil {
			return nil, fmt.Errorf("contractgen: enum schema missing at %q", pointer)
		}
		node.stringValues = members
	}
	return artifacts, nil
}

// TypeScriptDeclarations projects an admitted service for hosts that publish
// the descriptor themselves. It emits no runtime copy of the service identity.
func TypeScriptDeclarations(service frame.Capability) ([]byte, error) {
	if !service.Valid() {
		return nil, fmt.Errorf("%w: an admitted service is required", frame.ErrInvalid)
	}
	artifacts, err := projectMethods(service)
	if err != nil {
		return nil, err
	}
	return []byte(artifacts.typeScriptDeclarations("the published schemas")), nil
}

func (f *featureArtifacts) typeScriptDeclarations(schemaSource string) string {
	emitter := newTypeScript(f.projection)
	var declarations strings.Builder
	for _, node := range f.projection.declarations {
		declarations.WriteString(emitter.Definition(emitter.names[node], node))
	}
	var output strings.Builder
	line := func(format string, values ...any) { fmt.Fprintf(&output, format+"\n", values...) }
	line("// Code generated by Frame contractgen from the published capability descriptor. DO NOT EDIT.")
	line("// Numeric and cross-field constraints remain in %s and the business owner.", schemaSource)
	if emitter.usesNumber {
		line("import type { %s } from \"@frame/sdk/json\";", typeScriptNumber)
	}
	line("")
	output.WriteString(declarations.String())
	typeName := func(reference string) string {
		return emitter.names[f.projection.paths[jsontext.Pointer(strings.TrimPrefix(reference, schemaFile+"#"))]]
	}
	line("export interface %s {", methodInputs)
	for _, method := range f.methods {
		line("  %s: %s;", tsliteral.String(method.Name), typeName(method.Input))
	}
	line("}")
	line("export interface %s {", methodOutputs)
	for _, method := range f.methods {
		line("  %s: %s;", tsliteral.String(method.Name), typeName(method.Output))
	}
	line("}")
	if slices.ContainsFunc(f.methods, func(method featureMethod) bool { return method.Stream != "" }) {
		line("export interface %s {", methodChunks)
		for _, method := range f.methods {
			if method.Stream != "" {
				line("  %s: %s;", tsliteral.String(method.Name), typeName(method.Stream))
			}
		}
		line("}")
	}
	return output.String()
}

func (f *featureArtifacts) renderTypeScript() string {
	var output strings.Builder
	output.WriteString(f.typeScriptDeclarations(schemaFile))
	line := func(format string, values ...any) { fmt.Fprintf(&output, format+"\n", values...) }
	line("export const %s = {", methodsConstant)
	for _, method := range f.methods {
		stream := ""
		if method.Stream != "" {
			stream = ", streaming: true"
		}
		line("  %s: { kind: %s, target: %s%s },", tsliteral.ComputedKey(method.Name), tsliteral.String(string(method.Kind)), tsliteral.String(method.Target), stream)
	}
	line("} as const;")
	metadata := lo.Map(slices.Sorted(maps.Keys(f.publication.Metadata)), func(key string, _ int) string {
		return tsliteral.ComputedKey(key) + ": " + tsliteral.String(f.publication.Metadata[key])
	})
	identity := f.publication.Identity
	metadata = append(metadata, "contract: "+tsliteral.String(identity.Digest().String()))
	line("export const %s = { %s } as const;", capabilityConstant, strings.Join(metadata, ", "))
	line("export const %s = %s;", capabilityJSONConstant, tsliteral.String(identity.String()))
	return output.String()
}

func scopedDefinitions(descriptors []frame.MethodDescriptor, roots map[string]string) (map[schemaDefinition]jsontext.Value, error) {
	definitions := make(map[schemaDefinition]jsontext.Value)
	for _, descriptor := range descriptors {
		root := roots[descriptor.Name]
		for _, role := range schemaRoles {
			raw := role.schema(descriptor)
			if len(raw) == 0 || booleanSchema(raw) {
				continue
			}
			var document struct {
				Defs map[string]jsontext.Value `json:"$defs"`
			}
			if err := json.Unmarshal(raw, &document); err != nil {
				return nil, err
			}
			for name, body := range document.Defs {
				definitions[schemaDefinition{root: role.definition(root), name: name}] = body
			}
		}
	}
	return definitions, nil
}

// The admitted capability supplies its methods in canonical name order.
func featureNames(descriptors []frame.MethodDescriptor) (map[string]string, map[schemaDefinition]string, error) {
	roots := make(map[string]string, len(descriptors))
	suffixes := lo.Map(schemaRoles, func(role schemaRole, _ int) string { return string(role) })
	symbols := newSymbolTable()
	for _, descriptor := range descriptors {
		root := goFeatureIdentifier(descriptor.Name[strings.LastIndex(descriptor.Name, "/")+1:])
		roots[descriptor.Name] = symbols.claimFamily(root, suffixes...)
	}
	keys, err := scopedDefinitions(descriptors, roots)
	if err != nil {
		return nil, nil, err
	}
	owners, err := definitionOwners(keys)
	if err != nil {
		return nil, nil, err
	}
	sharing := make(map[string]int, len(keys))
	qualified := make(map[string]int, len(keys))
	for key, owner := range owners {
		if owner == key {
			sharing[labelTypeName(key.name)]++
			qualified[key.name]++
		}
	}
	renamed := make(map[schemaDefinition]string, len(keys))
	for _, key := range slices.SortedFunc(maps.Keys(keys), schemaDefinition.compare) {
		if owners[key] != key {
			continue
		}
		label := key.name
		name := goFeatureIdentifier(labelTypeName(label))
		if sharing[labelTypeName(label)] > 1 {
			name = goFeatureIdentifier(label)
		}
		if qualified[label] > 1 {
			name = key.root + name
		}
		renamed[key] = symbols.claim(name)
	}
	for key, owner := range owners {
		renamed[key] = renamed[owner]
	}
	return roots, renamed, nil
}

// An unexported encoding with one referring definition belongs to that
// definition's ultimate owner. Resolve ownership before allocating symbols so
// an intermediate alias cannot acquire a name through map iteration order.
func definitionOwners(definitions map[schemaDefinition]jsontext.Value) (map[schemaDefinition]schemaDefinition, error) {
	encodedBy := make(map[schemaDefinition][]schemaDefinition)
	for key, body := range definitions {
		name, referenced, err := pureDefinitionReference(body)
		if err != nil {
			return nil, err
		}
		if referenced {
			target := schemaDefinition{root: key.root, name: name}
			encodedBy[target] = append(encodedBy[target], key)
		}
	}
	parents := make(map[schemaDefinition]schemaDefinition)
	for target, encoders := range encodedBy {
		initial, _ := utf8.DecodeRuneInString(labelTypeName(target.name))
		if len(encoders) == 1 && definitions[target] != nil && unicode.IsLower(initial) {
			parents[target] = encoders[0]
		}
	}
	owners := make(map[schemaDefinition]schemaDefinition, len(definitions))
	active := make(map[schemaDefinition]bool)
	var resolve func(schemaDefinition) (schemaDefinition, error)
	resolve = func(key schemaDefinition) (schemaDefinition, error) {
		if owner, resolved := owners[key]; resolved {
			return owner, nil
		}
		if active[key] {
			return schemaDefinition{}, fmt.Errorf("contractgen: definition ownership cycle at %q in %s", key.name, key.root)
		}
		active[key] = true
		owner := key
		if parent, exists := parents[key]; exists {
			var err error
			owner, err = resolve(parent)
			if err != nil {
				return schemaDefinition{}, err
			}
		}
		delete(active, key)
		owners[key] = owner
		return owner, nil
	}
	for _, key := range slices.SortedFunc(maps.Keys(definitions), schemaDefinition.compare) {
		if _, err := resolve(key); err != nil {
			return nil, err
		}
	}
	return owners, nil
}

func pureDefinitionReference(raw jsontext.Value) (string, bool, error) {
	if raw.Kind() != '{' {
		return "", false, nil
	}
	var schema map[string]jsontext.Value
	if err := json.Unmarshal(raw, &schema); err != nil {
		return "", false, err
	}
	if len(schema) != 1 || len(schema[framevalue.KeywordRef]) == 0 {
		return "", false, nil
	}
	var ref string
	if err := json.Unmarshal(schema[framevalue.KeywordRef], &ref); err != nil {
		return "", false, err
	}
	path, err := framevalue.ParseSchemaReference(ref)
	if err != nil {
		return "", false, err
	}
	if path.Parent() == definitionsPath {
		return path.LastToken(), true, nil
	}
	return "", false, nil
}

func (f *featureArtifacts) addSchema(root string, raw jsontext.Value, names map[schemaDefinition]string) error {
	canonical, err := framevalue.ParseJSON(raw)
	if err != nil {
		return err
	}
	raw = canonical.Bytes()
	if booleanSchema(raw) {
		f.definitions[root] = raw
		return nil
	}
	enumerations, err := framevalue.ProjectStringEnums(raw)
	if err != nil {
		return err
	}
	document, definitions, err := detachDefinitions(raw)
	if err != nil {
		return err
	}
	renamed := lo.MapValues(definitions, func(_ jsontext.Value, name string) string { return names[schemaDefinition{root: root, name: name}] })
	scope := definitionScope{renamed: renamed, root: root}
	projected, err := scope.definitions(definitions)
	if err != nil {
		return err
	}
	body, err := json.Marshal(document, json.Deterministic(true))
	if err != nil {
		return err
	}
	updated, err := scope.schema(body)
	if err != nil {
		return err
	}
	// An expanded root can share its named definition only if references to its
	// original descendants move with it. A $ref is not a JSON Pointer path alias.
	var matching []string
	for name, body := range projected {
		if string(body) == string(updated) {
			matching = append(matching, name)
		}
	}
	if len(matching) == 1 {
		scope.root = matching[0]
		projected, err = scope.definitions(definitions)
		if err != nil {
			return err
		}
		updated, err = json.Marshal(map[string]string{framevalue.KeywordRef: RefPrefix + matching[0]})
		if err != nil {
			return err
		}
	}
	if err := f.recordEnums(enumerations, scope); err != nil {
		return err
	}
	if err := f.recordDefinitions(projected); err != nil {
		return err
	}
	f.definitions[root] = updated
	return nil
}

// Several roots may project one shared definition or enum; they must agree on
// it exactly, never let the last root replace an earlier projection.
func (f *featureArtifacts) recordEnums(enumerations []framevalue.StringEnumeration, scope definitionScope) error {
	for _, enumeration := range enumerations {
		pointer, err := scope.pointer(enumeration.Pointer)
		if err != nil {
			return err
		}
		if previous, exists := f.stringEnums[pointer]; exists && !slices.Equal(previous, enumeration.Values) {
			return fmt.Errorf("contractgen: enum schema %q has competing projections", pointer)
		}
		f.stringEnums[pointer] = enumeration.Values
	}
	return nil
}

func (f *featureArtifacts) recordDefinitions(projected map[string]jsontext.Value) error {
	for name, body := range projected {
		if previous, exists := f.definitions[name]; exists && string(previous) != string(body) {
			return fmt.Errorf("contractgen: definition %q has competing schemas", name)
		}
		f.definitions[name] = body
	}
	return nil
}

// detachDefinitions splits a schema object into its body and its local
// definitions. The dialect declaration is dropped because schema.json owns it.
func detachDefinitions(raw jsontext.Value) (map[string]jsontext.Value, map[string]jsontext.Value, error) {
	var document map[string]jsontext.Value
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, nil, err
	}
	var definitions map[string]jsontext.Value
	if defs := document[framevalue.KeywordDefs]; len(defs) != 0 {
		if err := json.Unmarshal(defs, &definitions); err != nil {
			return nil, nil, err
		}
	}
	delete(document, framevalue.KeywordDefs)
	delete(document, framevalue.KeywordSchema)
	return document, definitions, nil
}

// definitionScope moves one schema root into the feature namespace: renamed
// maps each local definition to its feature symbol, and root names the
// definition the document's own body becomes.
type definitionScope struct {
	renamed map[string]string
	root    string
}

func (s definitionScope) definitions(local map[string]jsontext.Value) (map[string]jsontext.Value, error) {
	projected := make(map[string]jsontext.Value, len(local))
	for name, body := range local {
		updated, err := s.schema(body)
		if err != nil {
			return nil, err
		}
		target := s.renamed[name]
		if string(updated) == `{"$ref":"`+RefPrefix+target+`"}` {
			continue
		}
		if previous, exists := projected[target]; exists && string(previous) != string(updated) {
			return nil, fmt.Errorf("contractgen: definition %q has competing schemas", name)
		}
		projected[target] = updated
	}
	return projected, nil
}

func (s definitionScope) schema(raw jsontext.Value) (jsontext.Value, error) {
	if booleanSchema(raw) {
		return raw, nil
	}
	var node map[string]jsontext.Value
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	if reference := node[framevalue.KeywordRef]; len(reference) != 0 {
		updated, err := s.reference(reference)
		if err != nil {
			return nil, err
		}
		node[framevalue.KeywordRef] = updated
	}
	for key, child := range node {
		keyword, _ := framevalue.LookupSchemaKeyword(key)
		updated, err := s.children(child, keyword.Children)
		if err != nil {
			return nil, err
		}
		node[key] = updated
	}
	return json.Marshal(node, json.Deterministic(true))
}

func (s definitionScope) reference(encoded jsontext.Value) (jsontext.Value, error) {
	var ref string
	if err := json.Unmarshal(encoded, &ref); err != nil {
		return nil, err
	}
	path, err := framevalue.ParseSchemaReference(ref)
	if err != nil {
		return nil, err
	}
	pointer, err := s.pointer(path)
	if err != nil {
		return nil, err
	}
	fragment := url.URL{Fragment: string(pointer)}
	return json.Marshal(fragment.String())
}

func (s definitionScope) pointer(pointer jsontext.Pointer) (jsontext.Pointer, error) {
	if !definitionsPath.Contains(pointer) || pointer == definitionsPath {
		return definitionsPath.AppendToken(s.root) + pointer, nil
	}
	// Only the original definition name moves. The remaining pointer
	// already addresses a descendant with the correct escaping.
	original := pointer
	for original.Parent() != definitionsPath {
		original = original.Parent()
	}
	renamed := s.renamed[original.LastToken()]
	if renamed == "" {
		return "", fmt.Errorf("contractgen: unknown definition %q", original.LastToken())
	}
	return definitionsPath.AppendToken(renamed) + pointer[len(original):], nil
}

func (s definitionScope) children(raw jsontext.Value, children framevalue.SchemaChildren) (jsontext.Value, error) {
	switch children {
	case framevalue.SchemaChildrenMap:
		var values map[string]jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, err
		}
		for name, child := range values {
			updated, err := s.schema(child)
			if err != nil {
				return nil, err
			}
			values[name] = updated
		}
		return json.Marshal(values, json.Deterministic(true))
	case framevalue.SchemaChildrenArray:
		var values []jsontext.Value
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, err
		}
		for index, child := range values {
			updated, err := s.schema(child)
			if err != nil {
				return nil, err
			}
			values[index] = updated
		}
		return json.Marshal(values)
	case framevalue.SchemaChildrenSchema:
		return s.schema(raw)
	default:
		return raw, nil
	}
}

func (f *featureArtifacts) reference() string {
	var reference strings.Builder
	reference.WriteString("# Feature operations\n\nGenerated from the feature's Go-owned method contracts.\n\n| Method | Kind | Target | Description |\n| --- | --- | --- | --- |\n")
	for _, method := range f.methods {
		description := strings.NewReplacer("|", "\\|", "\n", " ", "\r", " ").Replace(method.Description)
		if method.Stream != "" {
			description += " Stream chunks: " + method.Stream + "; final result: " + method.Output + "."
		}
		fmt.Fprintf(&reference, "| `%s` | %s | %s | %s |\n", method.Name, method.Kind, method.Target, description)
	}
	fmt.Fprintf(&reference, "\nCapability `%s` exposes the declared methods. The published contract digest is `%s`.\n\n`capability.generated.json` preserves the published descriptor. `schema.json` and the method references are presentation projections.\n", f.publication.Service.Reference(), f.publication.Identity.Digest())
	return reference.String()
}
