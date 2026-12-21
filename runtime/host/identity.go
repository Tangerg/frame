package host

import (
	"errors"

	"github.com/Tangerg/frame/sdk/go"
)

type ScopeID string
type RealmID string

func (id ScopeID) Validate() error { return frame.ValidateName("scope identity", string(id)) }
func (id RealmID) Validate() error { return frame.ValidateName("realm identity", string(id)) }
func (id ScopeID) String() string  { return string(id) }
func (id RealmID) String() string  { return string(id) }

var (
	ErrStaleBinding     = errors.New("host: stale binding")
	ErrUnavailable      = errors.New("host: unavailable")
	ErrInUse            = errors.New("host: installation in use")
	ErrAmbiguous        = errors.New("host: ambiguous provider")
	ErrDependencyCycle  = errors.New("host: dependency cycle")
	ErrRecoveryRequired = errors.New("host: recovery required")
	ErrFenced           = errors.New("host: scope fenced")
	ErrResyncRequired   = errors.New("host: resynchronization required")
)
