package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// A caller-generated resume token must carry enough entropy to be a secret and
// stay small enough to bound what an unauthenticated request can submit.
const (
	minResumeTokenBytes = 32
	maxResumeTokenBytes = 512
)

// The candidate retains its original capacity through an unknown commit. Only
// this opening can activate it, even though the credential survives a restart.
type realmOpening struct {
	verifier  framevalue.Digest
	candidate *Realm
	attempt   *realmOpenAttempt
}

type realmOpenAttempt struct {
	done        chan struct{}
	credentials Credentials
	failure     error
}

// realmSession is a resident Realm. Once sealed, it starts no new work
// and only drains the executions it already admitted.
type realmSession struct {
	realm       Realm
	application frame.Lifetime
	changes     chan struct{}
	executions  map[string]*browserExecution

	sealed          bool
	projectionBytes int64
}

// Credentials is a trusted in-process composition port. It projects the
// original authenticated session and is deliberately absent from Handler.
// The caller already owns application admission; no second Realm map is needed.
func (b *Bridge) Credentials(realm Realm) (Credentials, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions.get(realm.HostRealm())
	if session == nil || session.realm != realm {
		return Credentials{}, framehost.ErrUnavailable
	}
	return b.credentials(realm, ""), nil
}

func (b *Bridge) credentials(realm Realm, resumeToken string) Credentials {
	return Credentials{MaxMessageBytes: b.config.MaxMessageBytes, Authority: b.authority, Realm: realm, Token: b.signer.token(realm), ResumeToken: resumeToken}
}

// OpenRealm requires caller-generated credentials before dispatch. Repeating
// the exact operation after a lost response recovers its original Realm, even
// after Host reconstruction; no raw resume credential is persisted.
func (b *Bridge) OpenRealm(ctx context.Context, operationID, resumeToken string) (Credentials, error) {
	if !frame.ValidName(operationID) || len(resumeToken) < minResumeTokenBytes || len(resumeToken) > maxResumeTokenBytes {
		return Credentials{}, frame.ErrInvalid
	}
	verifier := framevalue.Hash([]byte(resumeToken))
	b.mu.Lock()
	opening := b.openings[operationID]
	if opening == nil {
		if len(b.openings) >= b.config.MaxRealms {
			b.mu.Unlock()
			return Credentials{}, fmt.Errorf("%w: realm openings", frame.ErrCapacity)
		}
		opening = &realmOpening{verifier: verifier}
		b.openings[operationID] = opening
	} else if !sameDigest(opening.verifier, verifier) {
		b.mu.Unlock()
		return Credentials{}, framehost.ErrFenced
	}
	if attempt := opening.attempt; attempt != nil {
		b.mu.Unlock()
		if _, err := frame.AwaitCompletion(ctx, attempt.done); err != nil {
			return Credentials{}, err
		}
		return attempt.credentials, attempt.failure
	}
	attempt := &realmOpenAttempt{done: make(chan struct{})}
	opening.attempt = attempt
	b.mu.Unlock()
	credentials, err := b.openRealm(ctx, operationID, resumeToken, opening)
	b.mu.Lock()
	attempt.credentials, attempt.failure = credentials, err
	opening.attempt = nil
	if opening.candidate == nil {
		delete(b.openings, operationID)
	}
	close(attempt.done)
	b.mu.Unlock()
	return credentials, err
}

func (b *Bridge) openRealm(ctx context.Context, operationID, resumeToken string, opening *realmOpening) (Credentials, error) {
	previous, err := b.store.RealmOperation(ctx, operationID)
	if err == nil {
		if !sameDigest(opening.verifier, previous.ResumeVerifier) {
			b.settleRealmCandidate(opening, nil)
			return Credentials{}, framehost.ErrFenced
		}
		realm := Realm{ID: previous.ID, Epoch: previous.Epoch}
		b.settleRealmCandidate(opening, &realm)
		return b.credentials(realm, resumeToken), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, err
	}
	realm, err := b.reserveRealmCandidate(opening)
	if err != nil {
		return Credentials{}, err
	}
	state, err := b.store.RegisterRealm(ctx, sqlite.RealmCredential{
		ID: realm.ID, Epoch: realm.Epoch, OperationID: operationID, ResumeVerifier: opening.verifier,
	})
	switch state {
	case framehost.Committed:
		b.settleRealmCandidate(opening, &realm)
	case framehost.NotCommitted:
		b.settleRealmCandidate(opening, nil)
	}
	if err != nil {
		return Credentials{}, err
	}
	return b.credentials(realm, resumeToken), nil
}

func (b *Bridge) reserveRealmCandidate(opening *realmOpening) (Realm, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if opening.candidate == nil {
		if err := b.sessions.reserve(); err != nil {
			return Realm{}, err
		}
		opening.candidate = &Realm{ID: rand.Text(), Epoch: rand.Text()}
	}
	return *opening.candidate, nil
}

func (b *Bridge) settleRealmCandidate(opening *realmOpening, registered *Realm) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if opening.candidate == nil {
		return
	}
	realm := *opening.candidate
	opening.candidate = nil
	if registered == nil || *registered != realm {
		b.sessions.cancel()
		return
	}
	b.sessions.commit(realm.HostRealm(), &realmSession{
		realm: realm, application: frame.NewLifetime(context.Background()), executions: make(map[string]*browserExecution),
	})
}

func (b *Bridge) ResumeRealm(ctx context.Context, realm Realm, resumeToken string) (Credentials, error) {
	credential, err := b.store.RealmCredential(ctx, realm.ID, realm.Epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, errors.Join(framehost.ErrFenced, err)
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("browser realm credential: %w", err)
	}
	if !sameDigest(framevalue.Hash([]byte(resumeToken)), credential.ResumeVerifier) {
		return Credentials{}, framehost.ErrFenced
	}
	return b.credentials(realm, resumeToken), nil
}

// sameDigest compares secret verifiers in constant time.
func sameDigest(a, b framevalue.Digest) bool {
	return subtle.ConstantTimeCompare([]byte(a.String()), []byte(b.String())) == 1
}

// liveSession authenticates a Realm that may still start new work.
func (b *Bridge) liveSession(token string) (*realmSession, error) {
	session, err := b.anySession(token)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if session.sealed {
		return nil, errRealmSealed
	}
	return session, nil
}

// anySession authenticates a Realm for cleanup as well as normal work. A Realm
// without a resident session, such as one sealed before a Host restart, can
// still deliver the proofs it owes.
func (b *Bridge) anySession(token string) (*realmSession, error) {
	realm, ok := b.signer.authenticate(token)
	if !ok {
		return nil, framehost.ErrFenced
	}
	return b.sessionForRealm(realm), nil
}

func (b *Bridge) sessionForRealm(realm Realm) *realmSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session := b.sessions.get(realm.HostRealm()); session != nil {
		return session
	}
	return &realmSession{realm: realm, sealed: true}
}

// SealRealm revokes new creation and public admission in this exact Realm.
// Already admitted plans remain protected until their original exit is proven.
// Other windows using the same installation retain their independent scopes.
func (b *Bridge) SealRealm(ctx context.Context, token string) error {
	session, err := b.anySession(token)
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range b.fenceSession(session) {
		failures = append(failures, b.retireExecution(ctx, entry))
	}
	return errors.Join(failures...)
}

func (b *Bridge) fenceSession(session *realmSession) []*browserExecution {
	b.mu.Lock()
	b.sealSessionLocked(session)
	var entries []*browserExecution
	for _, entry := range session.executions {
		b.fenceLocked(entry)
		entries = append(entries, entry)
	}
	b.reapRealmLocked(session)
	b.mu.Unlock()
	if session.application.Valid() {
		session.application.BeginClose(framehost.ErrFenced)
	}
	return entries
}

func (b *Bridge) retireExecution(ctx context.Context, entry *browserExecution) error {
	if err := b.config.Host.RetireInstance(ctx, entry.attempt.ID); err != nil && !errors.Is(err, framehost.ErrUnavailable) {
		return err
	}
	_, err := b.closeExecution(ctx, entry)
	return err
}

func (b *Bridge) sealed(session *realmSession) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return session.sealed
}

func (s *realmSession) wakePollers() {
	if s.changes != nil {
		close(s.changes)
		s.changes = nil
	}
}

func (b *Bridge) sealSessionLocked(session *realmSession) {
	session.sealed = true
	session.wakePollers()
	for id, snapshot := range b.snapshots {
		if snapshot.realm == session.realm {
			delete(b.snapshots, id)
		}
	}
}

// Projection capacity pins the Realm from the original reservation through
// the execution's release, including work that has yet to register its plan.
func (b *Bridge) reapRealmLocked(session *realmSession) {
	if !session.sealed || session.projectionBytes != 0 {
		return
	}
	id := session.realm.HostRealm()
	if b.sessions.get(id) == session {
		b.sessions.remove(id)
	}
}
