package call

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tangerg/frame/sdk/go"
)

// Target names what a call acts on. The owner of that resource interprets
// both fields.
type Target struct {
	Scope     string `json:"scope"`
	Reference string `json:"reference"`
}

func (t Target) Validate() error {
	if !frame.ValidName(t.Scope) || t.Reference == "" || !utf8.ValidString(t.Reference) || strings.ContainsFunc(t.Reference, unicode.IsControl) {
		return errors.New("call: a target needs a scope without spaces, and a reference without control characters")
	}
	return nil
}

type Origin string

// Invocation describes the owner of a call. It grants no permission. A
// receiver calls Validate before it relies on one.
type Invocation struct {
	ID     string `json:"id"`
	Origin Origin `json:"origin"`
	Parent string `json:"parent,omitzero"`
	Target Target `json:"target"`
}

func (i Invocation) Validate() error {
	if !frame.ValidName(i.ID) || i.Parent != "" && (!frame.ValidName(i.Parent) || i.Parent == i.ID) {
		return errors.New("call: an invocation needs an ID without spaces, and its parent needs a different one")
	}
	if err := frame.ValidateName("invocation origin", string(i.Origin)); err != nil {
		return err
	}
	return i.Target.Validate()
}

var ErrConflict = errors.New("call: the invocation ID is already used for a different request")
