package distribution

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// Copies retain the original claim; only that claim can release content.
type Lease struct{ claim *leaseClaim }

type leaseClaim struct {
	mu      sync.Mutex
	store   *storeAuthority
	release Release
	source  *Source
}

func (s *storeAuthority) claimRelease(release Release, source *Source) Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases[release.Digest]++
	return Lease{claim: &leaseClaim{store: s, release: release, source: source}}
}

func (s *storeAuthority) Acquire(ctx context.Context, digest value.Digest) (_ Lease, err error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Lease{}, err
	}
	defer done()
	if digest.Validate() != nil {
		return Lease{}, frame.ErrInvalid
	}
	// Claim the content before reading it. The gate protects this claim and
	// collection; hashing the immutable tree does not block unrelated admission.
	var lease Lease
	if err := s.admission.Admit(ctx, func(context.Context) error {
		lease = s.claimRelease(Release{Digest: digest}, nil)
		return nil
	}); err != nil {
		return Lease{}, err
	}
	release, err := s.inspect(ctx, digest)
	if err != nil {
		return Lease{}, errors.Join(err, lease.Close())
	}
	lease.claim.release = release
	return lease, nil
}

// share extends an open claim. The content stays held throughout, so neither
// admission nor another verification of the tree is needed.
func (l Lease) share() (Lease, error) {
	claim := l.claim
	claim.mu.Lock()
	defer claim.mu.Unlock()
	if claim.store == nil {
		return Lease{}, frame.ErrClosed
	}
	return claim.store.claimRelease(claim.release, claim.source), nil
}

// Valid reports whether the handle names a content claim; the zero Lease does not.
func (l Lease) Valid() bool { return l.claim != nil }

func (l Lease) Read(ctx context.Context, name string) ([]byte, error) {
	if l.claim == nil {
		return nil, frame.ErrInvalid
	}
	claim := l.claim
	claim.mu.Lock()
	defer claim.mu.Unlock()
	if claim.store == nil {
		return nil, frame.ErrClosed
	}
	artifact, found := claim.release.Manifest.Artifact(name)
	if !found {
		return nil, frame.ErrInvalid
	}
	var data []byte
	if err := claim.store.verifyArtifact(ctx, claim.release.Digest, artifact, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// Executable returns only a verified executable in the immutable leased tree.
// The lease must remain held through creation and the execution's protection.
func (l Lease) Executable(ctx context.Context, name string) (string, error) {
	if l.claim == nil {
		return "", frame.ErrInvalid
	}
	claim := l.claim
	claim.mu.Lock()
	defer claim.mu.Unlock()
	if claim.store == nil {
		return "", frame.ErrClosed
	}
	artifact, found := claim.release.Manifest.Artifact(name)
	if !found || !artifact.Executable {
		return "", frame.ErrInvalid
	}
	if err := claim.store.verifyArtifact(ctx, claim.release.Digest, artifact, nil); err != nil {
		return "", err
	}
	return filepath.Join(claim.store.directory, claim.release.Digest.String(), filepath.FromSlash(name)), nil
}

func (l Lease) Close() error {
	if l.claim == nil {
		return nil
	}
	claim := l.claim
	claim.mu.Lock()
	defer claim.mu.Unlock()
	store := claim.store
	if store == nil {
		return nil
	}
	claim.store = nil
	store.mu.Lock()
	defer store.mu.Unlock()
	digest := claim.release.Digest
	store.leases[digest]--
	if store.leases[digest] == 0 {
		delete(store.leases, digest)
	}
	store.releaseIfDrainedLocked()
	return nil
}

// Snapshot is a detached immutable declaration projection. Retaining it does not
// retain content; the original Lease owns that claim until Close.
func (l Lease) Snapshot() Release {
	if l.claim == nil {
		return Release{}
	}
	return l.claim.release.snapshot()
}

// Directory permits a trusted profile adapter to open the exact admitted tree.
// Keep this lease until every object that may use the directory has exited.
// Directory is not a writable data root or proof that a process has exited.
func (l Lease) Directory() (string, error) {
	if l.claim == nil {
		return "", frame.ErrInvalid
	}
	claim := l.claim
	claim.mu.Lock()
	defer claim.mu.Unlock()
	if claim.store == nil {
		return "", frame.ErrClosed
	}
	return claim.store.Path(claim.release.Digest)
}

func (s *storeAuthority) verifyArtifact(ctx context.Context, release value.Digest, artifact Artifact, output *[]byte) error {
	done, err := s.beginOperation(leaseOperation)
	if err != nil {
		return err
	}
	defer done()
	root, err := s.openRelease(release)
	if err != nil {
		return err
	}
	defer root.Close()
	content, err := captureArtifact(ctx, root, artifact.Path, artifact.Size, output)
	if err != nil {
		return err
	}
	return artifact.verify(content, sealedTree)
}
