package tsliteral

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"regexp"

	"github.com/samber/lo"
)

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func String(value string) string {
	encoded, err := json.Marshal(value, jsontext.EscapeForJS(true))
	if err != nil {
		panic(fmt.Errorf("typescript: invalid string literal: %w", err))
	}
	return string(encoded)
}

func PropertyKey(name string) string {
	if identifier.MatchString(name) {
		return name
	}
	return String(name)
}

// ComputedKey accepts every name. As a plain key, __proto__ would set the
// prototype.
func ComputedKey(name string) string {
	return "[" + String(name) + "]"
}

func Strings(values []string) []string {
	return lo.Map(values, func(value string, _ int) string { return String(value) })
}
