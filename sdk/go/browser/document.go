package browser

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

// Document is a trusted host's exclusive destruction authority for the document
// it created. Only Credentials cross into the document. A resume credential,
// a clean network disconnect, and a missing heartbeat cannot mint this handle.
type Document struct {
	bridge *Bridge
	realm  Realm
}

// OpenDocument allocates a fresh Realm for one execution environment whose
// destruction the caller can attest independently of its JavaScript.
func (b *Bridge) OpenDocument(ctx context.Context) (Credentials, *Document, error) {
	credentials, err := b.OpenRealm(ctx, rand.Text(), rand.Text()+rand.Text())
	if err != nil {
		return Credentials{}, nil, err
	}
	return credentials, &Document{bridge: b, realm: credentials.Realm}, nil
}

// Destroyed is called after the host has witnessed destruction of the original
// environment. It releases only that Realm's local resources. Method receipts
// remain with the owner of each business operation.
func (d *Document) Destroyed(ctx context.Context) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	b := d.bridge
	entries := b.fenceSession(b.sessionForRealm(d.realm))
	if err := b.store.MarkRealmDestroyed(ctx, d.realm.ID, d.realm.Epoch); err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		b.mu.Lock()
		admitted := entry.runtimeOwnsExit()
		b.mu.Unlock()
		if admitted {
			failures = append(failures, b.releaseDestroyedAttempt(ctx, d.realm, entry.attempt))
		} else {
			failures = append(failures, b.retireExecution(ctx, entry))
		}
	}
	return errors.Join(failures...)
}

const documentDestroyed = "browser-document-destroyed"

func (b *Bridge) recoverDocuments(ctx context.Context) error {
	observed, err := b.store.ObserveProtection(ctx)
	if err != nil {
		return err
	}
	destroyed := make(map[string]Realm)
	for _, state := range observed.Realms {
		if state.Destroyed {
			realm := Realm{ID: state.ID, Epoch: state.Epoch}
			destroyed[string(realm.HostRealm())] = realm
		}
	}
	var failures []error
	for _, record := range observed.Attempts {
		realm, ok := destroyed[record.Attempt.Realm]
		if ok && record.Attempt.Profile == b.Profile() && !record.ExitProven() {
			failures = append(failures, b.releaseDestroyedAttempt(ctx, realm, record.Attempt))
		}
	}
	return errors.Join(failures...)
}

func (b *Bridge) releaseDestroyedAttempt(ctx context.Context, realm Realm, attempt framehost.Attempt) error {
	evidence, err := marshalControl(realm)
	if err != nil {
		return err
	}
	proof := framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: attempt.Realm, Kind: documentDestroyed, Evidence: evidence}
	if err = b.releaseExecution(ctx, attempt, proof); !errors.Is(err, sqlite.ErrConflict) {
		return err
	}
	// The original Runtime can commit its exit as the document dies.
	settled, lookupErr := b.store.Attempt(ctx, attempt.ID)
	if lookupErr != nil {
		return errors.Join(err, lookupErr)
	}
	if settled.ExitProven() && settled.Attempt.Realm == attempt.Realm {
		return b.releaseExecution(ctx, settled.Attempt, *settled.Proof)
	}
	return err
}

// Retention identifies an independent execution or Use still protecting
// released content. An empty UseID denotes the execution's own obligation.
type Retention struct {
	Realm       Realm
	ExecutionID string
	UseID       string
	Releases    []framehost.ReleaseRef
}

// Retained projects only unsettled browser obligations from one durable read.
// It discloses neither session credentials nor application command outcomes.
func (b *Bridge) Retained(ctx context.Context) ([]Retention, error) {
	observed, err := b.store.ObserveProtection(ctx)
	if err != nil {
		return nil, err
	}
	realms := make(map[framehost.RealmID]Realm, len(observed.Realms))
	for _, state := range observed.Realms {
		realm := Realm{ID: state.ID, Epoch: state.Epoch}
		realms[realm.HostRealm()] = realm
	}
	var retained []Retention
	for _, record := range observed.Attempts {
		attempt := record.Attempt
		if realm, ok := realms[framehost.RealmID(attempt.Realm)]; ok && attempt.Profile == b.Profile() && !record.ExitProven() {
			retained = append(retained, Retention{Realm: realm, ExecutionID: attempt.ID, Releases: attempt.Binding().Dependencies()})
		}
	}
	for _, record := range observed.Uses {
		use := record.Approval
		if realm, ok := realms[use.Realm]; ok && !record.Released() {
			retained = append(retained, Retention{Realm: realm, ExecutionID: use.ExecutionID, UseID: use.ID, Releases: use.Binding.Dependencies()})
		}
	}
	return retained, nil
}
