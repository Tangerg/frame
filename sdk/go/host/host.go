package host

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// AcceptedBindingReader reads a currently authorized business record under
// Host admission, before preparation and again before the final grant. Reading
// must not consume the record or change its authorization.
type AcceptedBindingReader func(ctx context.Context, recordID string, scope ScopeGrant) (BindingSnapshot, error)

// Config composes a Host. Without an Authority the Host creates its own
// volatile admission gate.
type Config struct {
	ReadAcceptedBinding AcceptedBindingReader
	Authority           Authority
	Lifetime            frame.Lifetime
	Drivers             []Driver
	UseOwners           []UseOwner
	Limits              Limits
}

// Limits bound every record a Host retains on behalf of its callers. A
// zero limit selects its default.
type Limits struct {
	MaxInstallations         int
	MaxPublications          int
	MaxPublicationOperations int
	MaxWatches               int
	WatchBuffer              int
	MaxUses                  int
	MaxEventRoutes           int
}

const (
	defaultMaxInstallations         = 4096
	defaultMaxPublications          = 4096
	defaultMaxPublicationOperations = 8192
	defaultMaxWatches               = 1024
	defaultWatchBuffer              = 64
	defaultMaxUses                  = 4096
	defaultMaxEventRoutes           = 4096
)

func (l Limits) resolve() (Limits, error) {
	var err error
	for _, limit := range []struct {
		name     string
		value    *int
		fallback int
	}{
		{"installations", &l.MaxInstallations, defaultMaxInstallations},
		{"publications", &l.MaxPublications, defaultMaxPublications},
		{"publication operations", &l.MaxPublicationOperations, defaultMaxPublicationOperations},
		{"watches", &l.MaxWatches, defaultMaxWatches},
		{"watch buffer", &l.WatchBuffer, defaultWatchBuffer},
		{"uses", &l.MaxUses, defaultMaxUses},
		{"event routes", &l.MaxEventRoutes, defaultMaxEventRoutes},
	} {
		if *limit.value, err = frame.ResolveLimit(limit.name, *limit.value, limit.fallback); err != nil {
			return Limits{}, err
		}
	}
	return l, nil
}

// Host owns installations, admitted bindings, actual instances and Uses. Its
// mutex guards every field below it and is never held while plugin, driver or
// storage code runs.
type Host struct{ *hostState }

type hostState struct {
	// A retained Lifetime keeps its domain alive after the Host can be collected.
	domain              *frame.LifetimeDomain
	useDomain           *frame.LifetimeDomain
	admission           Admission
	lifetime            frame.Lifetime
	limits              Limits
	durable             Durable
	readAcceptedBinding AcceptedBindingReader

	mu                     sync.Mutex
	drivers                map[Profile]registeredDriver
	contracts              contractRegistry
	installations          map[InstallationID]*installed
	installationTransition *installationTransition
	// instances indexes the current instance per unit and realm; allInstances
	// retains every instance until its retirement has been confirmed.
	instances      map[instanceKey]*unitInstance
	allInstances   map[string]*unitInstance
	nextGeneration uint64
	catalog        catalog
	uses           map[string]*useBorrow
	routes         map[string]*eventRoute
}

func New(ctx context.Context, config Config) (_ Host, err error) {
	if err := frame.ContextError(ctx); err != nil {
		return Host{}, err
	}
	admission, durable, err := config.authority()
	if err != nil {
		return Host{}, err
	}
	limits, err := config.Limits.resolve()
	if err != nil {
		return Host{}, err
	}
	if !config.Lifetime.Valid() {
		config.Lifetime = frame.NewLifetime(ctx)
		defer func() {
			if err != nil {
				config.Lifetime.BeginClose(err)
			}
		}()
	}
	if config.Lifetime.HasDomain() {
		return Host{}, fmt.Errorf("%w: host lifetime belongs to another authority", frame.ErrInvalid)
	}
	if config.Lifetime.IsClosing() {
		return Host{}, frame.ErrClosed
	}
	h := &hostState{
		domain:              new(frame.LifetimeDomain),
		useDomain:           new(frame.LifetimeDomain),
		admission:           admission,
		lifetime:            config.Lifetime,
		limits:              limits,
		durable:             durable,
		readAcceptedBinding: config.ReadAcceptedBinding,
		drivers:             make(map[Profile]registeredDriver),
		contracts:           make(contractRegistry),
		installations:       make(map[InstallationID]*installed),
		instances:           make(map[instanceKey]*unitInstance),
		allInstances:        make(map[string]*unitInstance),
		catalog:             newCatalog(limits.MaxPublications),
		uses:                make(map[string]*useBorrow),
		routes:              make(map[string]*eventRoute),
	}
	for _, driver := range config.Drivers {
		if err := h.RegisterDriver(driver); err != nil {
			return Host{}, err
		}
	}
	if err := h.admission.registerUseOwners(config.UseOwners); err != nil {
		return Host{}, err
	}
	return Host{h}, nil
}

func (c Config) authority() (Admission, Durable, error) {
	if c.Authority == nil {
		return NewAdmission(), nil, nil
	}
	if nilReceiver(c.Authority) {
		return Admission{}, nil, fmt.Errorf("%w: nil host authority", frame.ErrInvalid)
	}
	admission, durable := c.Authority.BindHost()
	if !admission.Valid() {
		return Admission{}, nil, fmt.Errorf("%w: authority requires an issued admission", frame.ErrInvalid)
	}
	if durable != nil && (nilReceiver(durable) || durable.Epoch() == 0) {
		return Admission{}, nil, fmt.Errorf("%w: durable authority requires its epoch", frame.ErrInvalid)
	}
	return admission, durable, nil
}

func nilReceiver(receiver any) bool {
	value := reflect.ValueOf(receiver)
	return !value.IsValid() || value.Kind() == reflect.Pointer && value.IsNil()
}

func (h *hostState) Admission() Admission { return h.admission }

func (h *hostState) RegisterDriver(driver Driver) error {
	if nilReceiver(driver) {
		return fmt.Errorf("%w: nil driver", frame.ErrInvalid)
	}
	profile := driver.Profile()
	if err := profile.Validate(); err != nil {
		return err
	}
	if profile == NativeGo {
		return fmt.Errorf("%w: native setup belongs to its declaration", frame.ErrInvalid)
	}
	registered := registeredDriver{Driver: driver}
	if bound, ok := driver.(RealmDriver); ok {
		registered.realmBound = bound.RealmBound()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return frame.ErrClosed
	}
	if _, exists := h.drivers[profile]; exists {
		return fmt.Errorf("%w: duplicate execution profile", frame.ErrInvalid)
	}
	h.drivers[profile] = registered
	return nil
}

func (h *hostState) Driver(profile Profile) (Driver, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	driver, ok := h.drivers[profile]
	return driver.Driver, ok
}

// realmLocked addresses a realm only for drivers that create one instance per
// realm; every other unit has a single realm-independent instance.
func (h *hostState) realmLocked(unit UnitDeclaration, realm RealmID) (RealmID, error) {
	if !h.drivers[unit.Profile].realmBound {
		return "", nil
	}
	if err := realm.Validate(); err != nil {
		return "", err
	}
	return realm, nil
}

// Observations projects the live instances and their original direct holds.
// The projection can explain a wait without granting any transition authority.
func (h *hostState) Observations() []InstanceObservation {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := make([]InstanceObservation, 0, len(h.allInstances))
	indices := make(map[*unitInstance]int, len(h.allInstances))
	for _, instance := range h.allInstances {
		indices[instance] = len(result)
		result = append(result, instance.observationLocked())
	}
	for _, instance := range h.allInstances {
		for _, hold := range instance.providerHolds {
			provider := &result[indices[hold.instance]]
			provider.ConsumerInstances = append(provider.ConsumerInstances, instance.id)
		}
	}
	for _, use := range h.uses {
		for _, hold := range use.instanceHolds {
			instance := &result[indices[hold.instance]]
			instance.Uses = append(instance.Uses, use.id)
		}
	}
	for i := range result {
		slices.Sort(result[i].ConsumerInstances)
		slices.Sort(result[i].Uses)
	}
	slices.SortFunc(result, func(a, b InstanceObservation) int {
		return cmp.Or(a.Source.compare(b.Source), cmp.Compare(a.Generation, b.Generation))
	})
	return result
}

func (h *hostState) Close(ctx context.Context) (frame.CloseOutcome, error) {
	if h == nil {
		return frame.CloseOutcome{}, frame.ErrInvalid
	}
	type releaseRetry struct {
		retirement *useRetirement
		observed   *releaseFailure
	}
	var retries []releaseRetry
	causes := h.lifetime.ObserveCloseCauses()
	h.mu.Lock()
	for _, use := range h.uses {
		if observed, pending := use.retirement.requestRetry(); pending {
			retries = append(retries, releaseRetry{retirement: use.retirement, observed: observed})
		}
	}
	h.mu.Unlock()
	operation := h.lifetime.BeginClose(frame.ErrClosed)
	var observed []error
	for _, retry := range retries {
		observed = append(observed, retry.retirement.await(ctx, retry.observed))
	}
	outcome, err := operation.Wait(ctx)
	return outcome, causes.Join(append(observed, err)...)
}

func (h Host) Valid() bool { return h.hostState != nil }
