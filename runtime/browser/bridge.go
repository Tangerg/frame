package browser

import (
	"context"
	"fmt"
	"sync"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type ModuleSource interface {
	Module(context.Context, framehost.UnitBinding) (Artifact, error)
}

// RemoteSource connects a portable import to a provider outside the Realm.
// Import must give every session and call resource to setup before it returns.
// Knowing the token must not be enough to call the provider.
type RemoteSource interface {
	Import(context.Context, framehost.Setup, frame.BoundValue) (token string, err error)
}

type BridgeConfig struct {
	Host   framehost.Host
	Source ModuleSource
	Remote RemoteSource
	// PublicConfiguration returns what the browser may see of an installation's
	// configuration, which can contain credentials. Without it the browser sees
	// an empty object.
	PublicConfiguration func(context.Context, framehost.Setup) ([]byte, error)
	MaxRealms           int
	MaxPending          int
	MaxMessageBytes     int64
	Points              []frame.ContractRef
}

// Credentials authenticate one Realm. Give them only to the application's own
// page, never to a plugin module or in a URL.
type Credentials struct {
	MaxMessageBytes int64             `json:"maxMessageBytes"`
	Realm           framehost.RealmID `json:"realm"`
	Token           string            `json:"token"`
	ResumeToken     string            `json:"resumeToken"`
}

// Bridge is the driver for browser units and the Host side of every Realm's
// control channel.
type Bridge struct {
	config BridgeConfig
	points map[frame.ContractRef]struct{}
	store  sqlite.Store
	signer realmSigner

	mu       sync.Mutex
	openings map[string]*realmOpening
	sessions map[framehost.RealmID]*realmSession
}

const (
	defaultMaxRealms       = 64
	defaultMaxPending      = 4096
	defaultMaxMessageBytes = 4 << 20
)

func NewBridge(ctx context.Context, config BridgeConfig) (*Bridge, error) {
	if !config.Host.Valid() || lo.IsNil(config.Source) {
		return nil, fmt.Errorf("%w: BridgeConfig needs a Host and a Source", frame.ErrInvalid)
	}
	if config.Remote != nil && lo.IsNil(config.Remote) {
		return nil, fmt.Errorf("%w: BridgeConfig.Remote is a nil pointer", frame.ErrInvalid)
	}
	store, ok := config.Host.Durable().(sqlite.Store)
	if !ok {
		return nil, fmt.Errorf("%w: a Bridge needs a Host with a SQLite store", frame.ErrInvalid)
	}
	var err error
	if config.MaxRealms, err = frame.ResolveLimit("MaxRealms", config.MaxRealms, defaultMaxRealms); err != nil {
		return nil, err
	}
	if config.MaxPending, err = frame.ResolveLimit("MaxPending", config.MaxPending, defaultMaxPending); err != nil {
		return nil, err
	}
	if config.MaxMessageBytes, err = frame.ResolveLimit("MaxMessageBytes", config.MaxMessageBytes, defaultMaxMessageBytes); err != nil {
		return nil, err
	}
	for _, point := range config.Points {
		if err := point.Validate(); err != nil {
			return nil, fmt.Errorf("BridgeConfig.Points: %w", err)
		}
		if point.Kind != frame.PointKind {
			return nil, fmt.Errorf("%w: %s in BridgeConfig.Points is not a point", frame.ErrInvalid, point)
		}
	}
	bridge := &Bridge{
		config:   config,
		points:   lo.Keyify(config.Points),
		store:    store,
		signer:   newRealmSigner(),
		openings: make(map[string]*realmOpening),
		sessions: make(map[framehost.RealmID]*realmSession),
	}
	if err := bridge.settleDestroyedDocuments(ctx); err != nil {
		return nil, err
	}
	return bridge, nil
}

var (
	_ framehost.RealmDriver     = (*Bridge)(nil)
	_ framehost.ExportValidator = (*Bridge)(nil)
)

func (*Bridge) Profile() frame.Profile { return frame.BrowserJS }
func (*Bridge) RealmBound() bool       { return true }
