package frame

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"
)

const ConflictCode = "command_conflict"

var ErrConflict = errors.New("frame: the command ID is already used for a different request")

// Refusal is a definite answer that the request was not performed. Transports
// deliver it unchanged. Every other handler failure leaves the outcome
// unknown.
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
		return errors.New("frame: a refusal needs a code of 1 to 256 bytes without spaces, and a message in UTF-8")
	}
	return nil
}

// RefusalOf reports a refusal only when it is the sole cause of err.
func RefusalOf(err error) (*Refusal, bool) {
	refusal, ok := RefusalCause(err).(*Refusal)
	return refusal, ok
}

// RefusalCause returns the sole cause of err, or nil for an ambiguous
// failure, an interrupted call or an invalid refusal. A non-nil cause does
// not prove that no effect occurred.
func RefusalCause(err error) error {
	cause := soleCause(err)
	if cause == nil {
		return nil
	}
	if refusal, ok := cause.(*Refusal); ok && (refusal == nil || refusal.Validate() != nil) {
		return nil
	}
	for _, unknown := range []error{ErrOutcomeUnknown, context.Canceled, context.DeadlineExceeded, ErrCallbackPanic, ErrCallbackExited} {
		if errors.Is(err, unknown) {
			return nil
		}
	}
	return cause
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

func handlerFailure(err error) error {
	if err == nil || errors.Is(err, ErrOutcomeUnknown) {
		return err
	}
	if refusal, refused := RefusalOf(err); refused {
		return refusal
	}
	return fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
}
