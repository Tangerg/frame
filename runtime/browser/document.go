package browser

import (
	"context"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// DocumentDestroyed settles everything that the document of a Realm ran, also
// under an earlier Host. Only the application can know that a document is gone:
// a closed connection or a missing heartbeat does not prove it.
func (b *Bridge) DocumentDestroyed(ctx context.Context, realm framehost.RealmID) error {
	entries := b.fenceSession(b.sessionForRealm(realm))
	if err := b.store.MarkRealmDestroyed(ctx, realm); err != nil {
		return err
	}
	failures := []error{b.settleDestroyedDocuments(ctx)}
	for _, entry := range entries {
		failures = append(failures, b.exitExecution(ctx, entry, destroyedProof(entry.attempt)))
	}
	return errors.Join(failures...)
}

// settleDestroyedDocuments settles what destroyed documents still owe to earlier
// Hosts.
func (b *Bridge) settleDestroyedDocuments(ctx context.Context) error {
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
