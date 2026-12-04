package distribution

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
					if err != nil {
						b.Fatal(err)
					}
					if err := lease.Close(); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					if err := store.Remove(ctx, release); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
			})
			b.Run("verified-acquire", func(b *testing.B) {
				ctx := b.Context()
				store := storeFixture(b, nil)
				original, err := store.ImportArchive(ctx, path, new(archive), nil)
				if err != nil {
					b.Fatal(err)
				}
				defer original.Close()
				b.SetBytes(int64(shape.files * shape.bytesPerFile))
				b.ReportAllocs()
				for b.Loop() {
					lease, err := store.Acquire(ctx, release)
					if err != nil {
						b.Fatal(err)
					}
					if err := lease.Close(); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func archiveFixture(b *testing.B, fileCount, bytesPerFile int) (string, value.Digest, value.Digest) {
	b.Helper()
	directory := b.TempDir()
	manifest := Manifest{Package: "benchmark.assets", Version: "1", Units: []Unit{{ID: "assets", Profile: framehost.StaticResource}}}
	data := make([]byte, bytesPerFile)
	random := rand.NewChaCha8([32]byte{1})
	for index := range fileCount {
		name := fmt.Sprintf("asset-%d.bin", index)
		if _, err := random.Read(data); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
			b.Fatal(err)
		}
		manifest.Artifacts = append(manifest.Artifacts, Artifact{Path: name})
		manifest.Units[0].Resources = append(manifest.Units[0].Resources, name)
	}
	var archive bytes.Buffer
	release, err := Build(b.Context(), directory, manifest, &archive)
	if err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(b.TempDir(), "assets.zip")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		b.Fatal(err)
	}
	b.Logf("archive bytes = %d", archive.Len())
	return path, value.Hash(archive.Bytes()), release.Digest
}
