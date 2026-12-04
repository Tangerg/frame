package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

type releaseArchive struct {
	digest   value.Digest
	manifest *zip.File
	files    []*zip.File
}

func readArchive(ctx context.Context, name string, expected *value.Digest, limits Limits) (releaseArchive, error) {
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
	remaining := uint64(limits.MaxExpandedBytes)
	for _, entry := range reader.File {
		name := strings.TrimSuffix(entry.Name, "/")
		mode := entry.Mode()
		kind := fileEntry
		switch mode.Type() {
		case fs.ModeDir:
			kind = directoryEntry
		case 0:
			if mode&specialFileModes != 0 {
				return releaseArchive{}, frame.ErrInvalid
			}
		default:
			return releaseArchive{}, frame.ErrInvalid
		}
		if err := paths.admitBounded(name, kind, limits.MaxEntries); err != nil {
			return releaseArchive{}, err
		}
		if kind == directoryEntry {
			continue
		}
		size := entry.UncompressedSize64
		if size > remaining || !limits.admitsCompressionRatio(size, entry.CompressedSize64) {
			return releaseArchive{}, frame.ErrCapacity
		}
		remaining -= size
		if isReleaseMetadata(name) {
			if size > uint64(limits.MaxManifestBytes) {
				return releaseArchive{}, frame.ErrCapacity
			}
			archive.manifest = entry
		}
		archive.files = append(archive.files, entry)
	}
	if archive.manifest == nil {
		return releaseArchive{}, errors.Join(ErrIntegrity, fs.ErrNotExist)
	}
	return archive, nil
}

func withArchiveEntry(entry *zip.File, read func(io.Reader) error) (err error) {
	input, err := entry.Open()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, input.Close()) }()
	return read(input)
}

func captureArchive(ctx context.Context, fileName string, limit int64, expected *value.Digest) (_ []byte, _ value.Digest, err error) {
	var pin value.Digest
	if expected != nil {
		pin = *expected
		if pin.Validate() != nil {
			return nil, value.Digest{}, frame.ErrInvalid
		}
	}
	file, err := localfile.OpenRegular(fileName)
	if err != nil {
		return nil, value.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, value.Digest{}, err
	}
	if info.Size() > limit {
		return nil, value.Digest{}, frame.ErrCapacity
	}
	data, err := readBounded(ctx, file, limit)
	if err != nil {
		return nil, value.Digest{}, err
	}
	digest := value.Hash(data)
	if expected != nil && digest != pin {
		return nil, value.Digest{}, ErrIntegrity
	}
	return data, digest, nil
}

// The release format uses single-disk ZIP32. Inspect the physical directory
// before archive/zip allocates one object for each untrusted entry.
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
		return nil, frame.ErrInvalid
	}
	endOffset := len(data) - endSize
	if _, err := binary.Decode(data[endOffset:], binary.LittleEndian, &end); err != nil {
		return nil, errors.Join(frame.ErrInvalid, err)
	}
	if end.Signature != endSignature || end.CommentBytes != 0 || end.Disk != 0 || end.DirectoryDisk != 0 || end.Entries != end.DiskEntries || end.Entries == math.MaxUint16 || end.Offset == math.MaxUint32 || end.Size == math.MaxUint32 || uint64(end.Offset)+uint64(end.Size) != uint64(endOffset) {
		return nil, frame.ErrInvalid
	}
	if int(end.Entries) > l.MaxEntries {
		return nil, frame.ErrCapacity
	}
	if err := l.checkDirectory(data[end.Offset:endOffset], int(end.Entries)); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.Join(frame.ErrInvalid, err)
	}
	return reader, nil
}

func (l Limits) checkDirectory(directory []byte, expected int) error {
	const headerSignature = 0x02014b50
	var header struct {
		Signature                           uint32
		_                                   [24]byte // ZIP central header fields through uncompressed size.
		NameBytes, ExtraBytes, CommentBytes uint16
		_                                   [12]byte // Disk, attributes and local header offset.
	}
	count := 0
	for len(directory) != 0 {
		if count == l.MaxEntries {
			return frame.ErrCapacity
		}
		fixed, err := binary.Decode(directory, binary.LittleEndian, &header)
		if err != nil || header.Signature != headerSignature {
			return frame.ErrInvalid
		}
		width := fixed + int(header.NameBytes) + int(header.ExtraBytes) + int(header.CommentBytes)
		if width > len(directory) {
			return frame.ErrInvalid
		}
		directory = directory[width:]
		count++
	}
	if count != expected {
		return frame.ErrInvalid
	}
	return nil
}

func (l Limits) admitsCompressionRatio(expanded, compressed uint64) bool {
	if compressed == 0 {
		return expanded == 0
	}
	whole, remainder := expanded/compressed, expanded%compressed
	return whole < l.MaxCompressionRatio || whole == l.MaxCompressionRatio && remainder == 0
}
