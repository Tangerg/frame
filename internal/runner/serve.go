package runner

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net"
	"sync"
	"time"

	"github.com/Tangerg/frame/sdk/go"
)

const (
	defaultControlConnections = 128
	defaultControlTimeout     = 10 * time.Second
)

func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	ctx, owned, err := s.admitServe(ctx, listener)
	if err != nil {
		return err
	}
	return s.serve(ctx, owned)
}

func (s *Server) serve(ctx context.Context, listener *controlListener) (returned error) {
	var workers sync.WaitGroup
	slots := make(chan struct{}, s.config.MaxControlConnections)
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	defer func() {
		_ = listener.Close()
		workers.Wait()
		listener.served.Complete(struct{}{}, returned)
	}()
	for {
		select {
		case <-ctx.Done():
			return frame.ContextError(ctx)
		case slots <- struct{}{}:
		}
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return frame.ContextError(ctx)
			}
			return err
		}
		release := sync.OnceFunc(func() { <-slots })
		workers.Go(func() {
			defer release()
			defer connection.Close()
			stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
			defer stop()
			s.handle(ctx, connection, release)
		})
	}
}

// servedConnection is one admitted client of a Server.
type servedConnection struct {
	controlConnection
	timeout time.Duration
	// release returns the slot that this connection occupies.
	release func()
}

func (s *Server) handle(ctx context.Context, connection net.Conn, release func()) {
	client := &servedConnection{controlConnection: newControlConnection(connection), timeout: s.config.ControlTimeout, release: release}
	request, err := client.request()
	if err != nil {
		client.refuse(err)
		return
	}
	for _, method := range servedMethods {
		if method.operation() == request.Operation {
			method.serve(s, ctx, client, request.Params)
			return
		}
	}
	client.refuse(frame.ErrInvalid)
}

// request bounds only the arrival of the request. The operation that it selects
// may take longer.
func (c *servedConnection) request() (controlRequest[jsontext.Value], error) {
	var request controlRequest[jsontext.Value]
	if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return request, err
	}
	line, err := c.readLine()
	if err != nil {
		return request, err
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		return request, err
	}
	return decodeControl[controlRequest[jsontext.Value]](line)
}

func (c *servedConnection) refuse(err error) { _ = reply(c, accepted(false), err) }

func reply[R controlResult](c *servedConnection, result R, failure error) error {
	data, err := json.Marshal(controlReply[R]{Result: result, Error: classifyFailure(failure)})
	if err != nil {
		return err
	}
	if err := c.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return err
	}
	_, err = c.Write(append(data, '\n'))
	return err
}

// keep confirms the attachment that now owns this connection. It lasts as long
// as its process, so it occupies no slot and has no deadline.
func (c *servedConnection) keep() error {
	if err := reply(c, accepted(true), nil); err != nil {
		return err
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		return err
	}
	c.release()
	return nil
}
