package host_test

import (
	"bytes"
	"errors"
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
	if _, err := host.PrepareMetadata(point.Ref(), tooDeep); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("Point metadata bypassed the original validation budget: %v", err)
	}
	tooLarge := []byte(`{"description":"` + strings.Repeat("x", limits.MaxDescriptorBytes) + `"}`)
	if _, err := framehost.NewPortablePoint[framevalue.JSON]("example.oversized-point", "1", tooLarge, value); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("Point constructor bypassed descriptor admission: %v", err)
	}
	oversizedDescriptor := point.Descriptor()
	oversizedDescriptor = append(oversizedDescriptor, bytes.Repeat([]byte(" "), limits.MaxDescriptorBytes+1-len(oversizedDescriptor))...)
	oversizedRef := point.Ref()
	oversizedRef.Digest = framevalue.Hash(oversizedDescriptor)
	if _, err := framehost.BindPoint[framevalue.JSON, string](oversizedRef, oversizedDescriptor); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("typed Point binding bypassed descriptor admission: %v", err)
	}
	if _, err := framehost.ParseDeclaration(oversizedRef, oversizedDescriptor); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("remote Point registration bypassed descriptor admission: %v", err)
	}
}
