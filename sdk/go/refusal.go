package frame

import (
	"context"
	"errors"
	"unicode/utf8"
)

// ConflictCode identifies refusal to reuse a command identity for another request.
const ConflictCode = "command_conflict"

var ErrConflict = errors.New("frame: command identity conflicts with the original request")

// Refusal is a business owner's definite answer that it did not perform a
// request. Transports deliver it unchanged; every other handler failure leaves
// the outcome unknown.
type Refusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (r *Refusal) Error() string { return r.Message }

func (r *Refusal) Is(target error) bool {
	return target == ErrConflict && r.Code == ConflictCode
}

func (r Refusal) Validate() error {
	if !ValidName(r.Code) || !utf8.ValidString(r.Message) {
		return errors.New("frame: refusal needs a bounded code and a valid message")
	}
	return nil
}

// RefusalOf reports err as a definite refusal. A refusal joined with
// cancellation or an unknown outcome is not definite: the failure beside it
// leaves open whether the request took effect.
func RefusalOf(err error) (*Refusal, bool) {
	refusal, found := errors.AsType[*Refusal](err)
	if !found || refusal == nil || refusal.Validate() != nil {
		return nil, false
	}
	for _, cause := range []error{ErrOutcomeUnknown, context.Canceled, context.DeadlineExceeded, ErrCallbackPanic, ErrCallbackExited} {
		if errors.Is(err, cause) {
			return nil, false
		}
	}
	return refusal, true
}

// HandlerFailure classifies an error after entering a business handler.
// A codec or admission failure before dispatch must retain its own category.
func HandlerFailure(err error) error {
	if err == nil || errors.Is(err, ErrOutcomeUnknown) {
		return err
	}
	if refusal, refused := RefusalOf(err); refused {
		return refusal
	}
	return errors.Join(ErrOutcomeUnknown, err)
}
