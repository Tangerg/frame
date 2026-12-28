package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type releaseArchive struct {
	digest   framevalue.Digest
	manifest *zip.File
	files    []*zip.File
}

func readArchive(ctx context.Context, name string, expected *framevalue.Digest, limits Limits) (releaseArchive, error) {
	data, digest, err := captureArchive(ctx, name, limits.MaxArchiveBytes, expected)
	if err != nil {
		return releaseArchive{}, err
	}
	reader, err := limits.openArchive(data)
	if err != nil {
		return releaseArchive{}, err
	}
	archive := releaseArchive{digest: digest, files: make([]*zip.File, 0, len(reader.File))}
	paths := pathInventory{}
	budget := budget{limits: limits}
	for _, entry := range reader.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if entry.Mode().IsDir() {
			if err := paths.admitBounded(name, directoryEntry, limits.MaxEntries); err != nil {
				return releaseArchive{}, err
			}
			continue
		}
		if err := admitFile(name, entry.Mode()); err != nil {
			return releaseArchive{}, err
		}
		if err := paths.admitBounded(name, fileEntry, limits.MaxEntries); err != nil {
			return releaseArchive{}, err
		}
		size := entry.UncompressedSize64
		if err := budget.admit(name, size); err != nil {
			return releaseArchive{}, err
		}
		if !limits.admitsCompressionRatio(size, entry.CompressedSize64) {
			return releaseArchive{}, fmt.Errorf("%w: the archive makes %q more than %d times smaller", frame.ErrCapacity, name, limits.MaxCompressionRatio)
		}
		if isReleaseMetadata(name) {
			archive.manifest = entry
		}
		archive.files = append(archive.files, entry)
	}
	if archive.manifest == nil {
		return releaseArchive{}, fmt.Errorf("%w: the archive has no %s", ErrIntegrity, ManifestName)
	}
	return archive, nil
}

func captureArchive(ctx context.Context, fileName string, limit int64, expected *framevalue.Digest) (_ []byte, _ framevalue.Digest, err error) {
	file, info, err := localfile.OpenRegular(fileName)
	if err != nil {
		return nil, framevalue.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if info.Size() > limit {
		return nil, framevalue.Digest{}, archiveTooLarge(limit)
	}
	data, err := readBounded(ctx, file, info.Size(), limit)
	if err != nil {
		return nil, framevalue.Digest{}, err
	}
	digest := framevalue.Hash(data)
	if expected != nil && digest != *expected {
		return nil, framevalue.Digest{}, fmt.Errorf("%w: the archive has the digest %s, not %s", ErrIntegrity, digest, *expected)
	}
	return data, digest, nil
}

var (
	errNotArchive       = fmt.Errorf("%w: the file is not a ZIP archive, or it has a comment, several parts or the ZIP64 format", frame.ErrInvalid)
	errDamagedDirectory = fmt.Errorf("%w: the list of files in the archive is damaged", frame.ErrInvalid)
)

func (l Limits) openArchive(data []byte) (*zip.Reader, error) {
	const endSignature = 0x06054b50
	var end struct {
		Signature                                 uint32
		Disk, DirectoryDisk, DiskEntries, Entries uint16
		Size, Offset                              uint32
		CommentBytes                              uint16
	}
	endSize := binary.Size(end)
	if len(data) < endSize {
		return nil, errNotArchive
	}
	endOffset := len(data) - endSize
	_, err := binary.Decode(data[endOffset:], binary.LittleEndian, &end)
	if err != nil || end.Signature != endSignature || end.CommentBytes != 0 || end.Disk != 0 || end.DirectoryDisk != 0 || end.Entries != end.DiskEntries || end.Entries == math.MaxUint16 || end.Offset == math.MaxUint32 || end.Size == math.MaxUint32 || uint64(end.Offset)+uint64(end.Size) != uint64(endOffset) {
		return nil, errNotArchive
	}
	// zip.NewReader allocates an object for every entry, so the entries are
	// counted first.
	if int(end.Entries) > l.MaxEntries {
		return nil, tooManyEntries(l.MaxEntries)
	}
	if err := checkDirectory(data[end.Offset:endOffset], int(end.Entries)); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return reader, nil
}

func checkDirectory(directory []byte, entries int) error {
	const headerSignature = 0x02014b50
	var header struct {
		Signature                                uint32
		MadeBy, Needs, Flags, Method, Time, Date uint16
		CRC32, CompressedSize, ExpandedSize      uint32
		NameBytes, ExtraBytes, CommentBytes      uint16
		Disk, InternalAttributes                 uint16
		ExternalAttributes, LocalHeaderOffset    uint32
	}
	for range entries {
		fixed, err := binary.Decode(directory, binary.LittleEndian, &header)
		if err != nil || header.Signature != headerSignature {
			return errDamagedDirectory
		}
		width := fixed + int(header.NameBytes) + int(header.ExtraBytes) + int(header.CommentBytes)
		if width > len(directory) {
			return errDamagedDirectory
		}
		directory = directory[width:]
	}
	if len(directory) != 0 {
		return errDamagedDirectory
	}
	return nil
}
