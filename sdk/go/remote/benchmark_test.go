package remote_test

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
)

func BenchmarkRemoteReverseQuery(b *testing.B) {
	for _, size := range []int{64, 64 << 10} {
		b.Run("serial-"+strconv.Itoa(size), func(b *testing.B) {
			benchmarkReverseQuery(b, size, func(call func() error) {
				for b.Loop() {
					if err := call(); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
	b.Run("parallel-64", func(b *testing.B) {
		benchmarkReverseQuery(b, 64, func(call func() error) {
			b.ResetTimer()
			b.RunParallel(func(iterations *testing.PB) {
				for iterations.Next() {
					if err := call(); err != nil {
						b.Error(err)
						return
					}
				}
			})
			b.StopTimer()
		})
	})
}

func benchmarkReverseQuery(b *testing.B, size int, run func(func() error)) {
	b.Helper()
	certs, contracts := makeCertificates(b), makeContracts(b)
	server := certs.serverAdapter(b)
	unit := contracts.unit(func(_ context.Context, setup process.Setup) (process.Prepared, error) {
		return process.Prepared{Exports: map[string]frame.Service{"remote": setup.Imports["host"][0].Service}}, nil
	})
	network := listen(b, func(ctx context.Context, conn net.Conn) error { return server.Serve(ctx, conn, unit) })
	app := newApplication(b, contracts, network.address, certs.clientTLS(), prepareTimeout, frame.Handler(echo))
	use := app.acquire(b)
	payload, err := value.EncodeJSON(strings.Repeat("x", size))
	if err != nil {
		b.Fatal(err)
	}
	query, err := frame.NewQueryInvocation(contracts.query.Descriptor().Name, payload)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	err = framehost.BorrowExport(b.Context(), use, app.export, func(ctx context.Context, service frame.Service) error {
		run(func() error {
			reply, err := service.Invoke(ctx, query)
			if err == nil && reply != payload {
				return errors.New("remote benchmark changed the payload")
			}
			return err
		})
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
}
