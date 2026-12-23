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
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// A zero limit selects its default.
type Limits struct {
	MaxEntries          int
	MaxExpandedBytes    int64
	MaxArchiveBytes     int64
	MaxManifestBytes    int64
	MaxCompressionRatio uint64
}

const (
	defaultMaxEntries          = 10000
	defaultMaxExpandedBytes    = 512 << 20
	defaultMaxArchiveBytes     = 256 << 20
	defaultMaxManifestBytes    = 4 << 20
	defaultMaxCompressionRatio = 200
)

func DefaultLimits() Limits {
	return Limits{MaxEntries: defaultMaxEntries, MaxExpandedBytes: defaultMaxExpandedBytes, MaxArchiveBytes: defaultMaxArchiveBytes, MaxManifestBytes: defaultMaxManifestBytes, MaxCompressionRatio: defaultMaxCompressionRatio}
}

func (l Limits) resolve() (Limits, error) {
	defaults := DefaultLimits()
	var err error
	if l.MaxEntries, err = frame.ResolveLimit("archive entries", l.MaxEntries, defaults.MaxEntries); err != nil {
		return Limits{}, err
	}
	for _, limit := range []struct {
		name     string
		value    *int64
		fallback int64
	}{
		{"expanded bytes", &l.MaxExpandedBytes, defaults.MaxExpandedBytes},
		{"archive bytes", &l.MaxArchiveBytes, defaults.MaxArchiveBytes},
		{"manifest bytes", &l.MaxManifestBytes, defaults.MaxManifestBytes},
	} {
		if *limit.value, err = frame.ResolveLimit(limit.name, *limit.value, limit.fallback); err != nil {
			return Limits{}, err
		}
	}
	if l.MaxCompressionRatio, err = frame.ResolveLimit("compression ratio", l.MaxCompressionRatio, defaults.MaxCompressionRatio); err != nil {
		return Limits{}, err
	}
	return l, nil
}

type Source struct {
	Location      string
	ArchiveDigest value.Digest
}

// Trust refuses a release by returning an error. It is asked at every import
// and again by Install.
type Trust func(context.Context, Source, Release) error

type Config struct {
	Directory string
	Admission framehost.Admission
	Limits    Limits
	Trust     Trust
	Retained  func(context.Context, value.Digest) (bool, error)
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
	retained   func(context.Context, value.Digest) (bool, error)
	mu         sync.Mutex
	leases     map[value.Digest]int
	operations int
	phase      storePhase
	released   *operation.Completion[struct{}]
}

// Digest is the Identity of the Manifest.
type Release struct {
	Digest   value.Digest
	Manifest Manifest
}

func Open(config Config) (Store, error) {
	if config.Directory == "" || !config.Admission.Valid() || config.Trust == nil || config.Retained == nil {
		return Store{}, errors.New("distribution: directory, admission, trust and retention reader are required")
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
	store := &storeAuthority{directory: directory, admission: config.Admission, limits: limits, trust: config.Trust, retained: config.Retained, leases: map[value.Digest]int{}, released: operation.NewCompletion[struct{}]()}
	if err := store.openOwner(); err != nil {
		return Store{}, err
	}
	return Store{store}, nil
}

// Path does not check that the release is stored. Reading or running it needs a
// Lease.
func (s *storeAuthority) Path(digest value.Digest) (string, error) {
	done, err := s.beginOperation(leaseOperation)
	if err != nil {
		return "", err
	}
	defer done()
	if digest.Validate() != nil {
		return "", frame.ErrInvalid
	}
	return filepath.Join(s.directory, digest.String()), nil
}
