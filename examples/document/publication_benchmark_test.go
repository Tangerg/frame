package document

import (
	jsonv1 "encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

func BenchmarkPublicationArtifact(b *testing.B) {
	for _, size := range []int{64 << 10, 2 << 20} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			html := strings.Repeat("a", size)
			want := PublicationReceipt{Digest: framevalue.Hash([]byte(html)), Bytes: int64(size)}
			id := framevalue.Hash([]byte("publication benchmark"))
			reference, err := jsonv1.Marshal(TaskResult{Publication: &want})
			testcheck.NoError(b, err)
			inline, err := jsonv1.Marshal(TaskResult{Converted: Converted{HTML: html}})
			testcheck.NoError(b, err)
			if wire.ValidateFrameLimit(len(reference)) != nil ||
				wire.ValidateFrameLimit(size) != nil && wire.ValidateFrameLimit(len(inline)) == nil {
				b.Fatal("publication did not move the oversized bytes out of the control plane")
			}
			b.Run("publish", func(b *testing.B) {
				ctx := b.Context()
				store := openBenchmarkPublisher(b)
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					receipt, err := store.Publish(ctx, id, strings.NewReader(html))
					if err != nil || receipt != want {
						b.Fatalf("publish = %+v, %v", receipt, err)
					}
					b.StopTimer()
					testcheck.NoError(b, store.root.Remove(publicationFile(id)))
					b.StartTimer()
				}
				b.ReportMetric(float64(len(inline)), "inline-json-B")
				b.ReportMetric(float64(len(reference)), "reference-json-B")
			})
			b.Run("recover-receipt", func(b *testing.B) {
				ctx := b.Context()
				store := openBenchmarkPublisher(b)
				if _, err := store.Publish(ctx, id, strings.NewReader(html)); err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					got, err := store.Receipt(ctx, id)
					if err != nil || got != want {
						b.Fatalf("original receipt = %+v, %v", got, err)
					}
				}
			})
		})
	}
}

func openBenchmarkPublisher(b *testing.B) *PublicationStore {
	b.Helper()
	store, err := OpenPublicationStore(b.TempDir())
	testcheck.NoError(b, err)
	b.Cleanup(func() {
		if err := store.Close(); err != nil {
			b.Error(err)
		}
	})
	return store
}
