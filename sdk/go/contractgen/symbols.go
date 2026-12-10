package contractgen

import (
	"strconv"
	"strings"

	"github.com/samber/lo"
)

type symbolTable struct{ claimed map[string]struct{} }

func newSymbolTable(reserved ...string) *symbolTable {
	return &symbolTable{claimed: lo.Keyify(reserved)}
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

// labelTypeName is the Go type name a Scope definition label ends with. Scope
// qualifies a label with leading package elements only where one document
// needs it, and spells a generic instantiation after an underscore.
func labelTypeName(label string) string {
	prefix, _, _ := strings.Cut(label, "_")
	return label[strings.LastIndexByte(prefix, '.')+1:]
}
