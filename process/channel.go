package process

import (
	"context"
	"io"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

// Connect opens one authenticated channel for the original Setup. The opener
// transfers its channel to the conversation on success. The Setup's Lifetime
// aborts the transport and joins local handlers without waiting for proof from
// the independently owned peer.
func Connect(ctx context.Context, setup framehost.Setup, maxFrameBytes int, open func(context.Context) (io.ReadWriteCloser, error)) ([]framehost.ExportValue, error) {
	if !setup.Valid() || open == nil {
		return nil, frame.ErrInvalid
	}
	if err := ValidateFrameLimit(maxFrameBytes); err != nil {
		return nil, err
	}
	if err := setup.Unit().RequirePortable(); err != nil {
		return nil, err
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
		// Lifetime drains the Setup work before cleanup reads its acquisition.
		if p.transport == nil {
			return frame.ResourceReleased, nil
		}
		p.end(frame.ErrClosed)
		<-p.joined
		if p.closeErr != nil {
			return frame.ResourceUnconfirmed, p.closeErr
		}
		return frame.ResourceReleased, nil
	}}); err != nil {
		return nil, err
	}
	channel, err := open(ctx)
	if err != nil {
		return nil, err
	}
	if value.IsNil(channel) {
		return nil, frame.ErrInvalid
	}
	exports, err := connection.Connect(ctx, channel)
	if err != nil {
		p.end(err)
		return nil, err
	}
	lifetime := setup.Lifetime()
	living := lifetime.Context()
	go func() {
		select {
		case <-p.ctx.Done():
			lifetime.BeginClose(context.Cause(p.ctx))
		case <-living.Done():
			p.end(context.Cause(living))
		}
	}()
	return exports, nil
}
