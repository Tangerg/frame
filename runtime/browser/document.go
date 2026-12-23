package browser

import (
	"context"
	"crypto/rand"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Document is the right to declare one browser document destroyed. It belongs
// to the application that created the document. Only Credentials may reach
// the document itself.
type Document struct {
	bridge *Bridge
	realm  framehost.RealmID
}

// OpenDocument opens a new Realm for one document. The caller must be able to
// tell when the document is gone without asking its JavaScript.
func (b *Bridge) OpenDocument(ctx context.Context) (Credentials, *Document, error) {
	credentials, err := b.OpenRealm(ctx, rand.Text(), rand.Text()+rand.Text())
	if err != nil {
		return Credentials{}, nil, err
	}
	return credentials, &Document{bridge: b, realm: credentials.Realm}, nil
}

// Destroyed settles everything that the document ran. Call it only when the
// document is gone: a closed connection or a missing heartbeat does not prove
// that.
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
	return framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, Kind: documentDestroyed, Evidence: wireBytes(attempt.Realm)}
}

// Retention is an execution or Use whose exit is still owed. Until then its
// Releases must be kept.
type Retention struct {
	Realm framehost.RealmID
	ExitScope
	Releases []frame.ReleaseRef
}

// Retained lists what browsers still owe an exit for, including what an earlier
// Host started.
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
