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

// RemoteSource binds a declared Portable transport to an exact approved import.
// The adapter registers all sessions and call resources with the original Setup
// before returning. Its token alone never creates a callable transport.
type RemoteSource interface {
	Import(context.Context, framehost.Setup, frame.BoundValue) (token string, err error)
}

type BridgeConfig struct {
	Host   framehost.Host
	Source ModuleSource
	Remote RemoteSource
	// PublicConfiguration is the consumer's explicit public projection. Opaque
	// installation configuration may contain credentials and is never sent by
	// default. The instance keeps the original configuration digest as identity.
	PublicConfiguration func(context.Context, framehost.Setup) ([]byte, error)
	MaxRealms           int
	MaxPending          int
	MaxMessageBytes     int64
	Points              []frame.ContractRef
}

// Credentials authenticate one original Realm. They are returned only to the
// trusted application's bootstrap channel, never to plugin modules or URLs.
type Credentials struct {
	MaxMessageBytes int64             `json:"maxMessageBytes"`
	Realm           framehost.RealmID `json:"realm"`
	Token           string            `json:"token"`
	ResumeToken     string            `json:"resumeToken"`
}

// Bridge is the browser-js driver and the Host side of every Realm's control
// channel. Its tables project Host and SQLite owners for one authority epoch.
type Bridge struct {
	config BridgeConfig
	points map[frame.ContractRef]struct{}
	store  sqlite.Store
	signer realmSigner

	// mu guards every table below and the mutable state of their entries.
	mu       sync.Mutex
	openings map[string]*realmOpening
	// sessions holds nil for a Realm whose registration is not confirmed: it
	// takes a place and serves nothing.
	sessions map[framehost.RealmID]*realmSession
}

const (
	defaultMaxRealms       = 64
	defaultMaxPending      = 4096
	defaultMaxMessageBytes = 4 << 20
)

func NewBridge(ctx context.Context, config BridgeConfig) (*Bridge, error) {
	if !config.Host.Valid() || lo.IsNil(config.Source) || config.Remote != nil && lo.IsNil(config.Remote) {
		return nil, frame.ErrInvalid
	}
	store, ok := config.Host.Durable().(sqlite.Store)
	if !ok {
		return nil, fmt.Errorf("%w: browser bridge requires a SQLite host authority", frame.ErrInvalid)
	}
	var err error
	if config.MaxRealms, err = frame.ResolveLimit("browser realms", config.MaxRealms, defaultMaxRealms); err != nil {
		return nil, err
	}
	if config.MaxPending, err = frame.ResolveLimit("browser pending executions", config.MaxPending, defaultMaxPending); err != nil {
		return nil, err
	}
	if config.MaxMessageBytes, err = frame.ResolveLimit("browser message bytes", config.MaxMessageBytes, defaultMaxMessageBytes); err != nil {
		return nil, err
	}
	for _, point := range config.Points {
		if err := point.Validate(); err != nil {
			return nil, fmt.Errorf("browser: configured point: %w", err)
		}
		if point.Kind != frame.PointKind {
			return nil, fmt.Errorf("%w: browser configured point requires a point contract", frame.ErrInvalid)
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
	if err := bridge.recoverDocuments(ctx); err != nil {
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
