package document

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"

	"github.com/Tangerg/frame/runtime/browser"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

type Config struct {
	MaxSubmissionsPerOwner int
	Database               string
	ContentDirectory       string
	DocumentsDirectory     string
	Publisher              Publisher
	// Log receives the causes that an HTTP answer does not explain. Nil
	// discards them.
	Log *slog.Logger
}

const (
	fileInstallationID      frame.InstallationID = "files"
	converterInstallationID frame.InstallationID = "converter"
	validatorInstallationID frame.InstallationID = "validators"
	previewInstallationID   frame.InstallationID = "preview"
)

type App struct{ *applicationState }

type applicationState struct {
	host       framehost.Host
	store      sqlite.Store
	content    distribution.Store
	bridge     *browser.Bridge
	contracts  Contracts
	native     nativeReleases
	owner      sqlite.Owner
	lifetime   frame.Lifetime
	scope      framehost.ScopeGrant
	publisher  Publisher
	recoveryMu sync.Mutex
	mu         sync.Mutex
	runs       map[string]*taskRun
	update     *converterUpdate
}

func (a App) Host() framehost.Host { return a.host }
func (a App) Store() sqlite.Store  { return a.store }
func (a App) Contracts() Contracts { return a.contracts }

func Open(ctx context.Context, config Config) (_ App, err error) {
	if config.Database == "" || config.ContentDirectory == "" || config.DocumentsDirectory == "" {
		return App{}, errors.New("document: Config needs a Database, a ContentDirectory and a DocumentsDirectory")
	}
	if config.Publisher != nil && config.Publisher.Identity().IsZero() {
		return App{}, fmt.Errorf("%w: Config.Publisher has no Identity", frame.ErrInvalid)
	}
	contracts, err := NewContracts()
	if err != nil {
		return App{}, err
	}
	native, err := newNativeReleases(contracts)
	if err != nil {
		return App{}, err
	}
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: config.Database, Admission: admission, Owners: []sqlite.OwnerSchema{taskSchema()}, MaxRequestBytes: maximumTaskBytes, MaxSubmissionsPerOwner: config.MaxSubmissionsPerOwner})
	if err != nil {
		return App{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, store.Close())
		}
	}()
	owner, err := store.Owner(taskOwnerID)
	if err != nil {
		return App{}, err
	}
	a := App{&applicationState{store: store, contracts: contracts, native: native, owner: owner, lifetime: frame.NewLifetime(context.Background()), publisher: config.Publisher, runs: make(map[string]*taskRun)}}
	if err := a.openHost(ctx, config); err != nil {
		return App{}, err
	}
	return a, nil
}

func (a App) openHost(ctx context.Context, config Config) (err error) {
	host, err := framehost.New(context.Background(), framehost.Config{ReadAcceptedBinding: a.readQueuedBinding, Lifetime: a.lifetime, Authority: a.store, UseOwners: []framehost.UseOwner{a.owner.UseOwner()}, Log: config.Log})
	if err != nil {
		return err
	}
	a.host = host
	var trust previewTrust
	content, err := distribution.Open(distribution.Config{Directory: config.ContentDirectory, Admission: host.Admission(), Trust: trust.check, Retained: a.retainsRelease})
	if err != nil {
		return err
	}
	a.content = content
	defer func() {
		if err != nil {
			outcome, closeErr := host.Close(context.WithoutCancel(ctx))
			err = errors.Join(err, closeErr)
			if outcome.Released {
				err = errors.Join(err, content.Close(context.WithoutCancel(ctx)))
			}
		}
	}()
	resources, err := distribution.NewResourceDriver(content)
	if err != nil {
		return err
	}
	contracts := a.contracts
	if err := host.Register(contracts.Files, contracts.Converters, contracts.Validators, contracts.Previews, contracts.Theme); err != nil {
		return err
	}
	if err := host.RegisterDriver(resources); err != nil {
		return err
	}
	bridge, err := browser.NewBridge(ctx, browser.BridgeConfig{Host: host, Source: moduleSource{store: content}, Points: []frame.ContractRef{contracts.Previews.Ref()}})
	if err != nil {
		return err
	}
	a.bridge = bridge
	if err := host.RegisterDriver(bridge); err != nil {
		return err
	}
	return a.restore(ctx, config.DocumentsDirectory, trust.pin)
}

type previewTrust struct{ archive value.Digest }

func (t *previewTrust) pin(archive value.Digest) { t.archive = archive }

func (t *previewTrust) check(_ context.Context, source distribution.Source, release distribution.Release) error {
	if t.archive.IsZero() || source.ArchiveDigest != t.archive || release.Manifest.Package != previewPackageName || release.Manifest.Version != previewPackageVersion {
		return fmt.Errorf("%s %s is not the preview package of this program", release.Manifest.Package, release.Manifest.Version)
	}
	return nil
}

func (a App) retainsRelease(ctx context.Context, release value.Digest) (bool, error) {
	records, err := a.store.Installations(ctx)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(records, func(record framehost.InstallationRecord) bool { return record.Release == release }) {
		return true, nil
	}
	dependencies, err := a.store.ExecutionDependencies(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(dependencies, func(dependency frame.ReleaseRef) bool { return dependency.Release == release }), nil
}

func (a App) restore(ctx context.Context, directory string, trustPreview func(value.Digest)) error {
	records, err := a.store.Installations(ctx)
	if err != nil {
		return err
	}
	if err := a.owner.RecoverPrepared(ctx); err != nil {
		return err
	}
	initialized, err := a.initialized(ctx)
	if err != nil {
		return err
	}
	definitions := a.native.definitions()
	if index := slices.IndexFunc(records, func(record framehost.InstallationRecord) bool { return record.ID == previewInstallationID }); index >= 0 {
		release, err := a.content.Inspect(ctx, records[index].Release)
		if err != nil {
			return err
		}
		preview, err := previewDefinition(release)
		if err != nil {
			return err
		}
		definitions = append(definitions, preview)
	}
	if err := a.host.Restore(ctx, definitions); err != nil {
		return err
	}
	if err := a.Recover(ctx); err != nil {
		if initialized && errors.Is(err, framehost.ErrRecoveryRequired) {
			return nil
		}
		return err
	}
	if initialized {
		return nil
	}
	return a.bootstrap(ctx, directory, trustPreview)
}

func (a App) initialized(ctx context.Context) (bool, error) {
	var initialized bool
	err := a.store.Read(ctx, func(tx sqlite.Reader) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM document_bootstrap)`).Scan(&initialized)
	})
	return initialized, err
}

func (a App) bootstrap(ctx context.Context, directory string, trustPreview func(value.Digest)) (err error) {
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	configuration, err := json.Marshal(FileConfiguration{Directory: directory})
	if err != nil {
		return err
	}
	for _, installation := range []framehost.InstallationConfig{
		{ID: fileInstallationID, Plugin: a.native.files, Configuration: configuration, Enabled: true},
		{ID: converterInstallationID, Plugin: a.native.initialConverter, Enabled: true},
		{ID: validatorInstallationID, Plugin: a.native.validators, Enabled: true},
	} {
		if _, installed := a.host.Installation(installation.ID); installed {
			continue
		}
		if _, err := a.host.Install(ctx, installation); err != nil {
			return err
		}
	}
	if _, installed := a.host.Installation(previewInstallationID); !installed {
		lease, importErr := buildPreview(ctx, a.content, a.contracts, trustPreview)
		if importErr != nil {
			return importErr
		}
		defer func() { err = errors.Join(err, lease.Close()) }()
		if _, err := lease.Install(ctx, a.host, distribution.Installation{ID: previewInstallationID, Enabled: true}); err != nil {
			return err
		}
	}
	return a.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO document_bootstrap(singleton) VALUES(1)`)
		return err
	})
}

var errPreviewUnreleased = fmt.Errorf("%w: a page of an earlier start has not released its preview", framehost.ErrRecoveryRequired)

func (a App) Recover(ctx context.Context) error {
	a.recoveryMu.Lock()
	defer a.recoveryMu.Unlock()
	if _, waiting := a.taskScope(); waiting == nil {
		return a.host.Admission().RecoveryError()
	}
	if err := a.host.Admission().Recover(ctx, func(ctx context.Context) error {
		dependencies, err := a.store.ExecutionDependencies(ctx)
		if err != nil {
			return err
		}
		if len(dependencies) != 0 {
			return errPreviewUnreleased
		}
		return nil
	}); err != nil {
		return err
	}
	scope, err := a.host.Admission().OpenScope(ctx, "document:tasks")
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.scope = scope
	a.mu.Unlock()
	return nil
}

// taskScope returns the scope of all tasks. It opens when the recovery has ended.
func (a App) taskScope() (framehost.ScopeGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.scope.Valid() {
		return framehost.ScopeGrant{}, errPreviewUnreleased
	}
	return a.scope, nil
}

// ForgetPages settles the previews of all pages except the one in the Realm open.
// Call it only after the user has said that these pages are closed.
func (a App) ForgetPages(ctx context.Context, open framehost.RealmID) error {
	unreleased, err := a.bridge.Retained(ctx)
	if err != nil {
		return err
	}
	for _, preview := range unreleased {
		if preview.Realm == open {
			continue
		}
		if err := a.bridge.DocumentDestroyed(ctx, preview.Realm); err != nil {
			return err
		}
	}
	return a.Recover(ctx)
}

func (a App) activateDocumentProviders(ctx context.Context) error {
	roots := append(a.host.DeclaredExports(a.contracts.Converters.Ref()), a.host.DeclaredExports(a.contracts.Validators.Ref())...)
	plan, err := a.host.Plan(ctx, framehost.PlanRequest{Roots: roots})
	if err != nil {
		return err
	}
	_, err = a.host.Activate(ctx, plan)
	return err
}

func (a App) plan(ctx context.Context) (framehost.BindingPlan, error) {
	if err := a.activateDocumentProviders(ctx); err != nil {
		return framehost.BindingPlan{}, err
	}
	snapshot, err := a.host.Snapshot(ctx, "", a.contracts.Converters.Ref(), a.contracts.Validators.Ref())
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	converter, err := framehost.SelectOne(snapshot, a.contracts.Converters, markdownConverterRule, PreferredConverter(markdownFormat))
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	validation, err := framehost.SelectMany(snapshot, a.contracts.Validators, ValidationOrderRule, OrderValidators)
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	return framehost.Capture(snapshot, converter.Ref(), validation.Ref())
}

func (a App) previewInstallation() (framehost.InstallationRecord, error) {
	preview, installed := a.host.Installation(previewInstallationID)
	if !installed || !preview.Enabled {
		return framehost.InstallationRecord{}, fmt.Errorf("%w: the preview is not installed or is disabled", framehost.ErrUnavailable)
	}
	return preview, nil
}

func (a App) Theme(ctx context.Context) (string, error) {
	preview, err := a.previewInstallation()
	if err != nil {
		return "", err
	}
	root := preview.Unit(themeUnitID).Export(themeExportName, a.contracts.Theme.Ref())
	plan, err := a.host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	if err != nil {
		return "", err
	}
	scope, err := a.taskScope()
	if err != nil {
		return "", err
	}
	use, err := a.host.Acquire(ctx, plan, framehost.UseConfig{Owner: a.lifetime, Scope: scope})
	if err != nil {
		return "", err
	}
	var text string
	err = framehost.BorrowExport(ctx, use, root, func(ctx context.Context, resource *distribution.Resources) error {
		data, err := resource.Read(ctx, themeResourcePath)
		text = string(data)
		return err
	})
	_, closeErr := use.Close(context.WithoutCancel(ctx))
	return text, errors.Join(err, closeErr)
}

func (a App) ActivatePreview(ctx context.Context, token string) (browser.ExitScope, error) {
	preview, err := a.previewInstallation()
	if err != nil {
		return browser.ExitScope{}, err
	}
	return a.bridge.ActivateUnit(ctx, token, preview.Unit(previewUnitID))
}

func (a App) Close(ctx context.Context) error {
	causes := a.lifetime.ObserveCloseCauses()
	a.lifetime.BeginClose(frame.ErrClosed)
	if err := a.settleTaskRuns(ctx); err != nil {
		return causes.Join(frame.ErrUnconfirmedRelease, err)
	}
	outcome, err := a.host.Close(ctx)
	err = causes.Join(err)
	if !outcome.Released {
		return err
	}
	if contentErr := a.content.Close(ctx); contentErr != nil {
		return errors.Join(err, contentErr)
	}
	return errors.Join(err, a.store.Close())
}
