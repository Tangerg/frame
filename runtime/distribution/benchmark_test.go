package distribution

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func BenchmarkArchiveAdmission(b *testing.B) {
	for _, shape := range []struct{ files, bytesPerFile int }{{4, 4 << 10}, {16, 64 << 10}} {
		name := fmt.Sprintf("%d-files-%d-bytes", shape.files, shape.files*shape.bytesPerFile)
		b.Run(name, func(b *testing.B) {
			path, archive, release := archiveFixture(b, shape.files, shape.bytesPerFile)
			b.Run("verify-archive", func(b *testing.B) {
				b.SetBytes(int64(shape.files * shape.bytesPerFile))
				b.ReportAllocs()
				for b.Loop() {
					if _, err := VerifyArchive(b.Context(), path, &archive, DefaultLimits()); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("publish", func(b *testing.B) {
				ctx := b.Context()
				store := storeFixture(b, nil)
				b.SetBytes(int64(shape.files * shape.bytesPerFile))
				b.ReportAllocs()
				for b.Loop() {
					lease, err := store.ImportArchive(ctx, path, new(archive), nil)
					testcheck.NoError(b, err)
					testcheck.NoError(b, lease.Close())
					b.StopTimer()
					testcheck.NoError(b, store.Remove(ctx, release))
					b.StartTimer()
				}
			})
			b.Run("verified-acquire", func(b *testing.B) {
				ctx := b.Context()
				store := storeFixture(b, nil)
				original, err := store.ImportArchive(ctx, path, new(archive), nil)
				testcheck.NoError(b, err)
				defer original.Close()
				b.SetBytes(int64(shape.files * shape.bytesPerFile))
				b.ReportAllocs()
				for b.Loop() {
					lease, err := store.Acquire(ctx, release)
					testcheck.NoError(b, err)
					testcheck.NoError(b, lease.Close())
				}
			})
		})
	}
}

func archiveFixture(b *testing.B, fileCount, bytesPerFile int) (string, framevalue.Digest, framevalue.Digest) {
	b.Helper()
	directory := b.TempDir()
	manifest := Manifest{Package: "benchmark.assets", Version: "1", Units: []Unit{{ID: "assets", Profile: frame.StaticResource}}}
	data := make([]byte, bytesPerFile)
	random := rand.NewChaCha8([32]byte{1})
	for index := range fileCount {
		name := fmt.Sprintf("asset-%d.bin", index)
		if _, err := random.Read(data); err != nil {
			b.Fatal(err)
		}
		testcheck.NoError(b, os.WriteFile(filepath.Join(directory, name), data, 0o600))
		manifest.Artifacts = append(manifest.Artifacts, Artifact{Path: name})
		manifest.Units[0].Resources = append(manifest.Units[0].Resources, name)
	}
	var archive bytes.Buffer
	release, err := Build(b.Context(), directory, manifest, &archive)
	testcheck.NoError(b, err)
	path := filepath.Join(b.TempDir(), "assets.zip")
	testcheck.NoError(b, os.WriteFile(path, archive.Bytes(), 0o600))
	b.Logf("archive bytes = %d", archive.Len())
	return path, framevalue.Hash(archive.Bytes()), release.Digest
}
