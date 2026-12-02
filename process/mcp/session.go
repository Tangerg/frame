package mcp

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type sessionBinding struct {
	lifetime frame.Lifetime
	maximum  int
	admit    func(context.Context, *sdk.Client, *sdk.ClientSession) error
	values   []framehost.ExportValue
	session  *sdk.ClientSession
	observer sync.WaitGroup
}

func (b *sessionBinding) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	transport, err := NewTransport(channel, b.maximum)
	if err != nil {
		return nil, err
	}
	return b.open(ctx, transport)
}

func (b *sessionBinding) open(ctx context.Context, transport sdk.Transport) ([]framehost.ExportValue, error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "frame", Version: "1"}, &sdk.ClientOptions{
		Capabilities:   &sdk.ClientCapabilities{},
		MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, errors.Join(err, frame.ContextError(ctx))
	}
	b.session = session
	// A failed request can leave the session usable. Wait observes the terminal
	// outcome shared by every export on this binding.
	b.observer.Go(func() { b.lifetime.Cancel(errors.Join(frame.ErrClosed, session.Wait())) })
	if err := b.admit(ctx, client, session); err != nil {
		return nil, err
	}
	return b.values, nil
}

func (b *sessionBinding) Close(context.Context) error {
	if b.session == nil {
		return nil
	}
	err := b.session.Close()
	b.observer.Wait()
	return err
}
