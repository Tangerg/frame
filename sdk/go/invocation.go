package frame

import (
	"fmt"
	"unicode/utf8"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const MaxCommandIDCharacters = 256

type Invocation struct {
	member         string
	input          framevalue.JSON
	commandID      string
	methodIdentity framevalue.JSON
}

func NewQueryInvocation(member string, input framevalue.JSON) (Invocation, error) {
	return newInvocation(member, input, "")
}

func NewCommandInvocation(commandID, member string, input framevalue.JSON) (Invocation, error) {
	if !ValidCommandID(commandID) {
		return Invocation{}, fmt.Errorf("%w: command %.64q needs an ID of 1 to %d characters of UTF-8", ErrInvalid, member, MaxCommandIDCharacters)
	}
	return newInvocation(member, input, commandID)
}

func newInvocation(member string, input framevalue.JSON, commandID string) (Invocation, error) {
	if err := ValidateName("method name", member); err != nil {
		return Invocation{}, err
	}
	if err := input.Validate(); err != nil {
		return Invocation{}, fmt.Errorf("%w: input of method %s: %w", ErrInvalid, member, err)
	}
	return Invocation{member: member, input: input, commandID: commandID}, nil
}

func ValidCommandID(id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= MaxCommandIDCharacters
}

func (i Invocation) Member() string         { return i.member }
func (i Invocation) Input() framevalue.JSON { return i.input }
func (i Invocation) CommandID() string      { return i.commandID }

func (i Invocation) Kind() MethodKind {
	if i.commandID != "" {
		return Command
	}
	return Query
}

// AdmitInvocation validates an invocation against this exact method. An
// admitted invocation passes again unchanged, and never through another
// method.
func (m Method) AdmitInvocation(i Invocation) (Invocation, error) {
	if !m.Valid() {
		return Invocation{}, fmt.Errorf("%w: the method is a zero value", ErrContractMismatch)
	}
	if i.methodIdentity != (framevalue.JSON{}) {
		if i.methodIdentity != m.Identity() {
			return Invocation{}, fmt.Errorf("%w: the invocation belongs to a different definition of method %s", ErrContractMismatch, i.Member())
		}
		return i, nil
	}
	if m.Name() != i.Member() || m.Kind() != i.Kind() {
		return Invocation{}, fmt.Errorf("%w: the %s %s cannot invoke the %s %s", ErrContractMismatch, i.Kind(), i.Member(), m.Kind(), m.Name())
	}
	if err := m.ValidateInput(i.Input()); err != nil {
		return Invocation{}, fmt.Errorf("%w: input of method %s: %w", ErrContractMismatch, m.Name(), err)
	}
	i.methodIdentity = m.Identity()
	return i, nil
}
