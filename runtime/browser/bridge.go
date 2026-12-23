package browser

import (
	"context"
	"fmt"
	"strconv"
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
// before returning. A descriptor alone never creates a callable transport.
type RemoteSource interface {
	Import(context.Context, framehost.Setup, frame.BoundValue) (RemoteImport, error)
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
	Authority       Authority         `json:"authority"`
	Realm           framehost.RealmID `json:"realm"`
	Token           string            `json:"token"`
	ResumeToken     string            `json:"resumeToken"`
}

// Bridge is the browser-js driver and the Host side of every Realm's control
// channel. Its tables project Host and SQLite owners for one authority epoch.
type Bridge struct {
	config    BridgeConfig
	points    map[string]frame.ContractRef
	store     sqlite.Store
	authority Authority
	signer    realmSigner

	// mu guards every table below and the mutable state of their entries.
	mu             sync.Mutex
	openings       map[string]*realmOpening
	sessions       boundedTable[framehost.RealmID, *realmSession]
	executionSlots int
	operations     map[string]*operationSlot
	snapshotSlots  int
	uses           map[string]*browserUse
}

// An observed exit closes admission before the original Use joins settlement.
type browserUse struct {
	grant        UseGrant
	use          framehost.Use
	resource     frame.ResourceHandle
	exitObserved bool
}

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
	points, err := indexPoints(config.Points)
	if err != nil {
		return nil, err
	}
	bridge := &Bridge{
		config:     config,
		points:     points,
		store:      store,
		authority:  Authority{ID: store.ID(), Epoch: strconv.FormatUint(store.Epoch(), 10)},
		signer:     newRealmSigner(),
		openings:   make(map[string]*realmOpening),
		sessions:   newBoundedTable[framehost.RealmID, *realmSession]("realms", config.MaxRealms),
		operations: make(map[string]*operationSlot),
		uses:       make(map[string]*browserUse),
	}
	if err := bridge.recoverDocuments(ctx); err != nil {
		return nil, err
	}
	return bridge, nil
}

func indexPoints(points []frame.ContractRef) (map[string]frame.ContractRef, error) {
	index := make(map[string]frame.ContractRef, len(points))
	for _, point := range points {
		if err := point.Validate(); err != nil {
			return nil, fmt.Errorf("browser: configured point: %w", err)
		}
		if point.Kind != frame.PointKind {
			return nil, fmt.Errorf("%w: browser configured point requires a point contract", frame.ErrInvalid)
		}
		if _, duplicate := index[point.Name]; duplicate {
			return nil, fmt.Errorf("%w: duplicate browser point name %q", frame.ErrInvalid, point.Name)
		}
		index[point.Name] = point
	}
	return index, nil
}

var (
	_ framehost.RealmDriver     = (*Bridge)(nil)
	_ framehost.ExportValidator = (*Bridge)(nil)
)

func (*Bridge) Profile() frame.Profile { return frame.BrowserJS }
func (*Bridge) RealmBound() bool       { return true }
func (b *Bridge) Authority() Authority { return b.authority }

const useResourcePrefix = "browser use "
