package value

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Schema owns the portable profile and its format predicates. One compiler
// executes those predicates together with the remaining JSON Schema semantics.
type Schema struct {
	compiled *jsonschema.Schema
	work     []int
	unique   bool
	accept   func(jsontext.Value) bool
}

func AdmitSchema(raw []byte) (Schema, error) {
	document, err := newSchemaDocument(raw)
	if err != nil {
		return Schema{}, err
	}
	if err := document.compileNumericItems(); err != nil {
		return Schema{}, err
	}
	work, _ := document.work(document.graph.limits.MaxJSONDepth)
	return Schema{
		compiled: document.root,
		work:     work,
		unique:   document.graph.unique(),
		accept:   document.directMatch(),
	}, nil
}

type schemaDocument struct {
	graph    schemaGraph
	order    []int
	compiler *jsonschema.Compiler
	root     *jsonschema.Schema
	rootType SchemaType
}

func newSchemaDocument(raw []byte) (*schemaDocument, error) {
	if err := CheckDescriptor(raw); err != nil {
		return nil, err
	}
	value, err := decodeBoundedJSON(raw)
	if err != nil {
		return nil, err
	}
	document := &schemaDocument{graph: schemaGraph{limits: PortableLimits(), paths: make(map[jsontext.Pointer]int), patterns: make(map[string]*regexp.Regexp)}}
	if _, err := document.graph.visit(value, ""); err != nil {
		return nil, err
	}
	if err := document.graph.resolveReferences(); err != nil {
		return nil, err
	}
	document.order, err = document.graph.expansionOrder()
	if err != nil {
		return nil, err
	}
	document.compiler, err = newSchemaCompiler(value, document.graph.patterns)
	if err != nil {
		return nil, err
	}
	document.root, err = document.schemaAt("")
	if err != nil {
		return nil, err
	}
	document.rootType = simpleType(value)
	return document, nil
}

const schemaResourceURL = "urn:frame:portable-schema"

func (d *schemaDocument) schemaAt(pointer jsontext.Pointer) (*jsonschema.Schema, error) {
	location := schemaResourceURL
	if pointer != "" {
		location += (&url.URL{Fragment: string(pointer)}).String()
	} else if d.root != nil {
		return d.root, nil
	}
	schema, err := d.compiler.Compile(location)
	if err != nil {
		// Metaschema diagnostics can hold pointers into shared validator rules.
		return nil, fmt.Errorf("portable: compile schema: %v", err)
	}
	return schema, nil
}

// The compiler enforces exactly the patterns admission compiled: the meta-schema
// regex check and the pattern keywords reuse them instead of compiling again.
// The profile admits no regex format, so instances never reach this engine.
func newSchemaCompiler(document any, patterns map[string]*regexp.Regexp) (*jsonschema.Compiler, error) {
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(nil)
	compiler.UseRegexpEngine(func(pattern string) (jsonschema.Regexp, error) {
		if expression := patterns[pattern]; expression != nil {
			return expression, nil
		}
		return nil, fmt.Errorf("portable: pattern %q was not admitted", pattern)
	})
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	for _, predicate := range formatPredicates() {
		compiler.RegisterFormat(&jsonschema.Format{Name: predicate.name, Validate: predicate.validate})
	}
	if err := compiler.AddResource(schemaResourceURL, document); err != nil {
		return nil, fmt.Errorf("portable: schema resource: %w", err)
	}
	return compiler, nil
}

func (kind SchemaType) numeric() bool {
	return kind == SchemaTypeNumber || kind == SchemaTypeInteger
}

// A type and optional numeric bounds must account for every assertion.
func simpleType(document any) SchemaType {
	object, _ := document.(map[string]any)
	name, _ := object[KeywordType].(string)
	kind := SchemaType(name)
	for key := range object {
		switch key {
		case KeywordSchema, KeywordType:
		case KeywordMinimum, KeywordMaximum, KeywordExclusiveMinimum, KeywordExclusiveMaximum:
			if !kind.numeric() {
				return ""
			}
		default:
			return ""
		}
	}
	return kind
}

// Only positive matches can avoid a decoded tree. The schema engine still
// owns precise boundary comparisons and rejection diagnostics.
func (d *schemaDocument) directMatch() func(jsontext.Value) bool {
	if d.root.Bool != nil && *d.root.Bool {
		return func(jsontext.Value) bool { return true }
	}
	switch d.rootType {
	case SchemaTypeNull:
		return func(v jsontext.Value) bool { return v.Kind() == 'n' }
	case SchemaTypeBoolean:
		return func(v jsontext.Value) bool { return v.Kind() == 't' || v.Kind() == 'f' }
	case SchemaTypeString:
		return func(v jsontext.Value) bool { return v.Kind() == '"' }
	case SchemaTypeArray:
		return func(v jsontext.Value) bool { return v.Kind() == '[' }
	case SchemaTypeObject:
		return func(v jsontext.Value) bool { return v.Kind() == '{' }
	case SchemaTypeNumber, SchemaTypeInteger:
		bounds := interval(d.root, d.rootType)
		return func(v jsontext.Value) bool { return v.Kind() == '0' && bounds.inside(json.Number(bytes.TrimSpace(v))) }
	}
	return nil
}

func (s Schema) validate(raw []byte) error {
	if s.compiled == nil || len(s.work) == 0 {
		return errors.New("portable: schema is not admitted")
	}
	size, err := checkJSON(raw, valueBudget())
	if err != nil {
		return err
	}
	if s.unique && size.equality > PortableLimits().MaxEqualityWork {
		return NewLimitError("schema equality work", PortableLimits().MaxEqualityWork)
	}
	// The precomputed bound explores every schema branch, independently of its
	// predicate. Object names also count because propertyNames can validate them.
	maximum := PortableLimits().MaxValidationWork
	if s.work[size.depth] > maximum/(size.nodes+size.keys) {
		return NewLimitError("schema validation work", maximum)
	}
	if s.accept != nil && s.accept(raw) {
		return nil
	}
	value, err := decodeBoundedJSON(raw)
	if err != nil {
		return err
	}
	return s.compiled.Validate(value)
}

// The engine's diagnostics can refer directly to mutable bounds and enum values.
type schemaMismatch string

func (e schemaMismatch) Error() string { return string(e) }

// ValidateJSON checks a document that is already admitted.
func (s Schema) ValidateJSON(document JSON) error {
	if err := document.Validate(); err != nil {
		return err
	}
	return s.Validate(document.view())
}

func (s Schema) Validate(raw []byte) error {
	err := s.validate(raw)
	if rejectedBySchema(err) {
		return schemaMismatch(err.Error())
	}
	return err
}

// Matches answers membership without formatting rejection diagnostics.
// Invalid JSON and exhausted budgets cannot establish a verdict.
func (s Schema) Matches(raw []byte) (bool, error) {
	err := s.validate(raw)
	if rejectedBySchema(err) {
		return false, nil
	}
	return err == nil, err
}

func rejectedBySchema(err error) bool {
	_, rejected := errors.AsType[*jsonschema.ValidationError](err)
	return rejected
}

// IsSchemaMismatch reports whether validation established that the value
// violates its schema. Malformed JSON and profile limits are separate errors.
func IsSchemaMismatch(err error) bool {
	_, rejected := errors.AsType[schemaMismatch](err)
	return rejected
}

type schemaNode struct {
	same, descend []int
	local         int
	unique        bool
	stringOnly    bool
	itemType      SchemaType
}

type schemaReference struct {
	source int
	path   jsontext.Pointer
}

type schemaVisitState uint8

const (
	schemaUnvisited schemaVisitState = iota
	schemaVisiting
	schemaVisited
)

// schemaGraph counts possible schema traversal, not predicates or verdicts.
// A property/item edge (descend) consumes instance depth; a ref/composition
// edge (same) does not. Only cycles of the latter are forbidden, preserving
// structural recursion.
type schemaGraph struct {
	limits     PortableProfileLimits
	nodes      []schemaNode
	paths      map[jsontext.Pointer]int
	references []schemaReference
	patterns   map[string]*regexp.Regexp
}

func (g *schemaGraph) visit(value any, path jsontext.Pointer) (int, error) {
	index := len(g.nodes)
	g.nodes = append(g.nodes, schemaNode{local: 1})
	g.paths[path] = index
	if _, ok := value.(bool); ok {
		return index, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return 0, errors.New("portable: schema must be an object or boolean")
	}
	kind, _ := object[KeywordType].(string)
	g.nodes[index].stringOnly = kind == string(SchemaTypeString)
	g.nodes[index].itemType = simpleType(object[KeywordItems])
	for key, field := range object {
		if err := g.visitKeyword(index, key, field, path.AppendToken(key)); err != nil {
			return 0, err
		}
	}
	return index, nil
}

func (g *schemaGraph) visitKeyword(index int, key string, field any, path jsontext.Pointer) error {
	keyword, supported := LookupSchemaKeyword(key)
	if !supported {
		return fmt.Errorf("portable: unsupported schema keyword %q", key)
	}
	switch keyword.Children {
	case SchemaChildrenMap:
		return g.visitMap(index, key, field, path, keyword.Edge)
	case SchemaChildrenSchema:
		return g.visitChild(index, field, path, keyword.Edge)
	case SchemaChildrenArray:
		return g.visitComposition(index, field, path, keyword.Edge)
	}
	if keyword.Value == SchemaValueSize {
		return g.sizeConstraint(key, field)
	}
	switch key {
	case KeywordRef:
		return g.reference(index, field)
	case KeywordSchema:
		if field != SchemaDialect {
			return errors.New("portable: unsupported schema dialect")
		}
	case KeywordPattern:
		pattern, ok := field.(string)
		if !ok {
			return errors.New("portable: schema pattern must be a string")
		}
		return g.admitPattern(pattern)
	case KeywordFormat:
		return checkFormat(field)
	case KeywordEnum:
		return g.enum(index, field)
	case KeywordConst:
		g.nodes[index].local += int(equalityWeight(field))
	case KeywordUniqueItems:
		g.nodes[index].unique, _ = field.(bool)
	}
	return nil
}

func (g *schemaGraph) admitPattern(pattern string) error {
	if _, admitted := g.patterns[pattern]; admitted {
		return nil
	}
	expression, err := compilePattern(pattern)
	if err != nil {
		return err
	}
	g.patterns[pattern] = expression
	return nil
}

func (g *schemaGraph) sizeConstraint(key string, field any) error {
	number, ok := field.(json.Number)
	if !ok {
		return fmt.Errorf("portable: %s must be a nonnegative integer", key)
	}
	size, ok := new(big.Rat).SetString(number.String())
	if !ok || !size.IsInt() || size.Sign() < 0 || !size.Num().IsInt64() || size.Num().Int64() > g.limits.MaxSizeConstraint {
		return fmt.Errorf("portable: %s must be an integer between 0 and %d", key, g.limits.MaxSizeConstraint)
	}
	return nil
}

func (g *schemaGraph) visitChild(index int, field any, path jsontext.Pointer, edge SchemaEdge) error {
	child, err := g.visit(field, path)
	if err != nil {
		return err
	}
	switch edge {
	case SchemaEdgeDescend:
		g.nodes[index].descend = append(g.nodes[index].descend, child)
	case SchemaEdgeSame:
		g.nodes[index].same = append(g.nodes[index].same, child)
	}
	return nil
}

func (g *schemaGraph) visitComposition(index int, field any, path jsontext.Pointer, edge SchemaEdge) error {
	children, ok := field.([]any)
	if !ok || len(children) == 0 {
		return errors.New("portable: schema composition requires a nonempty array")
	}
	for n, child := range children {
		if err := g.visitChild(index, child, path.AppendToken(strconv.Itoa(n)), edge); err != nil {
			return err
		}
	}
	return nil
}

func (g *schemaGraph) enum(index int, field any) error {
	values, ok := field.([]any)
	if !ok || len(values) == 0 {
		return errors.New("portable: enum requires a nonempty array")
	}
	weight := equalityWeight(field) - 1
	if equalityCost(0, len(values)-1, weight) > g.limits.MaxEqualityWork {
		return NewLimitError("schema equality work", g.limits.MaxEqualityWork)
	}
	g.nodes[index].local += int(weight)
	return nil
}

// ParseSchemaReference resolves a local URI fragment to a pointer in the
// original document. Only the schema graph can establish that it names a node.
func ParseSchemaReference(ref string) (jsontext.Pointer, error) {
	if ref != "#" && !strings.HasPrefix(ref, "#/") {
		return "", errors.New("portable: schema references must be local JSON pointers")
	}
	path, err := url.PathUnescape(ref[1:])
	if err != nil {
		return "", fmt.Errorf("portable: schema reference: %w", err)
	}
	pointer := jsontext.Pointer(path)
	if !pointer.IsValid() {
		return "", fmt.Errorf("portable: invalid schema reference %q", ref)
	}
	return pointer, nil
}

func (g *schemaGraph) reference(index int, field any) error {
	ref, _ := field.(string)
	decoded, err := ParseSchemaReference(ref)
	if err != nil {
		return err
	}
	g.references = append(g.references, schemaReference{source: index, path: decoded})
	if len(g.references) > g.limits.MaxReferences {
		return NewLimitError("schema references", g.limits.MaxReferences)
	}
	return nil
}

func (g *schemaGraph) visitMap(index int, key string, field any, path jsontext.Pointer, edge SchemaEdge) error {
	children, ok := field.(map[string]any)
	if !ok {
		return errors.New("portable: schema map must be an object")
	}
	for name, child := range children {
		if key == KeywordPatternProperties {
			if err := g.admitPattern(name); err != nil {
				return err
			}
		}
		if err := g.visitChild(index, child, path.AppendToken(name), edge); err != nil {
			return err
		}
	}
	return nil
}

func (g *schemaGraph) resolveReferences() error {
	for _, ref := range g.references {
		target, ok := g.paths[ref.path]
		if !ok {
			return errors.New("portable: unresolved schema reference")
		}
		g.nodes[ref.source].same = append(g.nodes[ref.source].same, target)
	}
	return nil
}

// Same-value cycles cannot consume instance depth to terminate evaluation.
func (g *schemaGraph) expansionOrder() ([]int, error) {
	state := make([]schemaVisitState, len(g.nodes))
	expansion := make([]int, len(g.nodes))
	depths := make([]int, len(g.nodes))
	var order []int
	var expand func(int) error
	expand = func(index int) error {
		if state[index] == schemaVisiting {
			return errors.New("portable: schema reference or composition cycle does not consume instance depth")
		}
		if state[index] == schemaVisited {
			return nil
		}
		state[index] = schemaVisiting
		expansion[index], depths[index] = 1, 1
		for _, child := range g.nodes[index].same {
			if err := expand(child); err != nil {
				return err
			}
			expansion[index] += expansion[child]
			depths[index] = max(depths[index], 1+depths[child])
			if expansion[index] > g.limits.MaxReferenceWork {
				return NewLimitError("same-value schema expansion", g.limits.MaxReferenceWork)
			}
			if depths[index] > g.limits.MaxReferenceDepth {
				return NewLimitError("same-value schema depth", g.limits.MaxReferenceDepth)
			}
		}
		state[index] = schemaVisited
		order = append(order, index)
		return nil
	}
	for index := range g.nodes {
		if err := expand(index); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// Validation needs the root bound at each depth. String enumeration needs
// the bound of every node at depth one. Both use the same saturating sum
// over all possible branches, without running any predicate.
func (d *schemaDocument) work(maxDepth int) (rootByDepth, nodesAtMaxDepth []int) {
	nodes := d.graph.nodes
	limit := d.graph.limits.MaxValidationWork + 1
	rootByDepth = make([]int, maxDepth+1)
	previous, current := make([]int, len(nodes)), make([]int, len(nodes))
	for depth := range rootByDepth {
		for _, index := range d.order {
			node := &nodes[index]
			cost := node.local
			for _, child := range node.same {
				cost = min(limit, cost+current[child])
			}
			for _, child := range node.descend {
				cost = min(limit, cost+previous[child])
			}
			current[index] = cost
		}
		rootByDepth[depth] = current[0]
		// A fixed point of the entire graph holds at every greater depth.
		if slices.Equal(current, previous) {
			for i := depth + 1; i < len(rootByDepth); i++ {
				rootByDepth[i] = current[0]
			}
			return rootByDepth, current
		}
		previous, current = current, previous
	}
	return rootByDepth, previous
}

func (g *schemaGraph) unique() bool {
	visited := make([]bool, len(g.nodes))
	queue := []int{0}
	for len(queue) > 0 {
		index := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if visited[index] {
			continue
		}
		visited[index] = true
		if g.nodes[index].unique {
			return true
		}
		queue = append(queue, g.nodes[index].same...)
		queue = append(queue, g.nodes[index].descend...)
	}
	return false
}

func equalityWeight(value any) uint64 {
	weight := uint64(1)
	switch value := value.(type) {
	case string:
		weight += uint64(len(value))
	case json.Number:
		weight += uint64(len(value))
	case []any:
		for _, child := range value {
			weight += equalityWeight(child)
		}
	case map[string]any:
		for key, child := range value {
			weight += uint64(max(1, len(key))) + equalityWeight(child)
		}
	}
	return weight
}
