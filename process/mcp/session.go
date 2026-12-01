package mcp

import (
	"context"
	"errors"
	"sync"

	"github.com/Tangerg/frame"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type sessionBinding struct {
	lifetime frame.Lifetime
	session  *sdk.ClientSession
	observer sync.WaitGroup
}

func newClient() *sdk.Client {
	return sdk.NewClient(&sdk.Implementation{Name: "frame", Version: "1"}, &sdk.ClientOptions{
		Capabilities:   &sdk.ClientCapabilities{},
		MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
	})
}

func (b *sessionBinding) connect(ctx context.Context, client *sdk.Client, transport sdk.Transport) error {
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return errors.Join(err, frame.ContextError(ctx))
	}
	b.session = session
	// A failed request can leave the session usable. Wait observes the terminal
	// outcome shared by every export on this binding.
	b.observer.Go(func() { b.lifetime.Cancel(errors.Join(frame.ErrClosed, session.Wait())) })
	return nil
}

func (b *sessionBinding) Close(context.Context) error {
	if b.session == nil {
		return nil
	}
	err := b.session.Close()
	b.observer.Wait()
	return err
}
