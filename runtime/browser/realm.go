package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Tangerg/frame/internal/operation"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	minResumeTokenBytes = 32
	maxResumeTokenBytes = 512
)

type realmOpening struct {
	verifier  framevalue.Digest
	candidate framehost.RealmID
	attempt   *operation.Completion[Credentials]
}

type realmSession struct {
	realm      framehost.RealmID
	sealed     bool
	revision   uint64
	changes    chan struct{}
	executions map[string]*browserExecution
	commands   commands

	projectionBytes int64
}

var errRealmSealed = fmt.Errorf("%w: realm sealed", framehost.ErrFenced)

// Credentials returns the credentials of an open Realm without its resume
// token.
func (b *Bridge) Credentials(realm framehost.RealmID) (Credentials, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions[realm] == nil {
		return Credentials{}, framehost.ErrUnavailable
	}
	return b.credentials(realm, ""), nil
}

func (b *Bridge) credentials(realm framehost.RealmID, resumeToken string) Credentials {
	return Credentials{MaxMessageBytes: b.config.MaxMessageBytes, Realm: realm, Token: b.signer.token(realm), ResumeToken: resumeToken}
}

// OpenRealm opens a Realm. The caller chooses both arguments before the first
// call and can then repeat the call: it returns the same Realm, even after the
// Host was restarted. resumeToken is a secret of 32 to 512 random bytes, of
// which the Host stores only a digest.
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
		return attempt.Wait(ctx)
	}
	attempt := operation.NewCompletion[Credentials]()
	opening.attempt = attempt
	b.mu.Unlock()
	credentials, err := b.openRealm(ctx, operationID, resumeToken, opening)
	b.mu.Lock()
	opening.attempt = nil
	if opening.candidate == "" {
		delete(b.openings, operationID)
	}
	b.mu.Unlock()
	attempt.Complete(credentials, err)
	return credentials, err
}

func (b *Bridge) openRealm(ctx context.Context, operationID, resumeToken string, opening *realmOpening) (Credentials, error) {
	previous, err := b.store.RealmOperation(ctx, operationID)
	if err == nil {
		if !sameDigest(opening.verifier, previous.ResumeVerifier) {
			b.settleRealmCandidate(opening, "")
			return Credentials{}, framehost.ErrFenced
		}
		b.settleRealmCandidate(opening, previous.ID)
		return b.credentials(previous.ID, resumeToken), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Credentials{}, err
	}
	realm, err := b.reserveRealmCandidate(opening)
	if err != nil {
		return Credentials{}, err
	}
	state, err := b.store.RegisterRealm(ctx, sqlite.RealmCredential{
		ID: realm, OperationID: operationID, ResumeVerifier: opening.verifier,
	})
	switch state {
	case framehost.Committed:
		b.settleRealmCandidate(opening, realm)
	case framehost.NotCommitted:
		b.settleRealmCandidate(opening, "")
	}
	if err != nil {
		return Credentials{}, err
	}
	return b.credentials(realm, resumeToken), nil
}

func (b *Bridge) reserveRealmCandidate(opening *realmOpening) (framehost.RealmID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if opening.candidate == "" {
		if len(b.sessions)+b.unconfirmedRealmsLocked() >= b.config.MaxRealms {
			return "", fmt.Errorf("%w: realms", frame.ErrCapacity)
		}
		opening.candidate = framehost.RealmID(rand.Text())
	}
	return opening.candidate, nil
}

func (b *Bridge) unconfirmedRealmsLocked() int {
	unconfirmed := 0
	for _, opening := range b.openings {
		if opening.candidate != "" {
			unconfirmed++
		}
	}
	return unconfirmed
}

func (b *Bridge) settleRealmCandidate(opening *realmOpening, registered framehost.RealmID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if registered != "" && registered == opening.candidate {
		b.sessions[registered] = &realmSession{realm: registered, executions: make(map[string]*browserExecution)}
	}
	opening.candidate = ""
}

func (b *Bridge) ResumeRealm(ctx context.Context, realm framehost.RealmID, resumeToken string) (Credentials, error) {
	credential, err := b.store.RealmCredential(ctx, realm)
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

func sameDigest(a, b framevalue.Digest) bool {
	return subtle.ConstantTimeCompare([]byte(a.String()), []byte(b.String())) == 1
}

func (b *Bridge) liveSession(token string) (*realmSession, error) {
	session, err := b.anySession(token)
	if err != nil {
		return nil, err
	}
	return session, b.checkLive(session)
}

func (b *Bridge) checkLive(session *realmSession) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session.sealed {
		return errRealmSealed
	}
	return nil
}

func (b *Bridge) anySession(token string) (*realmSession, error) {
	realm, ok := b.signer.authenticate(token)
	if !ok {
		return nil, framehost.ErrFenced
	}
	return b.sessionForRealm(realm), nil
}

func (b *Bridge) sessionForRealm(realm framehost.RealmID) *realmSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	if session := b.sessions[realm]; session != nil {
		return session
	}
	return &realmSession{realm: realm, sealed: true}
}

// SealRealm stops a Realm from starting anything new. What it already runs
// stays protected until its exit is proven.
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
	defer b.mu.Unlock()
	session.sealed = true
	session.advanceProjection()
	entries := slices.Collect(maps.Values(session.executions))
	for _, entry := range entries {
		session.fenceLocked(&entry.exitState)
	}
	b.reapRealmLocked(session)
	return entries
}

func (b *Bridge) reapRealmLocked(session *realmSession) {
	if session.sealed && len(session.executions) == 0 && b.sessions[session.realm] == session {
		delete(b.sessions, session.realm)
	}
}
