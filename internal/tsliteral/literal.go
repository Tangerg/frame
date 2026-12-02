package tsliteral

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"regexp"
)

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// JSON escapes preserve JavaScript string values; Go can emit a different syntax.
func String(value string) string {
	encoded, err := json.Marshal(value, jsontext.EscapeForJS(true))
	if err != nil {
		panic(fmt.Errorf("contractgen: invalid typescript string: %w", err))
	}
	return string(encoded)
}

func PropertyKey(name string) string {
	if identifier.MatchString(name) {
		return name
	}
	return String(name)
}

// ComputedKey keeps names such as __proto__ as own data members.
func ComputedKey(name string) string {
	return "[" + String(name) + "]"
}

func Strings(values []string) []string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = String(value)
	}
	return quoted
}
