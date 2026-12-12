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

// RefusalOf reports a refusal only when it is the sole cause. A handler can
// add context, but a second failure leaves the effect unconfirmed.
func RefusalOf(err error) (*Refusal, bool) {
	refusal, _ := soleCause(err).(*Refusal)
	if refusal == nil || refusal.Validate() != nil {
		return nil, false
	}
	// A wrapper can classify the call independently through Is.
	for _, cause := range []error{ErrOutcomeUnknown, context.Canceled, context.DeadlineExceeded, ErrCallbackPanic, ErrCallbackExited} {
		if errors.Is(err, cause) {
			return nil, false
		}
	}
	return refusal, true
}

func soleCause(err error) error {
	for {
		switch wrapped := err.(type) {
		case interface{ Unwrap() []error }:
			causes := wrapped.Unwrap()
			if len(causes) != 1 {
				return nil
			}
			err = causes[0]
		case interface{ Unwrap() error }:
			err = wrapped.Unwrap()
		default:
			return err
		}
	}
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
