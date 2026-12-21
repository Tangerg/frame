package browser

import (
	"context"
	"crypto/rand"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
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
		b.mu.Lock()
		admitted := entry.runtimeOwnsExit()
		b.mu.Unlock()
		if admitted {
			failures = append(failures, b.releaseDestroyedAttempt(ctx, entry.attempt))
		} else {
			failures = append(failures, b.retireExecution(ctx, entry))
		}
	}
	return errors.Join(failures...)
}

const documentDestroyed = "browser-document-destroyed"

func (b *Bridge) recoverDocuments(ctx context.Context) error {
	attempts, err := b.store.DestroyedRealmAttempts(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, record := range attempts {
		if record.Attempt.Profile == b.Profile() {
			failures = append(failures, b.releaseDestroyedAttempt(ctx, record.Attempt))
		}
	}
	return errors.Join(failures...)
}

func (b *Bridge) releaseDestroyedAttempt(ctx context.Context, attempt framehost.Attempt) error {
	evidence, err := marshalControl(attempt.Realm)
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
// Match ScopeRef against Poll.Fences in the same Realm, even after all Uses
// have exited. A fence requests cleanup and does not prove release.
type Retention struct {
	Realm framehost.RealmID
	ScopeRef
	ExecutionID string
	UseID       string
	Releases    []frame.ReleaseRef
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
				Realm:       framehost.RealmID(attempt.Realm),
				ScopeRef:    scopeRef(attempt.Scope, attempt.ScopeGeneration),
				ExecutionID: attempt.ID,
				Releases:    attempt.Binding().Dependencies(),
			})
		}
	}
	for _, use := range observed.Uses {
		retained = append(retained, Retention{
			Realm:       use.Realm,
			ScopeRef:    scopeRef(use.Scope, use.ScopeGeneration),
			ExecutionID: use.ExecutionID,
			UseID:       use.ID,
			Releases:    use.Binding.Dependencies(),
		})
	}
	return retained, nil
}
