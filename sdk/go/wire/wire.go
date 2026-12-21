// Package wire defines the public process vocabulary and protocol errors.
package wire

import (
	"context"
	_ "embed"
	"fmt"
	"reflect"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

//go:embed wire.json
var document []byte

// Specification projects the limits and vocabulary declared in wire.json.
type Specification struct {
	MaxFrameBytes int `json:"maxFrameBytes"`
	MaxInFlight   int `json:"maxInFlight"`
	Methods       struct {
		Hello    string `json:"hello"`
		Prepare  string `json:"prepare"`
		Activate string `json:"activate"`
		Call     string `json:"call"`
		Chunk    string `json:"chunk"`
		Cancel   string `json:"cancel"`
		Close    string `json:"close"`
	} `json:"methods"`
	Errors Codes `json:"errors"`
}

type Codes struct {
	Invalid   string `json:"invalid"`
	Capacity  string `json:"capacity"`
	Contract  string `json:"contract"`
	Unknown   string `json:"unknown"`
	Closed    string `json:"closed"`
	Cancelled string `json:"cancelled"`
}

// publishes reports whether code is one of the published error codes. The
// decoded document is the only list, so a new code needs no second enumeration.
func (e Codes) publishes(code string) bool {
	if code == "" {
		return false
	}
	for _, field := range reflect.ValueOf(e).Fields() {
		if field.String() == code {
			return true
		}
	}
	return false
}

var wire = func() Specification {
	var spec Specification
	if err := framevalue.DecodeValue(document, &spec, "wire"); err != nil {
		panic(err)
	}
	return spec
}()

// MaxFrameBytes is the largest frame, including its terminator, this profile admits.
func MaxFrameBytes() int { return wire.MaxFrameBytes }

// Current returns the vocabulary encoded by wire.json.
func Current() Specification { return wire }

func ValidateFrameLimit(maxFrameBytes int) error {
	if maxFrameBytes <= 0 || maxFrameBytes > wire.MaxFrameBytes {
		return fmt.Errorf("%w: process frame limit must be between 1 and %d bytes", frame.ErrInvalid, wire.MaxFrameBytes)
	}
	return nil
}

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *Problem) Error() string { return p.Code + ": " + p.Message }
func (p *Problem) Is(target error) bool {
	if p.Code == wire.Errors.Cancelled {
		return target == context.Canceled || target == frame.ErrOutcomeUnknown
	}
	return p.Code == wire.Errors.Unknown && target == frame.ErrOutcomeUnknown
}

func (p *Problem) Valid() bool { return wire.Errors.publishes(p.Code) }
