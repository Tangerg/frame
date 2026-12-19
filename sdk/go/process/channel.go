package process

import (
	"context"
	"io"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

// Connect opens one authenticated channel for the original Setup. The opener
// transfers its channel to the conversation on success. The Setup's Lifetime
// aborts the transport and joins local handlers without waiting for proof from
// the independently owned peer.
func Connect(ctx context.Context, setup framehost.Setup, maxFrameBytes int, open func(context.Context) (io.ReadWriteCloser, error)) ([]framehost.ExportValue, error) {
	if open == nil {
		return nil, frame.ErrInvalid
	}
	connection, err := prepareConnection(setup, nil, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	if err := setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	p := connection.session.peer
	if _, err := setup.Own(frame.Resource{Name: "process channel", Close: func(context.Context) (frame.ReleaseState, error) {
		if err := p.shutdown(frame.ErrClosed); err != nil {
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
	exports, err := connection.Connect(ctx, channel)
	if err != nil {
		// The Lifetime owns the original shutdown result, including any
		// unconfirmed close. Interrupt the failed negotiation before returning.
		_ = p.shutdown(err)
		return nil, err
	}
	living := setup.Lifetime().Context()
	context.AfterFunc(living, func() { p.end(context.Cause(living)) })
	return exports, nil
}
