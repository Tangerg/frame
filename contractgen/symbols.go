package contractgen

import (
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Tangerg/scope/core/jsonschema"
)

type symbolTable struct{ claimed map[string]struct{} }

func newSymbolTable(reserved ...string) *symbolTable {
	symbols := &symbolTable{claimed: make(map[string]struct{}, len(reserved))}
	for _, name := range reserved {
		symbols.claimed[name] = struct{}{}
	}
	return symbols
}

func (s *symbolTable) claim(preferred string) string {
	return s.claimFamily(preferred, "")
}

func (s *symbolTable) claimFamily(preferred string, members ...string) string {
	name := preferred
	for suffix := 2; ; suffix++ {
		available := true
		for _, member := range members {
			if _, exists := s.claimed[name+member]; exists {
				available = false
				break
			}
		}
		if available {
			for _, member := range members {
				s.claimed[name+member] = struct{}{}
			}
			return name
		}
		name = preferred + strconv.Itoa(suffix)
	}
}

func definitionLabels(definitions map[schemaDefinition]jsontext.Value) map[string]string {
	type sourceName struct {
		qualifier []string
		name      string
		depth     int
	}
	sources := make(map[string]*sourceName)
	labels := make(map[string]string)
	reserved := newSymbolTable()
	for definition := range definitions {
		key := definition.name
		if pkg, name, ok := jsonschema.DefinitionSource(key); ok {
			sources[key] = &sourceName{qualifier: strings.Split(pkg, "/"), name: name, depth: 1}
		} else {
			labels[key] = key
			reserved.claimed[key] = struct{}{}
		}
	}
	candidate := func(source *sourceName) string {
		qualifier := strings.Join(source.qualifier[len(source.qualifier)-source.depth:], "/")
		return strings.ReplaceAll(qualifier, ".", "_") + "." + source.name
	}
	for {
		counts := make(map[string]int, len(sources))
		for _, source := range sources {
			counts[candidate(source)]++
		}
		expanded := false
		for _, source := range sources {
			name := candidate(source)
			_, taken := reserved.claimed[name]
			if (counts[name] > 1 || taken) && source.depth < len(source.qualifier) {
				source.depth++
				expanded = true
			}
		}
		if !expanded {
			break
		}
	}
	for _, key := range slices.Sorted(maps.Keys(sources)) {
		labels[key] = reserved.claim(candidate(sources[key]))
	}
	return labels
}
