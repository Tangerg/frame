package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestEventRouteHandleCopiesRetainOnlyTheirOriginalAuthority(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[string](t, framehost.Limits{MaxEventRoutes: 1})
	use := f.acquire(t)
	route := f.route(t, use, use)
	original := route
	route = framehost.EventRoute{}
	if err := f.host.ValidateEventRoute(ctx, route); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("zero handle retained authority: %v", err)
	}
	if original.ID() == "" || original.Source() != f.source || original.Receiver() != f.receiver {
		t.Fatal("copy lost its original identity")
	}
	if err := f.host.ValidateEventRoute(ctx, original); err != nil {
		t.Fatalf("copy lost its original authority: %v", err)
	}
	var delivered string
	if err := framehost.DeliverEvent(ctx, f.host, original, f.event, "payload", func(_ context.Context, value string) error {
		delivered = value
		return nil
	}); err != nil || delivered != "payload" {
		t.Fatalf("copy could not deliver: %q, %v", delivered, err)
	}
	if _, err := f.host.NewEventRoute(ctx, use, use, f.source, f.receiver); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("copy created a second capacity owner: %v", err)
	}
	if result, err := use.Close(ctx); err != nil || !result.Released {
		t.Fatalf("original Use did not release: %+v, %v", result, err)
	}
	if err := f.host.ValidateEventRoute(ctx, original); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("copy outlived its original Use: %v", err)
	}
	next := f.acquire(t)
	if _, err := f.host.NewEventRoute(ctx, next, next, f.source, f.receiver); err != nil {
		t.Fatalf("overwritten handle retained Host capacity: %v", err)
	}
	if result, err := next.Close(ctx); err != nil || !result.Released {
		t.Fatalf("next Use did not release: %+v, %v", result, err)
	}
}
