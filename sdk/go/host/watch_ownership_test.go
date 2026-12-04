package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestCopiedWatchReleasesItsOriginalSubscription(t *testing.T) {
	host, err := framehost.New(context.Background(), framehost.Config{Limits: framehost.Limits{MaxWatches: 1}})
	testcheck.NoError(t, err)
	_, original, err := host.Watch(context.Background())
	testcheck.NoError(t, err)
	copied := original
	copied.Close()
	_, replacement, err := host.Watch(context.Background())
	if err != nil {
		t.Fatalf("copied handle closed the stream but retained its original subscription: %v", err)
	}
	original.Close()
	copied.Close()
	if _, extra, err := host.Watch(context.Background()); !errors.Is(err, frame.ErrCapacity) || extra.Valid() {
		t.Fatalf("original handle released another subscription: %v", err)
	}
	select {
	case _, open := <-original.Changes():
		if open {
			t.Fatal("copied handle did not close its original stream")
		}
	default:
		t.Fatal("original stream remains open")
	}
	replacement.Close()
	if outcome, err := host.Close(testContext(t)); err != nil || !outcome.Released {
		t.Fatalf("closed watch handles retained the host: %+v, %v", outcome, err)
	}
}
