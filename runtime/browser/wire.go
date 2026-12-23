package browser

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Request identity, capacity and persisted evidence must use the same wire spelling.
func marshalControl(value any) ([]byte, error) {
	return json.Marshal(value, json.Deterministic(true), jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
}

func wireBytes(value any) []byte {
	encoded, err := marshalControl(value)
	if err != nil {
		panic(fmt.Errorf("browser: protocol value %T is not encodable: %w", value, err))
	}
	return encoded
}

func requestDigest(value any) (framevalue.Digest, error) {
	encoded, err := marshalControl(value)
	return framevalue.Hash(encoded), err
}
