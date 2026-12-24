package frame

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalid          = errors.New("frame: invalid value")
	ErrClosed           = errors.New("frame: closed")
	ErrContractMismatch = errors.New("frame: contract mismatch")
	ErrCapacity         = errors.New("frame: capacity exceeded")
)

const MaxNameBytes = 256

func ValidName(value string) bool {
	return value != "" && len(value) <= MaxNameBytes && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

type InstallationID string
type UnitID string
type Profile string

const (
	NativeGo       Profile = "native-go"
	LocalProcess   Profile = "local-process"
	BrowserJS      Profile = "browser-js"
	StaticResource Profile = "static-resource"
)

func ValidateName(kind, value string) error {
	if !ValidName(value) {
		return fmt.Errorf("%w: %s %.64q must have 1 to %d bytes of UTF-8 without spaces and control characters", ErrInvalid, kind, value, MaxNameBytes)
	}
	return nil
}

func (id InstallationID) Validate() error { return ValidateName("installation ID", string(id)) }
func (id UnitID) Validate() error         { return ValidateName("unit ID", string(id)) }
func (p Profile) Validate() error         { return ValidateName("profile", string(p)) }
func (id InstallationID) String() string  { return string(id) }
func (id UnitID) String() string          { return string(id) }
