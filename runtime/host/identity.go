package host

import (
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
)

type ScopeID string
type RealmID string

func (id ScopeID) Validate() error { return frame.ValidateName("scope ID", string(id)) }
func (id RealmID) Validate() error { return frame.ValidateName("realm ID", string(id)) }
func (id ScopeID) String() string  { return string(id) }
func (id RealmID) String() string  { return string(id) }

var (
	ErrStaleBinding     = errors.New("host: stale binding")
	ErrUnavailable      = errors.New("host: unavailable")
	ErrInUse            = errors.New("host: still in use")
	ErrAmbiguous        = errors.New("host: ambiguous provider")
	ErrDependencyCycle  = errors.New("host: dependency cycle")
	ErrRecoveryRequired = errors.New("host: recovery required")
	ErrFenced           = errors.New("host: scope fenced")
	ErrResyncRequired   = errors.New("host: resynchronization required")
)

var (
	errNoInstance = fmt.Errorf("%w: the instance does not exist", ErrUnavailable)
	errHostClosed = fmt.Errorf("%w: the Host", frame.ErrClosed)
	errNoCallback = fmt.Errorf("%w: the callback is nil", frame.ErrInvalid)
	errNoPlan     = fmt.Errorf("%w: the BindingPlan is empty", frame.ErrInvalid)
	errNoPoint    = fmt.Errorf("%w: the Point is empty", frame.ErrInvalid)
	errNoSetup    = fmt.Errorf("%w: the Setup is empty", frame.ErrInvalid)
	errNoSnapshot = fmt.Errorf("%w: the Snapshot is empty", frame.ErrInvalid)
	errNoUse      = fmt.Errorf("%w: the Use is empty or belongs to another Host", frame.ErrInvalid)
)
