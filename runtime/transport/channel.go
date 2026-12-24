package transport

import (
	"context"
	"fmt"
	"io"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Connect runs the Frame protocol for setup on the channel that open returns.
// The protocol does not authenticate the peer, so open must. Connect owns the
// channel: the Setup's Lifetime closes it and waits for local handlers, but not
// for the peer to exit.
func Connect(ctx context.Context, setup framehost.Setup, maxFrameBytes int, open func(context.Context) (io.ReadWriteCloser, error)) ([]frame.ExportValue, error) {
	if open == nil {
		return nil, fmt.Errorf("%w: Connect needs a function that opens the channel", frame.ErrInvalid)
	}
	connection, err := prepareConnection(setup, nil, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	if err := setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if _, err := setup.Own(frame.Resource{Name: "process channel", Close: func(context.Context) (frame.ReleaseState, error) {
		if err := connection.session.Peer.Shutdown(frame.ErrClosed); err != nil {
			return frame.ResourceUnconfirmed, err
		}
		return frame.ResourceReleased, nil
	}}); err != nil {
		return nil, err
	}
	channel, err := open(ctx)
	if err != nil {
		return nil, err
	}
	return connection.Connect(ctx, channel)
}
