package browser

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/operation"
)

// NewWorkbenchServer serves the page that hosts a Bridge. Shutdown ends the
// Bridge's long polls through their request contexts and closes connections a
// browser opened speculatively, so a stopped workbench drains promptly.
func NewWorkbenchServer(handler http.Handler) *http.Server {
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

// workbenchShutdownTimeout bounds how long admitted requests may finish once the
// workbench's owner has stopped it.
const workbenchShutdownTimeout = 5 * time.Second

// ServeWorkbench runs handler on listener until ctx ends, then drains admitted requests
// within workbenchShutdownTimeout. A server failure before that is returned unchanged.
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
