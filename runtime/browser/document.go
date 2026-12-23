package browser

import (
	"context"
	"crypto/rand"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Document is a trusted host's exclusive destruction authority for the document
// it created. Only Credentials cross into the document. A resume credential,
// a clean network disconnect, and a missing heartbeat cannot mint this handle.
type Document struct {
	bridge *Bridge
	realm  framehost.RealmID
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
	if err := b.store.MarkRealmDestroyed(ctx, d.realm); err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		failures = append(failures, b.exitExecution(ctx, entry, destroyedProof(entry.attempt)))
	}
	return errors.Join(failures...)
}

func (b *Bridge) recoverDocuments(ctx context.Context) error {
	attempts, err := b.store.DestroyedRealmAttempts(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, record := range attempts {
		if record.Attempt.Profile == b.Profile() {
			failures = append(failures, b.store.SettleRealmExit(ctx, "", destroyedProof(record.Attempt)))
		}
	}
	return errors.Join(failures...)
}

const documentDestroyed = "browser-document-destroyed"

func destroyedProof(attempt framehost.Attempt) framehost.ExitProof {
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: attempt.Realm, Kind: documentDestroyed, Evidence: wireBytes(attempt.Realm)}
}

// Retention is an execution or Use whose exit is still owed and which therefore
// protects the content it was approved with. Its scope is the one a fence in
// Poll.Fences names when the same Realm has been asked for that exit.
type Retention struct {
	Realm framehost.RealmID
	ExitScope
	Releases []frame.ReleaseRef
}

// Retained projects only unsettled browser obligations from one durable read.
// It discloses neither session credentials nor application command outcomes.
func (b *Bridge) Retained(ctx context.Context) ([]Retention, error) {
	observed, err := b.store.UnsettledRealmProtection(ctx)
	if err != nil {
		return nil, err
	}
	var retained []Retention
	for _, attempt := range observed.Attempts {
		if attempt.Profile == b.Profile() {
			retained = append(retained, Retention{
				Realm:     framehost.RealmID(attempt.Realm),
				ExitScope: ExitScope{ExecutionID: attempt.ID},
				Releases:  attempt.Binding().Dependencies(),
			})
		}
	}
	for _, use := range observed.Uses {
		retained = append(retained, Retention{
			Realm:     use.Realm,
			ExitScope: ExitScope{ExecutionID: use.ExecutionID, UseID: use.ID},
			Releases:  use.Binding.Dependencies(),
		})
	}
	return retained, nil
}
