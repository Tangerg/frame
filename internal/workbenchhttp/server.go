// Package workbenchhttp owns HTTP shutdown for the local browser workbenches.
package workbenchhttp

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

func New(handler http.Handler) *http.Server {
	requests, stop := context.WithCancel(context.Background())
	var preconnects sync.Map
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requests },
		ConnState: func(conn net.Conn, state http.ConnState) {
			// A browser can preconnect without sending headers. There is no
			// admitted request to drain until net/http marks it active.
			if state == http.StateNew {
				preconnects.Store(conn, context.AfterFunc(requests, func() { _ = conn.Close() }))
			} else if disarm, ok := preconnects.LoadAndDelete(conn); ok {
				disarm.(func() bool)()
			}
		},
	}
	server.RegisterOnShutdown(stop)
	return server
}

// shutdownTimeout bounds how long admitted requests may finish once the
// workbench's owner has stopped it.
const shutdownTimeout = 5 * time.Second

// Serve runs handler on listener until ctx ends, then drains admitted requests
// within shutdownTimeout. A server failure before that is returned unchanged.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := New(handler)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return server.Shutdown(shutdown)
}
