package browser

import "encoding/json/jsontext"

// HTTPEnvelope carries one control request. The Host refuses it unless Protocol
// is its own.
type HTTPEnvelope struct {
	Protocol string         `json:"protocol"`
	Method   string         `json:"method"`
	Input    jsontext.Value `json:"input"`
}

type HTTPProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
