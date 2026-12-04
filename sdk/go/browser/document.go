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
	bridge      *Bridge
	credentials Credentials
}

// OpenDocument allocates a fresh Realm for one execution environment whose
// destruction the caller can attest independently of its JavaScript.
func (b *Bridge) OpenDocument(ctx context.Context) (Credentials, *Document, error) {
	credentials, err := b.OpenRealm(ctx, rand.Text(), rand.Text()+rand.Text())
	if err != nil {
		return Credentials{}, nil, err
	}
	return credentials, &Document{bridge: b, credentials: credentials}, nil
}

// Destroyed is called after the host has witnessed destruction of the original
// environment. It releases only that Realm's local resources. Method receipts
// remain with the owner of each business operation.
func (d *Document) Destroyed(ctx context.Context) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if d == nil || d.bridge == nil {
		return frame.ErrInvalid
	}
	b := d.bridge
	session, err := b.anySession(d.credentials.Token)
	if err != nil {
		return err
	}
	entries := b.fenceSession(session)
	realm := d.credentials.Realm
	if err := b.config.Store.MarkRealmDestroyed(ctx, realm.ID, realm.Epoch); err != nil {
		return err
	}
	if err := b.retireSealed(ctx, entries); err != nil {
		return err
	}
	return b.recoverDocuments(ctx)
}

const documentDestroyed = "browser-document-destroyed"

func (b *Bridge) recoverDocuments(ctx context.Context) error {
	observed, err := b.config.Store.ObserveProtection(ctx)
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
		if !ok || record.Attempt.Profile != b.Profile() {
			continue
		}
		b.mu.Lock()
		live := b.executions.get(record.Attempt.ID) != nil
		b.mu.Unlock()
		if record.ExitProven() && !live {
			continue
		}
		var proof framehost.ExitProof
		if record.ExitProven() {
			proof = *record.Proof
		} else {
			evidence, err := marshalControl(realm)
			if err != nil {
				return err
			}
			proof = framehost.ExitProof{AttemptID: record.Attempt.ID, Realm: record.Attempt.Realm, ExitID: record.Attempt.Realm, Kind: documentDestroyed, Evidence: evidence}
		}
		err := b.releaseExecution(ctx, record.Attempt, proof)
		if errors.Is(err, sqlite.ErrConflict) {
			// The document can die while its last control request is committing
			// the execution's own proof. Finish that exact committed exit.
			settled, lookupErr := b.config.Store.Attempt(ctx, record.Attempt.ID)
			if lookupErr != nil {
				err = errors.Join(err, lookupErr)
			} else if settled.ExitProven() && settled.Attempt.Realm == record.Attempt.Realm {
				err = b.releaseExecution(ctx, settled.Attempt, *settled.Proof)
			}
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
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
	observed, err := b.config.Store.ObserveProtection(ctx)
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
