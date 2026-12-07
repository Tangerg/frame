package host_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestRestorationCannotRollBackCommittedConfiguration(t *testing.T) {
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "restoration.db"), Admission: framehost.NewAdmission()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host := testHost(t, framehost.Config{Authority: store})
	prepared := make(chan []byte, 1)
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("restoration-original-authority")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			prepared <- setup.Configuration()
			return nil, nil
		},
	}}})
	testcheck.NoError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Configuration: []byte("original"), Enabled: true})
	testcheck.NoError(t, err)
	previous, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	updated := []byte("committed update")
	testcheck.NoError(t, host.Replace(t.Context(), "worker", plugin, updated))
	if len(previous) != 1 || !bytes.Equal(previous[0].Configuration, []byte("original")) {
		t.Fatalf("previous read did not retain the superseded configuration: %+v", previous)
	}
	testcheck.ErrorIs(t, store.ConfirmRestoredInstallations(t.Context()), frame.ErrInvalid, "confirmation outside the original restoration")
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	_, err = host.ActivateUnit(t.Context(), "", installed.Unit("main"))
	testcheck.NoError(t, err)
	if actual := <-prepared; !bytes.Equal(actual, updated) {
		t.Errorf("restoration executed a superseded configuration: prepared=%q committed=%q", actual, updated)
	}
	current, found := host.Installation("worker")
	durable, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	if !found || len(durable) != 1 || !bytes.Equal(current.Configuration, durable[0].Configuration) {
		t.Fatalf("restoration advanced a competing installation record: host=%q durable=%+v", current.Configuration, durable)
	}
}

func TestRestorationReadAndConfirmationShareInstallationAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		reading, resume := make(chan struct{}), make(chan struct{})
		resumeRead := sync.OnceFunc(func() { close(resume) })
		defer resumeRead()
		store.read = func(context.Context) error {
			if _, found := host.Installation("worker"); !found {
				t.Error("authority read lost the current installation")
			}
			close(reading)
			<-resume
			return nil
		}
		confirming, finish := make(chan struct{}), make(chan struct{})
		finishConfirmation := sync.OnceFunc(func() { close(finish) })
		defer finishConfirmation()
		store.confirm = func(context.Context) error {
			close(confirming)
			<-finish
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		<-reading
		updated := []byte("committed after restoration")
		changed := make(chan error, 1)
		go func() { changed <- host.Replace(t.Context(), "worker", plugin, updated) }()
		synctest.Wait()
		select {
		case err := <-changed:
			t.Fatalf("installation mutation bypassed restoration admission: %v", err)
		default:
		}
		resumeRead()
		<-confirming
		synctest.Wait()
		select {
		case err := <-changed:
			t.Fatalf("installation mutation bypassed restoration confirmation: %v", err)
		default:
		}
		finishConfirmation()
		testcheck.NoError(t, <-restored)
		testcheck.NoError(t, <-changed)
		store.read = nil
		records, err := store.Installations(t.Context())
		current, found := host.Installation("worker")
		if err != nil || len(records) != 1 || !found || !bytes.Equal(current.Configuration, updated) || !bytes.Equal(records[0].Configuration, updated) {
			t.Fatalf("restoration overwrote the later commit: host=%+v durable=%+v error=%v", current, records, err)
		}
	})
}

func TestHostCloseJoinsOriginalRestorationRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		committed, _ := host.Installation("worker")
		committed.Configuration = []byte("unprojected committed configuration")
		store.setRecords(committed)
		reading, resume := make(chan context.Context, 1), make(chan struct{})
		resumeRead := sync.OnceFunc(func() { close(resume) })
		defer resumeRead()
		store.read = func(ctx context.Context) error {
			reading <- ctx
			<-resume
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		original := <-reading
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		outcome, err := host.Close(canceled)
		synctest.Wait()
		if outcome.Released || outcome.ActiveWork != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked original read was reported released: %+v %v", outcome, err)
		}
		if !errors.Is(frame.ContextError(original), frame.ErrClosed) {
			t.Fatal("Host close did not cancel the original restoration read")
		}
		resumeRead()
		testcheck.ErrorIs(t, <-restored, frame.ErrClosed, "restoration projected after Host close")
		if current, _ := host.Installation("worker"); len(current.Configuration) != 0 {
			t.Fatalf("closed Host accepted a late authority read: %+v", current)
		}
		if outcome, err := host.Close(t.Context()); !outcome.Released || outcome.ActiveWork != 0 || err != nil {
			t.Fatalf("completed original read remained active: %+v %v", outcome, err)
		}
	})
}

func TestHostCloseJoinsOriginalRestorationConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		record, _ := host.Installation("worker")
		record.Configuration = []byte("projected before confirmation")
		store.setRecords(record)
		confirming, resume := make(chan struct{}), make(chan struct{})
		finishConfirmation := sync.OnceFunc(func() { close(resume) })
		defer finishConfirmation()
		store.confirm = func(context.Context) error {
			close(confirming)
			<-resume
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		<-confirming
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		outcome, err := host.Close(canceled)
		if outcome.Released || outcome.ActiveWork != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked confirmation was reported released: %+v %v", outcome, err)
		}
		finishConfirmation()
		testcheck.NoError(t, <-restored)
		if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
			t.Fatalf("completed confirmation remained active: %+v %v", outcome, err)
		}
	})
}

func TestRestorationReadFailurePreservesRecoveryAndCancellation(t *testing.T) {
	failure := errors.New("test: committed installations unavailable")
	for _, test := range []struct {
		name     string
		cancel   bool
		readErr  error
		recovery bool
	}{
		{name: "storage failure", readErr: failure, recovery: true},
		{name: "request cancellation", cancel: true, readErr: context.Canceled},
		{name: "cancellation after successful read", cancel: true},
		{name: "cancellation with storage failure", cancel: true, readErr: errors.Join(context.Canceled, failure), recovery: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newRestorationStore()
			host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
			plugin := installNative(t, host, "worker")
			record, _ := host.Installation("worker")
			record.Configuration = []byte("durable recovery target")
			store.setRecords(record)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store.read = func(context.Context) error {
				if test.cancel {
					cancel()
				}
				return test.readErr
			}
			err := host.Restore(ctx, []*framehost.Plugin{plugin})
			if err == nil || test.readErr != nil && !errors.Is(err, test.readErr) || test.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("restoration lost the original read failure: %v", err)
			}
			if recovery := host.Admission().RecoveryError(); errors.Is(recovery, framehost.ErrRecoveryRequired) != test.recovery {
				t.Errorf("read failure established the wrong barrier: %v", recovery)
			}
			if current, _ := host.Installation("worker"); len(current.Configuration) != 0 {
				t.Fatalf("failed restoration partially published: %+v", current)
			}
			if store.confirmed != 0 {
				t.Error("failed restoration confirmed records it never projected")
			}
		})
	}
}

func TestRestorationConfirmsItsProjectionToTheAuthority(t *testing.T) {
	store := newRestorationStore()
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	plugin := installNative(t, host, "worker")
	var confirmation context.Context
	store.confirm = func(ctx context.Context) error {
		confirmation = ctx
		if err := host.Admission().CheckMaintenance(ctx); err != nil {
			return err
		}
		if err := host.Admission().CheckAdmitted(ctx); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("maintenance authorized an unrelated mutation: %v", err)
		}
		return nil
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.ErrorIs(t, host.Admission().CheckMaintenance(confirmation), frame.ErrInvalid, "confirmation kept its maintenance admission")
	if store.confirmed != 1 {
		t.Fatalf("restoration confirmed its projection %d times", store.confirmed)
	}
}

func TestInterruptedRestorationReadFencesOriginalAdmission(t *testing.T) {
	failure := errors.New("test: interrupted installation read")
	store := newRestorationStore()
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	plugin := installNative(t, host, "worker")
	store.read = func(context.Context) error { panic(failure) }
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		err := host.Restore(t.Context(), []*framehost.Plugin{plugin})
		t.Errorf("original storage interruption returned normally: %v", err)
	}()
	if recovered := <-done; recovered != failure {
		t.Fatalf("original read interruption changed: %v", recovered)
	}
	testcheck.ErrorIs(t, host.Admission().Admit(t.Context(), func(context.Context) error {
		t.Error("interrupted restoration left normal admission open")
		return nil
	}), framehost.ErrRecoveryRequired, "original admission was not fenced")
	if outcome, err := host.Close(t.Context()); !outcome.Released || outcome.ActiveWork != 0 || err != nil {
		t.Fatalf("interrupted original read stranded Host work: %+v %v", outcome, err)
	}
}

func TestRestorationRequiresOriginalExecutionExitProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		var execution frame.ResourceHandle
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				var err error
				execution, err = setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				}})
				return nil, err
			},
		})
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		_, err := host.ActivateUnit(t.Context(), "", root)
		testcheck.NoError(t, err)
		testcheck.NoError(t, host.Retire(t.Context(), "worker"))
		synctest.Wait()
		var reads int
		store.read = func(context.Context) error { reads++; return nil }
		if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); !errors.Is(err, framehost.ErrInUse) || reads != 0 {
			t.Fatalf("restoration read past an unconfirmed original exit: reads=%d error=%v", reads, err)
		}
		testcheck.NoError(t, execution.ConfirmReleased(nil))
		testcheck.NoError(t, host.WaitRetired(t.Context(), "worker"))
		if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); err != nil || reads != 1 || len(host.Observations()) != 0 {
			t.Fatalf("original proof did not permit resource-free restoration: reads=%d error=%v", reads, err)
		}
	})
}

func TestVolatileHostHasNoInstallationRestorationAuthority(t *testing.T) {
	host := testHost(t, framehost.Config{})
	testcheck.ErrorIs(t, host.Restore(t.Context(), nil), frame.ErrInvalid, "volatile Host accepted installation restoration")
}

type restorationStore struct {
	mu        sync.Mutex
	records   map[framehost.InstallationID]framehost.InstallationRecord
	read      func(context.Context) error
	confirm   func(context.Context) error
	confirmed int
}

func newRestorationStore(records ...framehost.InstallationRecord) *restorationStore {
	store := new(restorationStore)
	store.setRecords(records...)
	return store
}

func (s *restorationStore) setRecords(records ...framehost.InstallationRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = make(map[framehost.InstallationID]framehost.InstallationRecord, len(records))
	for _, record := range records {
		s.records[record.ID] = record.Clone()
	}
}

func (s *restorationStore) CommitInstallation(ctx context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	if err := frame.ContextError(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if change.After != nil {
		s.records[change.After.ID] = change.After.Clone()
	} else {
		delete(s.records, change.Before.ID)
	}
	return framehost.Committed, nil
}

func (*restorationStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	return nil
}

func (s *restorationStore) ConfirmRestoredInstallations(ctx context.Context) error {
	if s.confirm != nil {
		if err := s.confirm(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmed++
	return nil
}

func (s *restorationStore) Installations(ctx context.Context) ([]framehost.InstallationRecord, error) {
	if s.read != nil {
		if err := s.read(ctx); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]framehost.InstallationRecord, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record.Clone())
	}
	return records, nil
}

type interruptedInstallationStore struct {
	committed *framehost.InstallationRecord
	commit    func()
	confirm   func()
}

func (s *interruptedInstallationStore) CommitInstallation(_ context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	s.committed = nil
	if change.After != nil {
		record := change.After.Clone()
		s.committed = &record
	}
	if s.commit != nil {
		s.commit()
	}
	return framehost.Committed, nil
}

func (*interruptedInstallationStore) ConfirmRestoredInstallations(context.Context) error { return nil }

func (s *interruptedInstallationStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	if s.confirm != nil {
		s.confirm()
	}
	return nil
}

func (s *interruptedInstallationStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	if s.committed == nil {
		return nil, nil
	}
	return []framehost.InstallationRecord{s.committed.Clone()}, nil
}

func TestCommittedWithdrawalRetiresBeforeStorageConfirmation(t *testing.T) {
	for _, pending := range []bool{false, true} {
		phase := "ready"
		if pending {
			phase = "preparing"
		}
		for _, operation := range []struct {
			name   string
			change func(context.Context, framehost.Host, *framehost.Plugin) error
		}{
			{"disable", func(ctx context.Context, host framehost.Host, _ *framehost.Plugin) error {
				return host.Disable(ctx, "worker")
			}},
			{"replace", func(ctx context.Context, host framehost.Host, plugin *framehost.Plugin) error {
				return host.Replace(ctx, "worker", plugin, []byte("next configuration"))
			}},
			{"update", func(ctx context.Context, host framehost.Host, plugin *framehost.Plugin) error {
				original, _ := host.Installation("worker")
				_, err := host.Update(ctx, original, framehost.InstallationConfig{ID: "worker", Plugin: plugin, Configuration: []byte("next configuration"), Enabled: true})
				return err
			}},
			{"uninstall", func(ctx context.Context, host framehost.Host, _ *framehost.Plugin) error {
				return host.Uninstall(ctx, "worker")
			}},
		} {
			t.Run(phase+"/"+operation.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					storage := &interruptedInstallationStore{}
					host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
					entered := make(chan struct{})
					var cleanups atomic.Int32
					plugin := installNative(t, host, "worker", framehost.Unit{
						Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
						Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
							if _, err := setup.Cleanup("original resource", func() error { cleanups.Add(1); return nil }); err != nil {
								return nil, err
							}
							close(entered)
							if pending {
								<-ctx.Done()
								return nil, frame.ContextError(ctx)
							}
							return nil, nil
						},
					})
					activated := make(chan error, 1)
					go func() {
						_, err := host.ActivateUnit(t.Context(), "", framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
						activated <- err
					}()
					<-entered
					if !pending {
						testcheck.NoError(t, <-activated)
					}
					confirming, confirm := make(chan struct{}), make(chan struct{})
					storage.confirm = func() { close(confirming); <-confirm }
					changed := make(chan error, 1)
					go func() { changed <- operation.change(t.Context(), host, plugin) }()
					<-confirming
					synctest.Wait()
					if cleanups.Load() != 1 || len(host.Observations()) != 0 {
						t.Errorf("committed withdrawal left retirement behind storage confirmation: cleanups=%d observations=%+v", cleanups.Load(), host.Observations())
					}
					close(confirm)
					if err := <-changed; err != nil {
						t.Fatalf("original committed transition did not confirm: %v", err)
					}
					if pending {
						if err := <-activated; err == nil {
							t.Error("withdrawn preparation published readiness")
						}
					}
					if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 1 {
						t.Fatalf("original retirement was replaced or repeated: cleanups=%d error=%v", cleanups.Load(), err)
					}
				})
			})
		}
	}
}

func TestCommittedWithdrawalDrainsUsesDuringStorageConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		storage := &interruptedInstallationStore{}
		host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
		root, cleanups := installCleanupProbe(t, host, "worker", "original resource")
		owner, scope := ownerAndScope(t, host)
		use, err := host.AcquireUnit(t.Context(), "", root, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(t, err)
		confirming, confirm := make(chan struct{}), make(chan struct{})
		storage.confirm = func() { close(confirming); <-confirm }
		changed := make(chan error, 1)
		go func() { changed <- host.Disable(t.Context(), "worker") }()
		<-confirming
		synctest.Wait()
		work, err := use.Enter(t.Context())
		if err != nil {
			close(confirm)
			<-changed
			t.Fatalf("withdrawal revoked a draining Use: %v", err)
		}
		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		closed := make(chan closeResult, 1)
		go func() { outcome, err := use.Close(t.Context()); closed <- closeResult{outcome, err} }()
		synctest.Wait()
		if cleanups.Load() != 0 {
			t.Errorf("withdrawal released an active borrow: cleanups=%d", cleanups.Load())
		}
		work.Finish()
		result := <-closed
		synctest.Wait()
		if !result.outcome.Released || result.err != nil || cleanups.Load() != 1 {
			t.Errorf("drained Use did not finish its original retirement during confirmation: cleanups=%d outcome=%+v error=%v", cleanups.Load(), result.outcome, result.err)
		}
		close(confirm)
		testcheck.NoError(t, <-changed)
		if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 1 {
			t.Fatalf("confirmation repeated the original retirement: cleanups=%d error=%v", cleanups.Load(), err)
		}
	})
}

func TestCommittedWithdrawalRetainsOriginalExitProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		storage := &interruptedInstallationStore{}
		host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
		var preparations, cleanups atomic.Int32
		var original frame.ResourceHandle
		var originalLifetime frame.Lifetime
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				generation := preparations.Add(1)
				resource, err := setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
					cleanups.Add(1)
					if generation == 1 {
						return frame.ResourceUnconfirmed, nil
					}
					return frame.ResourceReleased, nil
				}})
				if generation == 1 {
					original, originalLifetime = resource, setup.Lifetime()
				}
				return nil, err
			},
		})
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		_, err := host.ActivateUnit(t.Context(), "", root)
		testcheck.NoError(t, err)
		confirming, confirm := make(chan struct{}), make(chan struct{})
		storage.confirm = func() { close(confirming); <-confirm }
		changed := make(chan error, 1)
		go func() { changed <- host.Disable(t.Context(), "worker") }()
		<-confirming
		synctest.Wait()
		if outcome, closing := originalLifetime.CloseOutcome(); !closing || outcome.Released || cleanups.Load() != 1 {
			t.Errorf("withdrawal did not retain the original unconfirmed exit: closing=%t cleanups=%d outcome=%+v", closing, cleanups.Load(), outcome)
		}
		close(confirm)
		testcheck.NoError(t, <-changed)
		storage.confirm = nil
		testcheck.NoError(t, host.Enable(t.Context(), "worker"))
		if _, err := host.ActivateUnit(t.Context(), "", root); !errors.Is(err, framehost.ErrInUse) || preparations.Load() != 1 {
			t.Errorf("confirmation substituted for original exit proof: preparations=%d error=%v", preparations.Load(), err)
		}
		testcheck.NoError(t, original.ConfirmReleased(nil))
		testcheck.NoError(t, host.WaitRetired(t.Context(), "worker"))
		if _, err := host.ActivateUnit(t.Context(), "", root); err != nil || preparations.Load() != 2 {
			t.Fatalf("late original proof did not admit fresh preparation: preparations=%d error=%v", preparations.Load(), err)
		}
		testcheck.NoError(t, host.Retire(t.Context(), "worker"))
		if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 2 {
			t.Fatalf("late proof replaced or repeated original cleanup: cleanups=%d error=%v", cleanups.Load(), err)
		}
	})
}

func TestInterruptedInstallationWriteRequiresRecovery(t *testing.T) {
	cause := errors.New("installation storage interrupted")
	for _, operation := range []string{"install", "disable", "uninstall"} {
		for _, phase := range []string{"commit", "confirm"} {
			t.Run(operation+"/"+phase, func(t *testing.T) {
				ctx := testContext(t)
				store := &interruptedInstallationStore{}
				host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
				prepared := make(chan string, 1)
				var cleanups atomic.Int32
				plugin, err := framehost.Define(framehost.Definition{
					Revision: value.Hash([]byte("interrupted-installation")),
					Units: []framehost.Unit{{
						Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
						Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
							prepared <- setup.InstanceID()
							_, err := setup.Cleanup("original resource", func() error { cleanups.Add(1); return nil })
							return nil, err
						},
					}},
				})
				testcheck.NoError(t, err)
				apply := func() error {
					_, err := host.Install(ctx, framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
					return err
				}
				var instanceID string
				if operation != "install" {
					testcheck.NoError(t, apply())
					root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
					_, err := host.ActivateUnit(ctx, "", root)
					testcheck.NoError(t, err)
					instanceID = <-prepared
					if operation == "disable" {
						apply = func() error { return host.Disable(ctx, "worker") }
					} else {
						apply = func() error { return host.Uninstall(ctx, "worker") }
					}
				}
				if phase == "commit" {
					store.commit = func() { panic(cause) }
				} else {
					store.confirm = func() { panic(cause) }
				}
				done := make(chan any, 1)
				go func() {
					defer func() { done <- recover() }()
					if err := apply(); err != nil {
						t.Errorf("interruption became a normal error: %v", err)
					}
					t.Error("interrupted storage returned normally")
				}()
				select {
				case recovered := <-done:
					if recovered != cause {
						t.Fatalf("original interruption changed: %v", recovered)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if operation == "uninstall" && store.committed != nil || operation != "uninstall" && (store.committed == nil || store.committed.Enabled != (operation == "install")) {
					t.Fatalf("original committed record was lost: %+v", store.committed)
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted installation left admission open")
				admitted := false
				err = host.Admission().Admit(ctx, func(context.Context) error { admitted = true; return nil })
				if admitted || !errors.Is(err, framehost.ErrRecoveryRequired) {
					t.Fatalf("new work passed the recovery barrier: admitted=%t, error=%v", admitted, err)
				}
				if operation == "install" {
					return
				}
				if phase == "confirm" {
					if err := host.WaitInstanceRetired(ctx, instanceID); err != nil {
						t.Fatalf("confirmation interruption stranded accepted retirement: %v", err)
					}
					if cleanups.Load() != 1 {
						t.Fatalf("accepted retirement lost its original cleanup: %d", cleanups.Load())
					}
					return
				}
				observations := host.Observations()
				if len(observations) != 1 || observations[0].ID != instanceID || observations[0].State != framehost.Ready || cleanups.Load() != 0 {
					t.Fatalf("unknown commit retired an unconfirmed transition: cleanups=%d, observations=%+v", cleanups.Load(), observations)
				}
			})
		}
	}
}

func TestInterruptedEnableRecoversOriginalTransition(t *testing.T) {
	store := &interruptedInstallationStore{}
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	var prepared atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			prepared.Add(1)
			return nil, nil
		},
	})
	testcheck.NoError(t, host.Disable(t.Context(), "provider"))
	store.commit = func() { panic("original enable interrupted") }
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		_ = host.Enable(t.Context(), "provider")
		t.Error("interrupted enable returned")
	}()
	<-done
	store.commit = nil
	testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
	testcheck.ErrorIs(t, host.Disable(t.Context(), "provider"), framehost.ErrRecoveryRequired, "another operation replaced the original unresolved enable")
	records, err := store.Installations(t.Context())
	if err != nil || len(records) != 1 || !records[0].Enabled {
		t.Fatalf("interrupted enable did not actually commit: %+v, %v", records, err)
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
	if _, err := host.ActivateUnit(t.Context(), "", records[0].Unit("main")); err != nil || prepared.Load() != 1 {
		t.Fatalf("recovered enable retained the old fence: setups=%d, error=%v", prepared.Load(), err)
	}
}
