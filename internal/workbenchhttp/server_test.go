package workbenchhttp_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/workbenchhttp"
)

func TestShutdownCompletesAPollAndClosesABrowserPreconnect(t *testing.T) {
	entered := make(chan struct{})
	server := workbenchhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		w.WriteHeader(http.StatusNoContent)
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 2)
	observe := server.ConnState
	server.ConnState = func(c net.Conn, state http.ConnState) {
		observe(c, state)
		if state == http.StateNew {
			accepted <- struct{}{}
		}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				t.Errorf("poll returned %s", response.Status)
			}
			err = response.Body.Close()
		}
		reply <- err
	}()
	<-entered
	<-accepted
	preconnect, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer preconnect.Close()
	<-accepted

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-reply; err != nil {
		t.Fatal(err)
	}
	if _, err := preconnect.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("preconnected socket after shutdown: %v", err)
	}
}

func TestServeDeliversAnAdmittedPollAfterItsOwnerStops(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- workbenchhttp.Serve(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			w.WriteHeader(http.StatusNoContent)
		}))
	}()
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				err = errors.New("poll returned " + response.Status)
			}
			err = errors.Join(err, response.Body.Close())
		}
		reply <- err
	}()
	<-entered
	stop()
	if err := <-reply; err != nil {
		t.Fatalf("admitted poll lost its reply: %v", err)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve after its owner stopped: %v", err)
	}
}
