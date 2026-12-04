//go:build frame_python_interop

package managed_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func BenchmarkPythonDocumentQuery(b *testing.B) {
	for _, size := range []int{64, 16 << 10} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			env := newPythonEnvironment(b)
			input, err := value.EncodeJSON(struct {
				HTML string `json:"html"`
			}{HTML: "<p>" + strings.Repeat("x", size) + "</p>"})
			testcheck.NoError(b, err)
			query, err := frame.NewQueryInvocation("analyze", input)
			testcheck.NoError(b, err)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			env.withService(b, func(ctx context.Context, service frame.Service) error {
				for b.Loop() {
					if _, err := service.Invoke(ctx, query); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
}
