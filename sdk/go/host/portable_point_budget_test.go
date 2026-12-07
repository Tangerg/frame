package host_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestPortablePointUsesTheOriginalProfileBudgets(t *testing.T) {
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"example","methods":["read"]}`)
	value, err := framehost.NewDescriptorContract[string]("example.point-budget-value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[framevalue.JSON]("example.point-budget", "1", []byte(`true`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(value, point))
	if _, err := host.PrepareMetadata(point.Ref(), []byte(`{"priority":1}`)); err != nil {
		t.Fatalf("bounded metadata was refused: %v", err)
	}
	limits := framevalue.PortableLimits()
	tooDeep := []byte(strings.Repeat(`[`, limits.MaxJSONDepth) + `0` + strings.Repeat(`]`, limits.MaxJSONDepth))
	_, err = host.PrepareMetadata(point.Ref(), tooDeep)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "Point metadata bypassed the original validation budget")
	tooLarge := []byte(`{"description":"` + strings.Repeat("x", limits.MaxDescriptorBytes) + `"}`)
	_, err = framehost.NewPortablePoint[framevalue.JSON]("example.oversized-point", "1", tooLarge, value)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "Point constructor bypassed descriptor admission")
	oversizedDescriptor := point.Descriptor()
	oversizedDescriptor = append(oversizedDescriptor, bytes.Repeat([]byte(" "), limits.MaxDescriptorBytes+1-len(oversizedDescriptor))...)
	oversizedRef := point.Ref()
	oversizedRef.Digest = framevalue.Hash(oversizedDescriptor)
	_, err = framehost.BindPoint[framevalue.JSON, string](oversizedRef, oversizedDescriptor)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "typed Point binding bypassed descriptor admission")
	_, err = framehost.ParseDeclaration(oversizedRef, oversizedDescriptor)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "remote Point registration bypassed descriptor admission")
}
