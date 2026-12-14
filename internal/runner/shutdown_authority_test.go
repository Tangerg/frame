package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"weak"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestUnconfirmedShutdownRetainsOriginalDirectoryWithoutObserver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	config := Config{Directory: t.TempDir()}
	path := filepath.Join(config.Directory, journalFilename)
	backup := path + ".original"
	hold, request, restore := func() (weak.Pointer[Server], LaunchRequest, func()) {
		server, err := Open(config)
		testcheck.NoError(t, err)
		testcheck.NoError(t, server.Fence(ctx, 1))
		request := launchFixture(t, server, "forgotten-close", 1, t.TempDir())
		_, err = server.Launch(ctx, request)
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.Rename(path, backup))
		testcheck.NoError(t, os.Mkdir(path, 0700))
		restore := sync.OnceFunc(func() {
			testcheck.Check(t, os.Remove(path))
			testcheck.Check(t, os.Rename(backup, path))
		})
		t.Cleanup(restore)
		testcheck.ErrorIs(t, server.Close(), ErrUnknown, "uncommitted native Wait completed shutdown")
		return weak.Make(server), request, restore
	}()
	for range 5 {
		runtime.GC()
		runtime.Gosched()
	}
	restore()
	replacement, err := Open(config)
	if err == nil {
		_ = replacement.Close()
		t.Fatal("unconfirmed shutdown let garbage collection relinquish directory authority")
	}
	testcheck.ErrorIs(t, err, localfile.ErrLocked, "the original directory lock was not retained")
	original := hold.Value()
	if original == nil {
		t.Fatal("the original owner disappeared while exit evidence was uncommitted")
	}
	testcheck.NoError(t, original.Close())
	replacement, err = Open(config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, replacement.Close()) })
	observed, err := replacement.Inspect(ctx, request.AttemptRef)
	if err != nil || observed.State != Exited || observed.ProofID == "" {
		t.Fatalf("retry lost the original Wait: %+v %v", observed, err)
	}
}
