package distribution

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func ownerConfig(directory string) Config {
	return Config{Directory: directory, Admission: framehost.NewAdmission(), Trust: func(context.Context, Source, Release) error { return nil }, Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil }}
}

func closeStore(t *testing.T, store Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	testcheck.NoError(t, store.Close(ctx))
}

func TestDirectoryHasOneOwnerAcrossConcurrentOpenAndPathAliases(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "content")
	const contenders = 12
	var group sync.WaitGroup
	stores := make(chan Store, contenders)
	failures := make(chan error, contenders)
	for range contenders {
		group.Go(func() {
			store, err := Open(ownerConfig(directory))
			if err != nil {
				failures <- err
			} else {
				stores <- store
			}
		})
	}
	group.Wait()
	close(stores)
	close(failures)
	if len(stores) != 1 {
		t.Fatalf("concurrent directory owners = %d", len(stores))
	}
	original := <-stores
	for err := range failures {
		if !errors.Is(err, framehost.ErrInUse) {
			t.Fatalf("concurrent open = %v", err)
		}
	}
	alias := filepath.Join(filepath.Dir(directory), "alias")
	testcheck.NoError(t, os.Symlink(directory, alias))
	if duplicate, err := Open(ownerConfig(alias)); !errors.Is(err, framehost.ErrInUse) || duplicate.storeAuthority != nil {
		t.Fatalf("alias acquired the original inode: %v", err)
	}
	closeStore(t, original)
	closeStore(t, original)
	next, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	closeStore(t, next)
}

func TestCloseJoinsAcceptedIOAndLeasesAfterItsOnlyWaiterCancels(t *testing.T) {
	_, _, data, _ := packageFixture(t)
	directory := t.TempDir()
	entered, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(resume) }) })
	config := ownerConfig(directory)
	config.Trust = func(context.Context, Source, Release) error { close(entered); <-resume; return nil }
	store, err := Open(config)
	testcheck.NoError(t, err)
	closing := store
	archive := filepath.Join(t.TempDir(), "package.zip")
	testcheck.NoError(t, os.WriteFile(archive, data, 0600))
	type result struct {
		lease Lease
		err   error
	}
	installed := make(chan result, 1)
	go func() {
		lease, err := store.ImportArchive(t.Context(), archive, new(framevalue.Hash(data)), nil)
		installed <- result{lease, err}
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := closing.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled close wait = %v", err)
	}
	_, err = store.Acquire(t.Context(), framevalue.Hash([]byte("unrelated")))
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closing store admitted new claim")
	_, err = Open(ownerConfig(directory))
	testcheck.ErrorIs(t, err, framehost.ErrInUse, "cancelled wait released directory lock")
	once.Do(func() { close(resume) })
	installation := <-installed
	if installation.err != nil {
		t.Fatal(installation.err)
	}
	if _, err := installation.lease.Read(t.Context(), "theme.css"); err != nil {
		t.Fatalf("original admitted lease lost its content while closing: %v", err)
	}
	select {
	case <-store.closeDone:
		t.Fatalf("close abandoned an original lease: %v", store.closeErr)
	default:
	}
	testcheck.NoError(t, installation.lease.Close())
	select {
	case <-store.closeDone:
		if store.closeErr != nil {
			t.Fatal(store.closeErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("original close required another waiter after lease exit")
	}
	_, err = store.Inspect(t.Context(), installation.lease.Snapshot().Digest)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed Store read content")
	next, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	closeStore(t, next)
	testcheck.NoError(t, removeSealed(directory))
}

func TestRefusedRemovalReleasesDrainingStoreWithoutALease(t *testing.T) {
	directory := t.TempDir()
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	config := ownerConfig(directory)
	config.Retained = func(context.Context, framevalue.Digest) (bool, error) {
		close(entered)
		<-resume
		return true, nil
	}
	store, err := Open(config)
	testcheck.NoError(t, err)
	removed := make(chan error, 1)
	go func() { removed <- store.Remove(t.Context(), framevalue.Hash([]byte("retained"))) }()
	<-entered
	entries, err := os.ReadDir(directory)
	testcheck.NoError(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), retiringDirectoryPrefix) {
			t.Fatalf("unapproved removal created %s", entry.Name())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	testcheck.ErrorIs(t, store.Close(ctx), context.Canceled, "close during retention check")
	release()
	testcheck.ErrorIs(t, <-removed, framehost.ErrInUse, "retained release removal")
	select {
	case <-store.closeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("final operation left the directory locked")
	}
	successor, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	closeStore(t, successor)
}

func TestOriginalDirectoryReplacementAndParentSymlinkFenceEveryAccess(t *testing.T) {
	for _, replacement := range []string{"directory", "parent-symlink"} {
		t.Run(replacement, func(t *testing.T) {
			base := t.TempDir()
			parent := filepath.Join(base, "parent")
			directory := filepath.Join(parent, "content")
			store, err := Open(ownerConfig(directory))
			testcheck.NoError(t, err)
			_, _, data, _ := packageFixture(t)
			release := installArchive(t, store, data)
			lease, err := store.Acquire(t.Context(), release.Digest)
			testcheck.NoError(t, err)
			moved := filepath.Join(base, "original")
			testcheck.NoError(t, os.Rename(parent, moved))
			if replacement == "parent-symlink" {
				testcheck.NoError(t, os.Symlink(moved, parent))
			} else {
				testcheck.NoError(t, os.MkdirAll(directory, 0700))
				testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "unrelated"), []byte("untouched"), 0600))
			}
			_, err = lease.Read(t.Context(), "theme.css")
			testcheck.ErrorIs(t, err, ErrIntegrity, "lease followed a replaced directory")
			_, err = lease.Directory()
			testcheck.ErrorIs(t, err, ErrIntegrity, "directory projection followed replacement")
			_, err = store.Digests(t.Context())
			testcheck.ErrorIs(t, err, ErrIntegrity, "listing followed replacement")
			testcheck.ErrorIs(t, store.Remove(t.Context(), release.Digest), ErrIntegrity, "collector followed replacement")
			if replacement == "directory" {
				value, err := os.ReadFile(filepath.Join(directory, "unrelated"))
				if err != nil || string(value) != "untouched" {
					t.Fatal("replacement directory was mutated")
				}
			}
			testcheck.NoError(t, lease.Close())
			closeStore(t, store)
			testcheck.NoError(t, removeSealed(moved))
		})
	}
}

func TestRecoveryReclaimsPrivateOperationsOnlyAfterExclusiveOwnership(t *testing.T) {
	directory := t.TempDir()
	store, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	for _, name := range []string{".stage-interrupted", ".retiring-interrupted"} {
		child := filepath.Join(directory, name)
		testcheck.NoError(t, os.MkdirAll(child, 0700))
		testcheck.NoError(t, os.WriteFile(filepath.Join(child, "retained"), []byte("private incomplete operation"), 0400))
		testcheck.NoError(t, os.Chmod(child, 0500))
	}
	_, err = Open(ownerConfig(directory))
	testcheck.ErrorIs(t, err, framehost.ErrInUse, "second owner performed recovery")
	if _, err := os.Stat(filepath.Join(directory, ".stage-interrupted")); err != nil {
		t.Fatal("unowned recovery removed live staging")
	}
	closeStore(t, store)
	public := framevalue.Hash([]byte("public release")).String()
	testcheck.NoError(t, os.Mkdir(filepath.Join(directory, public), 0700))
	resumed, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	for _, name := range []string{".stage-interrupted", ".retiring-interrupted"} {
		_, err := os.Lstat(filepath.Join(directory, name))
		testcheck.ErrorIs(t, err, os.ErrNotExist, "abandoned private operation survived recovery")
	}
	if _, err := os.Stat(filepath.Join(directory, public)); err != nil {
		t.Fatal("recovery touched public release namespace")
	}
	closeStore(t, resumed)
	outside := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(outside, "marker"), []byte("outside"), 0600))
	testcheck.NoError(t, os.Symlink(outside, filepath.Join(directory, ".stage-malicious")))
	_, err = Open(ownerConfig(directory))
	testcheck.ErrorIs(t, err, ErrIntegrity, "recovery followed a staging symlink")
	if value, err := os.ReadFile(filepath.Join(outside, "marker")); err != nil || string(value) != "outside" {
		t.Fatal("recovery modified an outside directory")
	}
	testcheck.NoError(t, os.Remove(filepath.Join(directory, ".stage-malicious")))
	final, err := Open(ownerConfig(directory))
	if err != nil {
		t.Fatalf("failed recovery retained the directory lock: %v", err)
	}
	closeStore(t, final)
}

func TestStoreCopiesShareTheOriginalDirectoryClose(t *testing.T) {
	store, err := Open(ownerConfig(t.TempDir()))
	testcheck.NoError(t, err)
	copied := store
	t.Cleanup(func() { testcheck.Check(t, copied.Close(context.Background())) })
	testcheck.NoError(t, copied.Close(t.Context()))
	_, err = store.Path(framevalue.Hash([]byte("release")))
	testcheck.ErrorIs(t, err, frame.ErrClosed, "copy left another directory authority open")
	_, err = store.Digests(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrClosed, "copy bypassed the original directory close")
}

func TestResourceDriverRejectsAnUnissuedStore(t *testing.T) {
	if driver, err := NewResourceDriver(Store{}); !errors.Is(err, frame.ErrInvalid) || driver.store != nil {
		t.Fatalf("unissued store became a resource driver: %v", err)
	}
}

func TestStoreHandleReplacementRetainsIssuedLeasesAndDrivers(t *testing.T) {
	for _, replacement := range []struct {
		name string
		open func(*testing.T) Store
	}{
		{"zero", func(*testing.T) Store { return Store{} }},
		{"another directory", func(t *testing.T) Store { return storeFixture(t, nil) }},
	} {
		t.Run(replacement.name, func(t *testing.T) {
			_, _, archive, _ := packageFixture(t)
			store := storeFixture(t, nil)
			original := store
			lease := importArchive(t, store, archive)
			t.Cleanup(func() { _ = lease.Close() })
			driver, err := NewResourceDriver(store)
			testcheck.NoError(t, err)
			store = replacement.open(t)
			content, err := lease.Read(t.Context(), "theme.css")
			if err != nil || string(content) != "body { color: blue; }\n" {
				t.Fatalf("handle replacement redirected the original lease: %q, %v", content, err)
			}
			host, err := framehost.New(t.Context(), framehost.Config{Authority: original.admission})
			testcheck.NoError(t, err)
			t.Cleanup(func() {
				if _, err := host.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			testcheck.NoError(t, host.RegisterDriver(driver))
			record, err := lease.Install(t.Context(), host, Installation{ID: "original", Enabled: true})
			testcheck.NoError(t, err)
			plan, err := host.PlanUnit(t.Context(), "", framehost.UnitRef{InstallationID: record.ID, Release: record.Release, UnitID: "theme"}, nil)
			testcheck.NoError(t, err)
			if _, err := host.ActivatePlan(t.Context(), "", plan); err != nil {
				t.Fatalf("handle replacement redirected the original resource driver: %v", err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatalf("replacement retained another directory's claims: %v", err)
			}
		})
	}
}

func TestUnissuedStoreCannotStartAnOperation(t *testing.T) {
	var store Store
	_, err := store.Path(framevalue.Hash([]byte("release")))
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued handle admitted a directory operation")
	if err := store.Close(t.Context()); err != nil {
		t.Fatalf("empty handle retained a directory: %v", err)
	}
}

func TestOpenDefaultsEachUnsetLimitIndependently(t *testing.T) {
	config := ownerConfig(t.TempDir())
	config.Limits = Limits{MaxEntries: 1}
	store, err := Open(config)
	if err != nil {
		t.Fatalf("narrowing one limit refused the others' defaults: %v", err)
	}
	t.Cleanup(func() { testcheck.Check(t, store.Close(context.Background())) })
	want := DefaultLimits()
	want.MaxEntries = 1
	if store.limits != want {
		t.Fatalf("resolved limits %+v, want %+v", store.limits, want)
	}
	config = ownerConfig(t.TempDir())
	config.Limits = Limits{MaxArchiveBytes: -1}
	_, err = Open(config)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "negative limit admitted")
}

func TestDistributionCancellationPreservesCategoryAndCause(t *testing.T) {
	source, manifest, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	cause := errors.New("request owner stopped")
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(category.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			if category == context.DeadlineExceeded {
				deadline, stop := context.WithDeadlineCause(t.Context(), time.Time{}, cause)
				defer stop()
				ctx = deadline
			} else {
				cancel(cause)
			}
			defer cancel(nil)
			for _, operation := range []struct {
				name string
				run  func() error
			}{
				{"bounded read", func() error { _, err := readBounded(ctx, strings.NewReader("kept"), 4); return err }},
				{"manifest-only capture", func() error {
					_, err := Capture(ctx, source, Manifest{Package: "metadata", Version: "1"}, Limits{})
					return err
				}},
				{"build", func() error { _, err := Build(ctx, source, manifest, io.Discard); return err }},
				{"directory import", func() error { _, err := store.ImportDirectory(ctx, source, nil); return err }},
				{"cache inspection", func() error { _, err := store.Inspect(ctx, release.Digest); return err }},
				{"archive emission", func() error {
					contents := Package{files: map[string]archiveFile{"entry": {mode: privateFileMode}}, limits: DefaultLimits()}
					return contents.writeArchive(ctx, io.Discard)
				}},
			} {
				t.Run(operation.name, func(t *testing.T) {
					if err := operation.run(); !errors.Is(err, category) || !errors.Is(err, cause) {
						t.Fatalf("cancellation lost %v or its cause: %v", category, err)
					}
				})
			}
		})
	}
}

type canceledRead struct {
	cancel context.CancelCauseFunc
	cause  error
	result error
}

func (r canceledRead) Read(buffer []byte) (int, error) {
	r.cancel(r.cause)
	return copy(buffer, "complete"), r.result
}

type canceledWrite struct {
	cancel context.CancelCauseFunc
	cause  error
	result error
	bytes.Buffer
}

func (w *canceledWrite) Write(data []byte) (int, error) {
	w.cancel(w.cause)
	if w.result != nil {
		return 0, w.result
	}
	return w.Buffer.Write(data)
}

func TestDistributionIOErrorsKeepCancellationWithoutReplacingCompletedResults(t *testing.T) {
	cause := errors.New("request owner stopped")
	failure := errors.New("original io failure")
	t.Run("read failure", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		_, err := readBounded(ctx, canceledRead{cancel: cancel, cause: cause, result: failure}, 16)
		if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("read error lost its original evidence: %v", err)
		}
	})
	t.Run("completed read", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		data, err := readBounded(ctx, canceledRead{cancel: cancel, cause: cause, result: io.EOF}, 16)
		if err != nil || string(data) != "complete" {
			t.Fatalf("complete read was replaced by cancellation: %q, %v", data, err)
		}
	})
	for _, result := range []error{nil, failure} {
		name := "completed archive"
		if result != nil {
			name = "archive failure"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			output := &canceledWrite{cancel: cancel, cause: cause, result: result}
			contents := Package{files: map[string]archiveFile{"entry": {data: []byte("complete"), mode: privateFileMode}}, limits: DefaultLimits()}
			err := contents.writeArchive(ctx, output)
			if result == nil {
				if err != nil || output.Len() == 0 {
					t.Fatalf("completed archive was replaced by cancellation: %v", err)
				}
				return
			}
			if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
				t.Fatalf("archive error lost its original evidence: %v", err)
			}
		})
	}
}

func TestCachedTrustPanicLeavesContentUnclaimed(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, privateFileMode))
	refusal := errors.New("cached trust panicked")
	checks := 0
	store.trust = func(context.Context, Source, Release) error {
		checks++
		panic(refusal)
	}
	func() {
		defer func() {
			if cause := recover(); cause != refusal {
				t.Errorf("original trust panic = %v", cause)
			}
		}()
		_, _ = store.ImportArchive(t.Context(), file, new(framevalue.Hash(archive)), nil)
	}()
	if checks != 1 {
		t.Fatalf("publisher checks: got %d, want 1", checks)
	}
	if err := store.Remove(t.Context(), release.Digest); err != nil {
		t.Fatalf("trust panic leaked its private lease: %v", err)
	}
}
