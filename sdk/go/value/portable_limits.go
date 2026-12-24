package value

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

type PortableProfileLimits struct {
	MaxDescriptorBytes int `json:"maxDescriptorBytes"`
	MaxJSONDepth       int `json:"maxJSONDepth"`
	MaxDescriptorNodes int `json:"maxDescriptorNodes"`
	MaxValueNodes      int `json:"maxValueNodes"`
	MaxReferences      int `json:"maxReferences"`
	MaxReferenceDepth  int `json:"maxReferenceDepth"`
	MaxReferenceWork   int `json:"maxReferenceWork"`
	MaxValidationWork  int `json:"maxValidationWork"`
	MaxEqualityWork    int `json:"maxEqualityWork"`
	MaxNumberBytes     int `json:"maxNumberBytes"`
	MaxAbsExponent     int `json:"maxAbsExponent"`
	MaxPatternBytes    int `json:"maxPatternBytes"`
	MaxPatternRepeat   int `json:"maxPatternRepeat"`

	MaxSizeConstraint int64 `json:"maxSizeConstraint"`
}

const maxSafeInteger = 1<<53 - 1

func PortableLimits() PortableProfileLimits {
	return PortableProfileLimits{
		MaxDescriptorBytes: 1 << 20,
		MaxJSONDepth:       64,
		MaxDescriptorNodes: 16_384,
		MaxValueNodes:      32 << 20,
		MaxReferences:      1_024,
		MaxReferenceDepth:  64,
		MaxReferenceWork:   16_384,
		MaxValidationWork:  256 << 20,
		MaxEqualityWork:    1 << 20,
		MaxNumberBytes:     1_024,
		MaxAbsExponent:     4_096,
		MaxPatternBytes:    512,
		MaxPatternRepeat:   256,
		MaxSizeConstraint:  maxSafeInteger,
	}
}

var ErrLimit = errors.New("value: limit exceeded")

func NewLimitError(name string, maximum int) error {
	return fmt.Errorf("%w: %s must not exceed %d", ErrLimit, name, maximum)
}

var errNotOneValue = errors.New("value: there must be exactly one JSON value")

type jsonSize struct {
	nodes, depth, keys, equality int
	weight                       uint64
}

func equalityCost(total int, comparisons int, weight uint64) int {
	maximum := PortableLimits().MaxEqualityWork
	if comparisons <= 0 || weight == 0 {
		return total
	}
	if total > maximum || weight > uint64((maximum-total)/comparisons) {
		return maximum + 1
	}
	return total + comparisons*int(weight)
}

type jsonBudget struct {
	maxBytes int
	maxNodes int
}

func descriptorBudget() jsonBudget {
	limits := PortableLimits()
	return jsonBudget{maxBytes: limits.MaxDescriptorBytes, maxNodes: limits.MaxDescriptorNodes}
}

func valueBudget() jsonBudget {
	return jsonBudget{maxBytes: math.MaxInt, maxNodes: PortableLimits().MaxValueNodes}
}

func checkJSON(raw []byte, budget jsonBudget) (jsonSize, error) {
	if len(raw) > budget.maxBytes {
		return jsonSize{}, NewLimitError("the bytes of a descriptor", budget.maxBytes)
	}
	counter := jsonCounter{maxNodes: budget.maxNodes, maxDepth: PortableLimits().MaxJSONDepth}
	decoder := openDocument(raw)
	defer decoder.close()
	for {
		var err error
		switch kind := decoder.PeekKind(); kind {
		case '"', '0':
			var value jsontext.Value
			if value, err = decoder.ReadValue(); err == nil {
				err = counter.count(kind, value)
			}
		default:
			var token jsontext.Token
			if token, err = decoder.ReadToken(); err == nil {
				err = counter.count(token.Kind(), nil)
			}
		}
		if err == io.EOF {
			if counter.size.nodes == 0 || len(counter.stack) != 0 {
				return jsonSize{}, errNotOneValue
			}
			return counter.size, nil
		}
		if err != nil {
			return jsonSize{}, err
		}
	}
}

func unquotedLength(raw jsontext.Value) int {
	if bytes.IndexByte(raw, '\\') < 0 {
		return len(raw) - len(`""`)
	}
	text, _ := jsontext.AppendUnquote(nil, raw)
	return len(text)
}

type jsonFrame struct {
	kind         jsontext.Kind
	key          bool
	children     int
	weightBefore uint64
}

type jsonCounter struct {
	size     jsonSize
	stack    []jsonFrame
	maxNodes int
	maxDepth int
}

func (c *jsonCounter) count(kind jsontext.Kind, value jsontext.Value) error {
	if kind == '}' || kind == ']' {
		c.closeContainer(kind)
		return nil
	}
	if c.takeMemberName() {
		c.size.weight += uint64(max(1, unquotedLength(value)))
		return nil
	}
	if err := c.enterValue(); err != nil {
		return err
	}
	switch kind {
	case '{', '[':
		c.stack = append(c.stack, jsonFrame{kind: kind, key: kind == '{', weightBefore: c.size.weight})
	case '0':
		c.size.weight += uint64(len(value))
		return checkNumber(string(value))
	case '"':
		c.size.weight += uint64(unquotedLength(value))
	}
	return nil
}

func (c *jsonCounter) closeContainer(kind jsontext.Kind) {
	parent := c.stack[len(c.stack)-1]
	if kind == ']' {
		c.size.equality = equalityCost(c.size.equality, parent.children-1, c.size.weight-parent.weightBefore)
	}
	c.stack = c.stack[:len(c.stack)-1]
}

func (c *jsonCounter) takeMemberName() bool {
	if len(c.stack) == 0 {
		return false
	}
	parent := &c.stack[len(c.stack)-1]
	if parent.kind != '{' || !parent.key {
		return false
	}
	parent.key = false
	c.size.keys++
	return true
}

func (c *jsonCounter) enterValue() error {
	if len(c.stack) > 0 {
		parent := &c.stack[len(c.stack)-1]
		parent.children++
		parent.key = parent.kind == '{'
	} else if c.size.nodes > 0 {
		return errNotOneValue
	}
	c.size.nodes++
	if c.size.nodes > c.maxNodes {
		return NewLimitError("the number of JSON values", c.maxNodes)
	}
	depth := len(c.stack) + 1
	if depth > c.maxDepth {
		return NewLimitError("the depth of a JSON value", c.maxDepth)
	}
	c.size.depth = max(c.size.depth, depth)
	c.size.weight++
	return nil
}

func checkNumber(number string) error {
	limits := PortableLimits()
	if len(number) > limits.MaxNumberBytes {
		return NewLimitError("the bytes of a number", limits.MaxNumberBytes)
	}
	index := strings.IndexAny(number, "eE")
	if index == -1 {
		return nil
	}
	exponent := strings.TrimLeft(number[index+1:], "+-")
	exponent = strings.TrimLeft(exponent, "0")
	maximum := strconv.Itoa(limits.MaxAbsExponent)
	if len(exponent) > len(maximum) || len(exponent) == len(maximum) && exponent > maximum {
		return NewLimitError("the exponent of a number", limits.MaxAbsExponent)
	}
	return nil
}

// CheckDescriptor applies the profile's size, depth, node and number limits
// to an encoded descriptor.
func CheckDescriptor(raw []byte) error {
	_, err := checkJSON(raw, descriptorBudget())
	return err
}

type descriptorBuffer struct{ bytes.Buffer }

func (b *descriptorBuffer) Write(value []byte) (int, error) {
	if len(value) > PortableLimits().MaxDescriptorBytes-b.Len() {
		return 0, NewLimitError("the bytes of a descriptor", PortableLimits().MaxDescriptorBytes)
	}
	return b.Buffer.Write(value)
}

func CheckDescriptorValue(value any) error {
	var buffer descriptorBuffer
	if err := json.MarshalWrite(&buffer, value); err != nil {
		return err
	}
	return CheckDescriptor(buffer.Bytes())
}

func decodeBoundedJSON(raw []byte) (any, error) {
	var value any
	if err := json.Unmarshal(raw, &value, builtinNumbers); err != nil {
		return nil, err
	}
	return value, nil
}
