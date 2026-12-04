//go:build frame_interop

package managed_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func BenchmarkNodeReverseQuery(b *testing.B) {
	for _, size := range []int{64, 64 << 10} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			ctx := b.Context()
			env := newNodeEnvironment(b, ctx)
			input, err := value.EncodeJSON(strings.Repeat("x", size))
			testcheck.NoError(b, err)
			query := queryInvocation(b, "probe", input)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			err = env.host.WithUse(ctx, env.grant, env.plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, env.export, func(ctx context.Context, service frame.Service) error {
					for b.Loop() {
						reply, err := service.Invoke(ctx, query)
						if err != nil {
							return err
						}
						if reply != input {
							return errors.New("node benchmark changed the payload")
						}
					}
					return nil
				})
			})
			testcheck.NoError(b, err)
		})
	}
}

func BenchmarkNodeSlowStreamCancellation(b *testing.B) {
	ctx := b.Context()
	env := newNodeEnvironment(b, ctx)
	env.original.streamJoined = make(chan struct{}, 1)
	input, err := value.EncodeJSON("cancel after first chunk")
	testcheck.NoError(b, err)
	query := queryInvocation(b, "read", input)
	var firstChunk, cancelJoin time.Duration
	const consumerHold = time.Millisecond
	err = env.host.WithUse(ctx, env.grant, env.plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, env.export, func(ctx context.Context, service frame.Service) error {
			stream := service.(frame.StreamingService)
			for b.Loop() {
				call, cancel := context.WithCancel(ctx)
				started := time.Now()
				var canceled time.Time
				chunks := 0
				_, err := stream.Stream(call, query, func(context.Context, value.JSON) error {
					chunks++
					firstChunk += time.Since(started)
					time.Sleep(consumerHold)
					canceled = time.Now()
					cancel()
					return nil
				})
				cancel()
				if chunks != 1 || !errors.Is(err, context.Canceled) {
					return errors.Join(errors.New("node benchmark lost the original canceled stream"), err)
				}
				select {
				case <-env.original.streamJoined:
					cancelJoin += time.Since(canceled)
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	})
	testcheck.NoError(b, err)
	b.ReportMetric(float64(firstChunk)/float64(b.N), "first-chunk-ns/op")
	b.ReportMetric(float64(cancelJoin)/float64(b.N), "cancel-to-join-ns/op")
}
