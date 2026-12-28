package distribution

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Lease keeps a release stored until Close. Copies share one claim, so
// closing one closes them all.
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

func (s *storeAuthority) Acquire(ctx context.Context, digest framevalue.Digest) (_ Lease, err error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Lease{}, err
	}
	defer done()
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

// use keeps the Lease open while run works with its release.
func (l Lease) use(run func(*storeAuthority, Release) error) error {
	if l.claim == nil {
		return fmt.Errorf("%w: the Lease does not come from a Store", frame.ErrInvalid)
	}
	l.claim.mu.Lock()
	defer l.claim.mu.Unlock()
	if l.claim.store == nil {
		return fmt.Errorf("%w: the Lease of release %s", frame.ErrClosed, l.claim.release.Digest)
	}
	return run(l.claim.store, l.claim.release)
}

func (l Lease) share() (shared Lease, err error) {
	err = l.use(func(store *storeAuthority, release Release) error {
		shared = store.claimRelease(release, l.claim.source)
		return nil
	})
	return shared, err
}

func (l Lease) Valid() bool { return l.claim != nil }

func (l Lease) Read(ctx context.Context, name string) (data []byte, err error) {
	err = l.use(func(store *storeAuthority, release Release) error {
		artifact, err := release.artifact(name)
		if err != nil {
			return err
		}
		return store.openArtifact(release, artifact, func(input io.Reader) error {
			content, err := readBounded(ctx, input, artifact.Size, artifact.Size)
			if err != nil {
				return err
			}
			if err := artifact.checkContent(ctx, bytes.NewReader(content)); err != nil {
				return err
			}
			data = content
			return nil
		})
	})
	return data, err
}

// Executable returns the path of a verified executable. The path is valid only
// while the Lease is open.
func (l Lease) Executable(ctx context.Context, name string) (path string, err error) {
	err = l.use(func(store *storeAuthority, release Release) error {
		artifact, err := release.artifact(name)
		if err != nil {
			return err
		}
		if !artifact.Executable {
			return fmt.Errorf("%w: the artifact %q of release %s is not executable", frame.ErrInvalid, name, release.Digest)
		}
		path = filepath.Join(store.directory, release.Digest.String(), filepath.FromSlash(name))
		return store.openArtifact(release, artifact, func(input io.Reader) error { return artifact.checkContent(ctx, input) })
	})
	if err != nil {
		return "", err
	}
	return path, nil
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

// Snapshot also works after Close. It does not keep the content stored.
func (l Lease) Snapshot() Release {
	if l.claim == nil {
		return Release{}
	}
	return l.claim.release.snapshot()
}

// Directory returns the path of the stored release. The path is valid only
// while the Lease is open.
func (l Lease) Directory() (path string, err error) {
	err = l.use(func(store *storeAuthority, release Release) error {
		var err error
		path, err = store.Path(release.Digest)
		return err
	})
	return path, err
}

func (r Release) artifact(name string) (Artifact, error) {
	artifact, found := r.Manifest.Artifact(name)
	if !found {
		return Artifact{}, fmt.Errorf("%w: release %s has no artifact %q", frame.ErrInvalid, r.Digest, name)
	}
	return artifact, nil
}

func (s *storeAuthority) openArtifact(release Release, artifact Artifact, use func(io.Reader) error) error {
	done, err := s.beginOperation(leaseOperation)
	if err != nil {
		return err
	}
	defer done()
	root, err := s.openRelease(release.Digest)
	if err != nil {
		return err
	}
	defer root.Close()
	return artifact.openStored(root, sealedTree, use)
}
