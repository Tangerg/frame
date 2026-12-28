package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	framehost "github.com/Tangerg/frame/runtime/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type Source struct {
	Location      string
	ArchiveDigest framevalue.Digest
}

// Trust refuses a release by returning an error. It is asked at every import
// and again by Install.
type Trust func(context.Context, Source, Release) error

type Config struct {
	Directory string
	Admission framehost.Admission
	Limits    Limits
	Trust     Trust
	Retained  func(context.Context, framevalue.Digest) (bool, error)
}

// Store is a handle. Its copies share one directory and one Close.
type Store struct{ *storeAuthority }

func (s Store) Valid() bool { return s.storeAuthority != nil }

type storeAuthority struct {
	directory  string
	root       *os.Root
	identity   fs.FileInfo
	lock       *os.File
	admission  framehost.Admission
	limits     Limits
	trust      Trust
	retained   func(context.Context, framevalue.Digest) (bool, error)
	mu         sync.Mutex
	leases     map[framevalue.Digest]int
	operations int
	phase      storePhase
	released   *operation.Completion[struct{}]
}

type Release struct {
	// Digest is the Identity of the Manifest.
	Digest   framevalue.Digest
	Manifest Manifest
}

func Open(config Config) (Store, error) {
	if config.Directory == "" || !config.Admission.Valid() || config.Trust == nil || config.Retained == nil {
		return Store{}, errors.New("distribution: Config needs a Directory, an Admission, a Trust and a Retained")
	}
	limits, err := config.Limits.resolve()
	if err != nil {
		return Store{}, err
	}
	directory, err := filepath.Abs(config.Directory)
	if err != nil {
		return Store{}, err
	}
	if err := os.MkdirAll(directory, privateDirectoryMode); err != nil {
		return Store{}, err
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return Store{}, err
	}
	store := &storeAuthority{directory: directory, admission: config.Admission, limits: limits, trust: config.Trust, retained: config.Retained, leases: map[framevalue.Digest]int{}, released: operation.NewCompletion[struct{}]()}
	if err := store.openOwner(); err != nil {
		return Store{}, err
	}
	return Store{store}, nil
}

// Path does not check that the release is stored. Reading or running it needs a
// Lease.
func (s *storeAuthority) Path(digest framevalue.Digest) (string, error) {
	done, err := s.beginOperation(leaseOperation)
	if err != nil {
		return "", err
	}
	defer done()
	name, err := releaseName(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.directory, name), nil
}
