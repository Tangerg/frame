package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const abandonTimeout = 10 * time.Second

// target is what one mode of framedev develops: the units of a page, or a
// process.
type target interface {
	observeReload() (observedReload, error)
	attach(framehost.Host) error
	query(context.Context, framehost.Host) (*framevalue.JSON, error)
	realms() []*realmProcess
	// retire ends what must end before the Host closes, and release what the Host
	// needs until it has closed. Without released, the caller can try again.
	retire(context.Context) (released bool, err error)
	release(context.Context) (released bool, err error)
}

type development struct {
	host      framehost.Host
	store     sqlite.Store
	target    target
	toolchain buildToolchain
	owner     context.Context
	cancel    context.CancelFunc
	emit      func(event)

	mu        sync.Mutex
	operation *reloadOperation
	closing   bool
}

func openDevelopment(target target, state string, diagnostics io.Writer, toolchain buildToolchain) (*development, observedReload, error) {
	observed, err := target.observeReload()
	if err != nil {
		return nil, observedReload{}, err
	}
	store, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(state, "development.db"), Admission: framehost.NewAdmission()})
	if err != nil {
		return nil, observedReload{}, err
	}
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store, Log: slog.New(slog.NewTextHandler(diagnostics, nil))})
	if err != nil {
		return nil, observedReload{}, errors.Join(err, store.Close())
	}
	if err := target.attach(host); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), abandonTimeout)
		defer cancel()
		_, closeErr := host.Close(ctx)
		return nil, observedReload{}, errors.Join(err, closeErr, store.Close())
	}
	owner, cancel := context.WithCancel(context.Background())
	return &development{host: host, store: store, target: target, toolchain: toolchain, owner: owner, cancel: cancel, emit: eventEmitter()}, observed, nil
}

var errNothingRuns = errors.New("no version of the plugin runs yet")

func (d *development) query(ctx context.Context) (*framevalue.JSON, error) {
	d.mu.Lock()
	busy := d.closing || d.operation != nil && !d.operation.complete()
	d.mu.Unlock()
	if busy {
		return nil, errors.New("an update or the shutdown is still running; query again after it")
	}
	return d.target.query(ctx, d.host)
}

func (d *development) close(ctx context.Context) (bool, error) {
	d.mu.Lock()
	d.closing = true
	d.cancel()
	op := d.operation
	d.mu.Unlock()
	if op != nil {
		if err := op.waitReported(ctx); err != nil {
			return false, err
		}
	}
	retired, retireErr := d.target.retire(ctx)
	if !retired {
		return false, retireErr
	}
	outcome, err := d.host.Close(ctx)
	err = errors.Join(retireErr, err)
	if !outcome.Released {
		return false, err
	}
	released, releaseErr := d.target.release(ctx)
	err = errors.Join(err, releaseErr)
	if !released {
		return false, err
	}
	if storeErr := d.store.Close(); storeErr != nil {
		return false, errors.Join(err, storeErr)
	}
	return true, err
}
