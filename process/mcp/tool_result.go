package mcp

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"

	"github.com/Tangerg/frame/sdk/go/value"
)

// admitToolResult keeps the server's original result object, extensions
// included, once it satisfies the envelope MCP requires. The SDK is lenient
// about absent content and null members; a forwarded result is not.
func admitToolResult(raw json.RawMessage) (value.JSON, error) {
	result, err := value.ParseJSON(raw)
	if err != nil {
		return value.JSON{}, err
	}
	var envelope struct {
		Content json.RawMessage `json:"content"`
		IsError json.RawMessage `json:"isError"`
		Meta    json.RawMessage `json:"_meta"`
	}
	if result.String()[0] != '{' || jsonv2.Unmarshal(result.Bytes(), &envelope) != nil || len(envelope.Content) == 0 || envelope.Content[0] != '[' {
		return value.JSON{}, errors.New("mcp: tool result requires a content array")
	}
	if len(envelope.IsError) != 0 && string(envelope.IsError) != "true" && string(envelope.IsError) != "false" {
		return value.JSON{}, errors.New("mcp: tool result isError must be a boolean")
	}
	if len(envelope.Meta) != 0 && envelope.Meta[0] != '{' {
		return value.JSON{}, errors.New("mcp: tool result metadata must be an object")
	}
	return result, nil
}
