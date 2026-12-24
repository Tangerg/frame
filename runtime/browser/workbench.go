package browser

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/operation"
)

// NewWorkbenchServer creates the server for a page that hosts a Bridge. Its
// Shutdown also ends polls that still wait.
func NewWorkbenchServer(handler http.Handler) *http.Server {
	requests, stop := context.WithCancelCause(context.Background())
	var preconnects sync.Map
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return requests },
		ConnState: func(conn net.Conn, state http.ConnState) {
			// Server.Shutdown waits 5 seconds for a connection that has sent
			// no request, and browsers open such connections in advance.
			if state == http.StateNew {
				preconnects.Store(conn, context.AfterFunc(requests, func() { _ = conn.Close() }))
			} else if disarm, ok := preconnects.LoadAndDelete(conn); ok {
				disarm.(func() bool)()
			}
		},
	}
	server.RegisterOnShutdown(func() { stop(tell(context.Canceled, "the server is shutting down")) })
	return server
}

const workbenchShutdownTimeout = 5 * time.Second

// ServeWorkbench serves handler until ctx ends and then gives running
// requests a few seconds to finish.
func ServeWorkbench(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := NewWorkbenchServer(handler)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if err, waitErr := operation.Await(ctx, served); waitErr == nil {
		return err
	}
	shutdown, cancel := context.WithTimeout(context.Background(), workbenchShutdownTimeout)
	defer cancel()
	return server.Shutdown(shutdown)
}
