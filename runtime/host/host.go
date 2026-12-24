package host

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// AcceptedBindingReader reads the binding of a business record. The Host reads
// it before preparation and again before it grants the Use, so reading must not
// change the record.
type AcceptedBindingReader func(ctx context.Context, recordID string, scope ScopeGrant) (BindingSnapshot, error)

// Config composes a Host. Without an Authority the Host forgets everything when
// it closes.
type Config struct {
	ReadAcceptedBinding AcceptedBindingReader
	Authority           Authority
	Lifetime            frame.Lifetime
	Drivers             []Driver
	UseOwners           []UseOwner
	Limits              Limits
	// Log receives why a request of a plugin process or a page failed, when the
	// answer does not contain the cause. Nil discards these causes.
	Log *slog.Logger
}

// Limits bound what a Host keeps for its callers. A zero limit selects its
// default.
type Limits struct {
	MaxInstallations int
	MaxPublications  int
	MaxWatches       int
	WatchBuffer      int
	MaxUses          int
	MaxEventRoutes   int
}

const (
	defaultMaxInstallations = 4096
	defaultMaxPublications  = 4096
	defaultMaxWatches       = 1024
	defaultWatchBuffer      = 64
	defaultMaxUses          = 4096
	defaultMaxEventRoutes   = 4096
)

func (l Limits) resolve() (Limits, error) {
	var err error
	for _, limit := range []struct {
		name     string
		value    *int
		fallback int
	}{
		{"MaxInstallations", &l.MaxInstallations, defaultMaxInstallations},
		{"MaxPublications", &l.MaxPublications, defaultMaxPublications},
		{"MaxWatches", &l.MaxWatches, defaultMaxWatches},
		{"WatchBuffer", &l.WatchBuffer, defaultWatchBuffer},
		{"MaxUses", &l.MaxUses, defaultMaxUses},
		{"MaxEventRoutes", &l.MaxEventRoutes, defaultMaxEventRoutes},
	} {
		if *limit.value, err = frame.ResolveLimit(limit.name, *limit.value, limit.fallback); err != nil {
			return Limits{}, err
		}
	}
	return l, nil
}

// Host installs plugins, runs their units and lends their exports to Uses. It
// holds no lock while plugin, driver or storage code runs.
type Host struct{ *hostState }

type hostState struct {
	domain              *frame.LifetimeDomain
	useDomain           *frame.LifetimeDomain
	admission           Admission
	lifetime            frame.Lifetime
	limits              Limits
	durable             Durable
	readAcceptedBinding AcceptedBindingReader
	log                 *slog.Logger

	mu                     sync.Mutex
	drivers                map[frame.Profile]registeredDriver
	contracts              contractRegistry
	installations          installationSet
	installationTransition *installationTransition
	resident               residentInstances
	nextGeneration         uint64
	catalog                catalog
	uses                   activeUses
	routes                 map[*eventRoute]struct{}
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
		return Host{}, fmt.Errorf("%w: the lifetime of a host must belong to the application", frame.ErrInvalid)
	}
	if config.Lifetime.IsClosing() {
		return Host{}, fmt.Errorf("%w: Config.Lifetime", frame.ErrClosed)
	}
	h := &hostState{
		domain:              new(frame.LifetimeDomain),
		useDomain:           new(frame.LifetimeDomain),
		admission:           admission,
		lifetime:            config.Lifetime,
		limits:              limits,
		durable:             durable,
		readAcceptedBinding: config.ReadAcceptedBinding,
		log:                 cmp.Or(config.Log, slog.New(slog.DiscardHandler)),
		drivers:             make(map[frame.Profile]registeredDriver),
		contracts:           make(contractRegistry),
		installations:       newInstallationSet(0),
		resident: residentInstances{
			byID:           make(map[string]*unitInstance),
			bySlot:         make(map[instanceSlot]*unitInstance),
			byInstallation: make(bindingDependents[*unitInstance]),
		},
		catalog: newCatalog(limits.MaxPublications),
		uses:    newActiveUses(),
		routes:  make(map[*eventRoute]struct{}),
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
	if lo.IsNil(c.Authority) {
		return Admission{}, nil, fmt.Errorf("%w: Config.Authority is a nil pointer", frame.ErrInvalid)
	}
	admission, durable := c.Authority.BindHost()
	if !admission.Valid() {
		return Admission{}, nil, fmt.Errorf("%w: the authority has no admission", frame.ErrInvalid)
	}
	if durable != nil && (lo.IsNil(durable) || durable.Epoch() == 0) {
		return Admission{}, nil, fmt.Errorf("%w: the durable authority has no epoch", frame.ErrInvalid)
	}
	return admission, durable, nil
}

func (h *hostState) Admission() Admission { return h.admission }
func (h *hostState) Log() *slog.Logger    { return h.log }

func (h *hostState) RegisterDriver(driver Driver) error {
	if lo.IsNil(driver) {
		return fmt.Errorf("%w: the driver is nil", frame.ErrInvalid)
	}
	profile := driver.Profile()
	if err := profile.Validate(); err != nil {
		return err
	}
	if profile == frame.NativeGo {
		return fmt.Errorf("%w: profile %s takes no driver", frame.ErrInvalid, profile)
	}
	registered := registeredDriver{Driver: driver}
	if bound, ok := driver.(RealmDriver); ok {
		registered.realmBound = bound.RealmBound()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return errHostClosed
	}
	if _, exists := h.drivers[profile]; exists {
		return fmt.Errorf("%w: profile %s already has a driver", frame.ErrInvalid, profile)
	}
	h.drivers[profile] = registered
	return nil
}

func (h *hostState) Driver(profile frame.Profile) (Driver, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	driver, ok := h.drivers[profile]
	return driver.Driver, ok
}

func (h *hostState) realmLocked(unit frame.UnitDeclaration, realm RealmID) (RealmID, error) {
	if !h.drivers[unit.Profile].realmBound {
		return "", nil
	}
	if err := realm.Validate(); err != nil {
		return "", err
	}
	return realm, nil
}

// Observations lists every instance that has not retired, with the consumers
// and Uses that hold it.
func (h *hostState) Observations() []InstanceObservation {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := make([]InstanceObservation, 0, len(h.resident.byID))
	indices := make(map[*unitInstance]int, len(h.resident.byID))
	for _, instance := range h.resident.byID {
		indices[instance] = len(result)
		result = append(result, instance.observationLocked())
	}
	for _, instance := range h.resident.byID {
		for _, hold := range instance.providerHolds {
			provider := &result[indices[hold.instance]]
			provider.ConsumerInstances = append(provider.ConsumerInstances, instance.id)
		}
	}
	for _, use := range h.uses.byID {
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
		return cmp.Or(a.Source.Compare(b.Source), cmp.Compare(a.Generation, b.Generation))
	})
	return result
}

func (h *hostState) Close(ctx context.Context) (frame.CloseOutcome, error) {
	if h == nil {
		return frame.CloseOutcome{}, fmt.Errorf("%w: the Host is empty", frame.ErrInvalid)
	}
	var retries []*operation.Completion[struct{}]
	causes := h.lifetime.ObserveCloseCauses()
	h.mu.Lock()
	for _, use := range h.uses.byID {
		if use.retirement.Failure() != nil {
			retries = append(retries, use.retirement.Attempt())
		}
	}
	h.mu.Unlock()
	exit := h.lifetime.BeginClose(frame.ErrClosed)
	var observed []error
	for _, retry := range retries {
		_, err := retry.Wait(ctx)
		observed = append(observed, err)
	}
	outcome, err := exit.Wait(ctx)
	return outcome, causes.Join(append(observed, err)...)
}

func (h Host) Valid() bool { return h.hostState != nil }
