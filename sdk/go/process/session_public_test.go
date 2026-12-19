package process_test

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
)

type countedChannel struct {
	net.Conn
	closes atomic.Int32
}

func (c *countedChannel) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func TestConnectOwnsOneChannelPerSetup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := h.Close(context.Background())
		testcheck.Check(t, err)
	})
	served := make(chan error, 1)
	var local, other *countedChannel
	var opens int
	open := func(context.Context) (io.ReadWriteCloser, error) {
		opens++
		left, right := net.Pipe()
		local, other = &countedChannel{Conn: left}, &countedChannel{Conn: right}
		go func() {
			served <- process.Serve(ctx, other, process.Unit{ID: "empty", Prepare: func(context.Context, process.Setup) (process.Prepared, error) { return process.Prepared{}, nil }})
		}()
		return local, nil
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("public session")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "empty", Profile: framehost.NativeGo},
		Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := process.Connect(ctx, setup, 4096, nil); !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("missing opener: %v", err)
			}
			if _, err := process.Connect(ctx, setup, 0, open); !errors.Is(err, frame.ErrInvalid) || opens != 0 {
				t.Errorf("invalid frame limit: opens=%d, error=%v", opens, err)
			}
			values, err := process.Connect(ctx, setup, 4096, open)
			if err != nil {
				return nil, err
			}
			if _, err := process.Connect(ctx, setup, 4096, open); !errors.Is(err, frame.ErrInvalid) || opens != 1 {
				t.Errorf("setup opened another channel: opens=%d, error=%v", opens, err)
			}
			if duplicate, err := (process.Stdio{}).Prepare(setup, nil, 4096); !errors.Is(err, frame.ErrInvalid) || duplicate != nil {
				t.Errorf("second preparation returned %T, %v", duplicate, err)
			}
			return values, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = h.Install(ctx, framehost.InstallationConfig{ID: "example", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: "example", Release: plugin.Revision()}, UnitID: "empty"}
	gate := h.Admission()
	scope, err := gate.OpenScope(ctx, "session-test")
	testcheck.NoError(t, err)
	running, err := h.StartUnit(ctx, scope, root)
	testcheck.NoError(t, err)
	testcheck.NoError(t, running.Stop(ctx))
	testcheck.NoError(t, <-served)
	if local.closes.Load() != 1 || other.closes.Load() != 1 {
		t.Fatalf("channel closed %d times locally and %d times by the peer", local.closes.Load(), other.closes.Load())
	}
}

func TestServeClosesRejectedChannel(t *testing.T) {
	testcheck.ErrorIs(t, process.Serve(t.Context(), (*countedChannel)(nil), process.Unit{}), frame.ErrInvalid, "nil channel")
	left, right := net.Pipe()
	defer right.Close()
	channel := &countedChannel{Conn: left}
	if err := process.Serve(t.Context(), channel, process.Unit{}); !errors.Is(err, frame.ErrInvalid) {
		t.Fatal(err)
	}
	if closes := channel.closes.Load(); closes != 1 {
		t.Fatalf("invalid unit left the channel with %d closes", closes)
	}
}

func activateSession(t *testing.T, setup framehost.SetupFunc) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		outcome, err := host.Close(context.Background())
		if !outcome.Released || err != nil {
			t.Errorf("session did not retire: %+v, %v", outcome, err)
		}
	})
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(t.Name())), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "unit", Profile: framehost.NativeGo},
		Setup:       setup,
	}}})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "example", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = host.ActivateUnit(ctx, "", framehost.UnitRef{InstallationID: "example", Release: plugin.Revision(), UnitID: "unit"})
	return err
}

func TestMissingChannelDoesNotStartAConversation(t *testing.T) {
	err := activateSession(t, func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		return process.Connect(ctx, setup, 4096, func(context.Context) (io.ReadWriteCloser, error) {
			return (*countedChannel)(nil), nil
		})
	})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "missing channel")
}

func TestFailedHandshakeCannotAttachAnotherStream(t *testing.T) {
	err := activateSession(t, func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		connection, err := (process.Stdio{}).Prepare(setup, nil, 4096)
		if err != nil {
			return nil, err
		}
		left, right := net.Pipe()
		original := &countedChannel{Conn: left}
		_ = right.Close()
		_, err = connection.Connect(ctx, original)
		if closeErr := connection.Close(ctx); closeErr != nil || original.closes.Load() != 1 {
			t.Errorf("original channel closed %d times: %v", original.closes.Load(), closeErr)
		}
		other, peer := net.Pipe()
		defer other.Close()
		defer peer.Close()
		if _, repeated := connection.Connect(ctx, other); !errors.Is(repeated, frame.ErrClosed) {
			t.Errorf("second channel accepted: %v", repeated)
		}
		return nil, err
	})
	testcheck.ErrorIs(t, err, process.ErrHandshake, "original handshake failure")
}

func TestHandshakeFailureEndsAtPreparation(t *testing.T) {
	for _, phase := range []string{"hello", "prepare"} {
		t.Run(phase, func(t *testing.T) {
			err := activateSession(t, func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				return process.Connect(ctx, setup, 4096, func(context.Context) (io.ReadWriteCloser, error) {
					local, remote := net.Pipe()
					if phase == "hello" {
						return local, remote.Close()
					}
					go func() {
						_ = process.Serve(ctx, remote, process.Unit{ID: "unit", Prepare: func(context.Context, process.Setup) (process.Prepared, error) {
							return process.Prepared{}, remote.Close()
						}})
					}()
					return local, nil
				})
			})
			if err == nil || errors.Is(err, process.ErrHandshake) != (phase == "hello") || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("disconnect during %s: %v", phase, err)
			}
		})
	}
}
