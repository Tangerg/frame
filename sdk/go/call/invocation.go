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
		return errors.New("call: concrete target scope and reference are required")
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
		return errors.New("call: invocation and distinct parent identities are required")
	}
	if !frame.ValidName(string(i.Origin)) {
		return errors.New("call: invocation origin must be a bounded consumer token")
	}
	return i.Target.Validate()
}

var ErrConflict = errors.New("call: invocation identity conflicts with the original request")
