package distribution

import (
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
)

// Limits bounds the size of a release. A zero field selects its default.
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
	if l.MaxEntries, err = frame.ResolveLimit("MaxEntries", l.MaxEntries, defaults.MaxEntries); err != nil {
		return Limits{}, err
	}
	for _, limit := range []struct {
		name     string
		value    *int64
		fallback int64
	}{
		{"MaxExpandedBytes", &l.MaxExpandedBytes, defaults.MaxExpandedBytes},
		{"MaxArchiveBytes", &l.MaxArchiveBytes, defaults.MaxArchiveBytes},
		{"MaxManifestBytes", &l.MaxManifestBytes, defaults.MaxManifestBytes},
	} {
		if *limit.value, err = frame.ResolveLimit(limit.name, *limit.value, limit.fallback); err != nil {
			return Limits{}, err
		}
	}
	if l.MaxCompressionRatio, err = frame.ResolveLimit("MaxCompressionRatio", l.MaxCompressionRatio, defaults.MaxCompressionRatio); err != nil {
		return Limits{}, err
	}
	return l, nil
}

func (l Limits) admitsCompressionRatio(expanded, compressed uint64) bool {
	if compressed == 0 {
		return expanded == 0
	}
	whole, remainder := expanded/compressed, expanded%compressed
	return whole < l.MaxCompressionRatio || whole == l.MaxCompressionRatio && remainder == 0
}

func archiveTooLarge(limit int64) error {
	return fmt.Errorf("%w: the archive has more than %d bytes", frame.ErrCapacity, limit)
}

// budget counts the bytes that the files of one release take of its limits.
type budget struct {
	limits Limits
	bytes  int64
}

func (b *budget) admit(name string, size uint64) error {
	if isReleaseMetadata(name) && size > uint64(b.limits.MaxManifestBytes) {
		return fmt.Errorf("%w: %s has more than %d bytes", frame.ErrCapacity, name, b.limits.MaxManifestBytes)
	}
	if size > uint64(b.limits.MaxExpandedBytes-b.bytes) {
		return fmt.Errorf("%w: the files of the release have more than %d bytes", frame.ErrCapacity, b.limits.MaxExpandedBytes)
	}
	b.bytes += int64(size)
	return nil
}
