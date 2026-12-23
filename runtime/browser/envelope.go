package browser

import "encoding/json/jsontext"

// HTTPEnvelope carries one control request. Both peers are built from one
// Protocol, so a request of any other is refused before its input is read.
type HTTPEnvelope struct {
	Protocol string         `json:"protocol"`
	Method   string         `json:"method"`
	Input    jsontext.Value `json:"input"`
}

type HTTPProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
