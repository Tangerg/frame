package value

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	patternEscapes        = "dDsSwWbBfnrtv"
	patternLiteralEscapes = `\^$.*+?()[]{}|/`
	hexEscapeWidth        = 2
)

type PatternAtom string

const (
	PatternAssertion PatternAtom = "assertion"
	PatternRune      PatternAtom = "rune"
	PatternSet       PatternAtom = "set"
)

type PatternEscape struct {
	Name       string      `json:"name"`
	Expression string      `json:"expression"`
	Atom       PatternAtom `json:"atom"`
}

type PatternSyntax struct {
	LiteralEscapes string          `json:"literalEscapes"`
	HexWidth       int             `json:"hexWidth"`
	Escapes        []PatternEscape `json:"escapes"`
	VariableWidth  string          `json:"variableWidth"`
	Dot            string          `json:"dot"`
}

func ProfilePatternSyntax() PatternSyntax {
	profile := PatternSyntax{LiteralEscapes: patternLiteralEscapes, HexWidth: hexEscapeWidth, VariableWidth: variableWidthSyntax, Dot: `[^\n]`}
	for _, name := range patternEscapes {
		node, err := syntax.Parse(`\`+string(name), syntax.Perl)
		if err != nil {
			panic(err)
		}
		escape := PatternEscape{Name: string(name)}
		switch node.Op {
		case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
			escape.Expression, escape.Atom = `\`+string(name), PatternAssertion
			if node.Op == syntax.OpNoWordBoundary {
				// JavaScript's Unicode \B can match inside a surrogate pair.
				// This lookahead confines it to rune boundaries.
				escape.Expression += `(?=[\s\S]|$)`
			}
		case syntax.OpLiteral:
			escape.Expression, escape.Atom = fmt.Sprintf(`[\u{%x}]`, node.Rune[0]), PatternRune
		case syntax.OpCharClass:
			escape.Atom = PatternSet
			var expression strings.Builder
			expression.WriteByte('[')
			for i := 0; i < len(node.Rune); i += 2 {
				fmt.Fprintf(&expression, `\u{%x}`, node.Rune[i])
				if node.Rune[i] != node.Rune[i+1] {
					fmt.Fprintf(&expression, `-\u{%x}`, node.Rune[i+1])
				}
			}
			expression.WriteByte(']')
			escape.Expression = expression.String()
		default:
			panic("value: Go parses the pattern escape " + string(name) + " in a new way")
		}
		profile.Escapes = append(profile.Escapes, escape)
	}
	return profile
}

func compilePattern(pattern string) (*regexp.Regexp, error) {
	limits := PortableLimits()
	if len(pattern) > limits.MaxPatternBytes {
		return nil, NewLimitError("the bytes of a pattern", limits.MaxPatternBytes)
	}
	scanner := patternScanner{pattern: pattern, maxRepeat: limits.MaxPatternRepeat}
	for scanner.index < len(pattern) {
		if err := scanner.next(); err != nil {
			return nil, err
		}
	}
	expression, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("value: %w", err)
	}
	return expression, nil
}

const variableWidthSyntax = "*+?|()}"

var patternSyntax = sync.OnceValue(ProfilePatternSyntax)

func (p PatternSyntax) lookup(name byte) (PatternEscape, bool) {
	index := slices.IndexFunc(p.Escapes, func(escape PatternEscape) bool { return escape.Name == string(name) })
	if index < 0 {
		return PatternEscape{}, false
	}
	return p.Escapes[index], true
}

type patternScanner struct {
	pattern    string
	index      int
	inClass    bool
	repeatable bool
	maxRepeat  int
}

func (s *patternScanner) next() error {
	char := s.pattern[s.index]
	s.index++
	switch {
	case char == '\\':
		return s.escape()
	case char == '[':
		if s.inClass {
			return errors.New(`value: the pattern has a [ between [ and ]; write \[ instead`)
		}
		s.inClass = true
	case char == ']':
		if !s.inClass {
			return errors.New("value: a ] in the pattern has no [")
		}
		s.inClass = false
		s.repeatable = true
	case s.inClass:
	case strings.ContainsRune(variableWidthSyntax, rune(char)):
		return fmt.Errorf("value: the pattern uses %c, but each of its parts must have a fixed length", char)
	case char == '{':
		return s.repetition()
	default:
		s.repeatable = char != '^' && char != '$'
	}
	return nil
}

func (s *patternScanner) escape() error {
	if s.index == len(s.pattern) {
		return errors.New("value: the pattern ends with an incomplete escape")
	}
	position, name := s.index, s.pattern[s.index]
	s.index++
	if name == 'x' {
		return s.hexEscape()
	}
	escape, published := patternSyntax().lookup(name)
	switch {
	case published && s.inClass && escape.Atom == PatternSet && s.rangeEndpoint(position):
		return fmt.Errorf(`value: \%c cannot be the end of a range in the pattern`, name)
	case published && s.inClass && escape.Atom == PatternAssertion,
		!published && !strings.ContainsRune(patternLiteralEscapes, rune(name)) && (!s.inClass || name != '-'):
		return fmt.Errorf(`value: \%c is not supported here in the pattern`, name)
	}
	s.repeatable = escape.Atom != PatternAssertion
	return nil
}

func (s *patternScanner) rangeEndpoint(position int) bool {
	return position > 1 && s.pattern[position-2] == '-' || position+1 < len(s.pattern) && s.pattern[position+1] == '-'
}

func (s *patternScanner) hexEscape() error {
	digits := s.pattern[s.index:min(s.index+hexEscapeWidth, len(s.pattern))]
	if _, err := strconv.ParseUint(digits, 16, 8); err != nil || len(digits) != hexEscapeWidth {
		return fmt.Errorf(`value: \x in the pattern needs %d hexadecimal digits`, hexEscapeWidth)
	}
	s.index += hexEscapeWidth
	s.repeatable = true
	return nil
}

// Go can repeat an assertion. JavaScript's Unicode mode cannot.
func (s *patternScanner) repetition() error {
	if !s.repeatable {
		return errors.New("value: a repetition in the pattern must follow a character or a class")
	}
	raw, _, closed := strings.Cut(s.pattern[s.index:], "}")
	count, err := strconv.Atoi(raw)
	if !closed || err != nil || len(raw) > 1 && raw[0] == '0' || strings.ContainsFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) || count > s.maxRepeat {
		return fmt.Errorf("value: a repetition in the pattern must be {n} with n up to %d", s.maxRepeat)
	}
	s.index += len(raw) + 1
	s.repeatable = false
	return nil
}
