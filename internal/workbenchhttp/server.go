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
