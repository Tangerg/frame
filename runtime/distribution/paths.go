package distribution

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Tangerg/frame/sdk/go"
)

const maxArtifactPathBytes = 1024
const maxArtifactPathSegmentBytes = 240

var (
	windowsDeviceNames            = []string{"con", "prn", "aux", "nul"}
	windowsNumberedDevicePrefixes = []string{"com", "lpt"}
)

const windowsReservedCharacters = `:*?"<>|\`

// checkPath refuses a path that some platform cannot store as it is.
func checkPath(name string) error {
	if len(name) > maxArtifactPathBytes {
		return fmt.Errorf("%w: the path %.64q has more than %d bytes", frame.ErrInvalid, name, maxArtifactPathBytes)
	}
	if !fs.ValidPath(name) || name == "." {
		return fmt.Errorf("%w: the path %q must be relative and must not have an empty, . or .. part", frame.ErrInvalid, name)
	}
	if index := strings.IndexFunc(name, unportableRune); index >= 0 {
		character, _ := utf8.DecodeRuneInString(name[index:])
		return fmt.Errorf("%w: the character %q in the path %q does not work on every platform", frame.ErrInvalid, character, name)
	}
	for segment := range strings.SplitSeq(name, "/") {
		if len(segment) > maxArtifactPathSegmentBytes {
			return fmt.Errorf("%w: the name %.64q in a path has more than %d bytes", frame.ErrInvalid, segment, maxArtifactPathSegmentBytes)
		}
		if reservedOnWindows(segment) {
			return fmt.Errorf("%w: Windows cannot store the name %q of the path %q", frame.ErrInvalid, segment, name)
		}
	}
	return nil
}

func unportableRune(r rune) bool {
	return r < '!' || r > '~' || strings.ContainsRune(windowsReservedCharacters, r)
}

func reservedOnWindows(segment string) bool {
	base, _, _ := strings.Cut(segment, ".")
	stem := strings.ToLower(base)
	return strings.HasSuffix(segment, ".") || slices.Contains(windowsDeviceNames, stem) || numberedDevice(stem)
}

func numberedDevice(stem string) bool {
	if len(stem) != 4 || stem[3] < '1' || stem[3] > '9' {
		return false
	}
	return slices.Contains(windowsNumberedDevicePrefixes, stem[:3])
}

func isReleaseMetadata(name string) bool { return name == ManifestName }

type entryKind uint8

const (
	fileEntry entryKind = iota
	directoryEntry
	ancestorEntry
)

type pathEntry struct {
	name string
	kind entryKind
}

type pathInventory map[string]pathEntry

func reservedMetadataPaths() pathInventory {
	return pathInventory{ManifestName: {name: ManifestName, kind: fileEntry}}
}

func tooManyEntries(limit int) error {
	return fmt.Errorf("%w: the release has more than %d files and directories", frame.ErrCapacity, limit)
}

func (paths pathInventory) admitBounded(name string, kind entryKind, limit int) error {
	if err := paths.admit(name, kind); err != nil {
		return err
	}
	if len(paths) > limit {
		return tooManyEntries(limit)
	}
	return nil
}

func (paths pathInventory) admit(name string, kind entryKind) error {
	if err := checkPath(name); err != nil {
		return err
	}
	key := strings.ToLower(name)
	if prior, exists := paths[key]; exists {
		switch {
		case prior.name != name:
			return sameOnSomePlatforms(prior.name, name)
		case prior.kind != ancestorEntry:
			return fmt.Errorf("%w: the path %q appears twice", frame.ErrInvalid, name)
		case kind != directoryEntry:
			return fmt.Errorf("%w: %q is a file, but another path is below it", frame.ErrInvalid, name)
		}
	}
	for ancestor := path.Dir(name); ancestor != "."; ancestor = path.Dir(ancestor) {
		key := strings.ToLower(ancestor)
		prior, exists := paths[key]
		if !exists {
			paths[key] = pathEntry{name: ancestor, kind: ancestorEntry}
			continue
		}
		if prior.name != ancestor {
			return sameOnSomePlatforms(prior.name, ancestor)
		}
		if prior.kind == fileEntry {
			return fmt.Errorf("%w: %q is below %q, which is a file", frame.ErrInvalid, name, ancestor)
		}
	}
	paths[key] = pathEntry{name: name, kind: kind}
	return nil
}

func sameOnSomePlatforms(first, second string) error {
	return fmt.Errorf("%w: the paths %q and %q differ only in upper and lower case", frame.ErrInvalid, first, second)
}
