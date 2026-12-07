package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestMetadataSnapshotDetachesOverlappingSliceViews(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := framehost.NewPoint[any, string]("example.metadata", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	label := map[string][]string{"label": {"original"}}
	metadata := make([]any, 2)
	metadata[0] = label
	metadata[1] = metadata[:1]
	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "entry", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("entry", point).Value(any(metadata), "value")}, nil
		},
	})
	if _, err := host.Activate(ctx, source("metadata", plugin, "main", "entry", point.Ref())); err != nil {
		t.Fatalf("finite overlapping metadata was rejected: %v", err)
	}
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("metadata candidates: %v, %v", candidates, err)
	}
	label["label"][0] = "producer mutation"
	first := candidates[0].Metadata.([]any)
	if first[0].(map[string]any)["label"].([]any)[0] != "original" || first[1].([]any)[0].(map[string]any)["label"].([]any)[0] != "original" {
		t.Fatal("snapshot retained the producer's nested references")
	}
	first[1].([]any)[0].(map[string]any)["label"].([]any)[0] = "consumer mutation"
	reread, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	second := reread[0].Metadata.([]any)
	if second[1].([]any)[0].(map[string]any)["label"].([]any)[0] != "original" {
		t.Fatal("candidate metadata exposed its original nested references")
	}
}

func TestMetadataRefusesCyclesAndLiveValues(t *testing.T) {
	cyclicMap := make(map[string]any)
	cyclicMap["self"] = cyclicMap
	cyclicSlice := make([]any, 1)
	cyclicSlice[0] = cyclicSlice
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "map cycle", value: cyclicMap},
		{name: "slice cycle", value: cyclicSlice},
		{name: "live callback", value: map[string]any{"callback": func() {}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			point, err := framehost.NewPoint[any, string]("example.invalid-metadata", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(point))
			plugin := installNative(t, host, "metadata", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "entry", Contract: point.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{framehost.Offer("entry", point).Value(test.value, "value")}, nil
				},
			})
			_, err = host.Activate(testContext(t), source("metadata", plugin, "main", "entry", point.Ref()))
			testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid metadata was admitted")
		})
	}
}

var metadataDecodeUnavailable atomic.Bool
var errMetadataDecode = errors.New("metadata decoder is unavailable")

type fallibleMetadata struct{ framevalue.JSON }

func (m *fallibleMetadata) UnmarshalJSON(raw []byte) error {
	if metadataDecodeUnavailable.Load() {
		return errMetadataDecode
	}
	return m.JSON.UnmarshalJSON(raw)
}

func TestMetadataReadReportsOriginalCodecFailure(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	capability, err := frame.NewCapability("metadata.codec", frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`)})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[string]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[fallibleMetadata]("metadata.fallible", "1", []byte(`true`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	encoded, err := framevalue.ParseJSON([]byte(`"published"`))
	testcheck.NoError(t, err)
	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("member", point).Value(fallibleMetadata{encoded}, "callable")}, nil
		},
	})
	_, err = host.Activate(ctx, source("metadata", plugin, "main", "member", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	t.Cleanup(func() { metadataDecodeUnavailable.Store(false) })
	metadataDecodeUnavailable.Store(true)
	_, err = framehost.Candidates(snapshot, point)
	testcheck.ErrorIs(t, err, errMetadataDecode, "metadata read lost its decoder error")
	metadataDecodeUnavailable.Store(false)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	metadataDecodeUnavailable.Store(true)
	refs, err := snapshot.Candidates(point.Ref())
	testcheck.NoError(t, err)
	if raw := refs[0].MetadataJSON(); raw != encoded {
		t.Fatalf("typed decoding changed the admitted wire value: %s", raw)
	}
	selection, err := framehost.Select(snapshot, point, "one", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, host)
	testcheck.ErrorIs(t, host.With(ctx, scope, plan, func(access framehost.Access) error {
		_, err := selection.One(access)
		return err
	}), errMetadataDecode, "selected metadata lost its decoder error")
}

type mutatingMetadata struct {
	Items []string `json:"items"`
}

func (m mutatingMetadata) MarshalJSON() ([]byte, error) {
	m.Items[0] = "after"
	return []byte(`{"items":["after"]}`), nil
}

type metadataDocument struct {
	Items []string `json:"items"`
}

func (mutatingMetadata) JSONSchemaModel() any { return metadataDocument{} }

func (m *mutatingMetadata) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, (*metadataDocument)(m))
}

func TestMetadataEncodingCannotMutatePublication(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := framehost.NewPoint[mutatingMetadata, string]("encoding.metadata", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("member", point).Value(mutatingMetadata{Items: []string{"before"}}, "value")}, nil
		},
	})
	_, err = host.Activate(ctx, source("metadata", plugin, "main", "member", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	beforeRevision, err := snapshot.Revision(point.Ref())
	testcheck.NoError(t, err)
	before, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	beforeMetadata := before[0].Metadata
	if beforeMetadata.Items[0] != "after" {
		t.Fatalf("typed reader did not see the published value: %v", beforeMetadata.Items)
	}
	refs, err := snapshot.Candidates(point.Ref())
	testcheck.NoError(t, err)
	encoded := refs[0].MetadataJSON()
	if encoded.String() != `{"items":["after"]}` {
		t.Fatalf("wire metadata: %s", encoded)
	}
	beforeMetadata.Items[0] = "edited by reader"
	fresh, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	freshRevision, err := fresh.Revision(point.Ref())
	testcheck.NoError(t, err)
	after, err := framehost.Candidates(fresh, point)
	testcheck.NoError(t, err)
	afterMetadata := after[0].Metadata
	if got := afterMetadata.Items[0]; got != "after" || beforeRevision != freshRevision {
		t.Fatalf("metadata encoder mutated the admitted publication: metadata=%s revision before=%d after=%d", got, beforeRevision, freshRevision)
	}
}

func TestPreparedMetadataKeepsItsOriginalContractAndProjection(t *testing.T) {
	type preparationCase uint8
	const (
		zeroMetadata preparationCase = iota
		differentContract
		newProjection
	)
	for _, scenario := range []struct {
		name string
		kind preparationCase
	}{
		{name: "zero metadata", kind: zeroMetadata},
		{name: "different contract", kind: differentContract},
		{name: "new local projection", kind: newProjection},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			first, err := framehost.NewPoint[string, string]("test.original-metadata", "1")
			testcheck.NoError(t, err)
			second, err := framehost.NewPoint[string, string]("test.different-metadata", "1")
			testcheck.NoError(t, err)
			if scenario.kind == newProjection {
				testcheck.NoError(t, host.Register(publishedDeclaration(t, first)))
			} else if err := host.Register(first, second); err != nil {
				t.Fatal(err)
			}
			var metadata framehost.PreparedMetadata
			if scenario.kind != zeroMetadata {
				input := []byte(`"original"`)
				if scenario.kind == newProjection {
					input = []byte(`42`)
				}
				metadata, err = host.PrepareMetadata(first.Ref(), input)
				testcheck.NoError(t, err)
				captured := metadata.JSON().String()
				input[0] = 'x'
				if metadata.JSON().String() != captured {
					t.Fatal("caller rewrote prepared metadata")
				}
			}
			if scenario.kind == newProjection {
				testcheck.NoError(t, host.Register(first))
				if _, err := host.PrepareMetadata(first.Ref(), []byte(`42`)); err == nil {
					t.Fatal("new Go projection accepted an invalid value")
				}
			}
			point := first
			if scenario.kind == differentContract {
				point = second
			}
			plugin := installNative(t, host, "metadata", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{{Name: "member", Contract: point.Ref(), Metadata: metadata, Value: "callable"}}, nil
				},
			})
			_, err = host.Activate(t.Context(), source("metadata", plugin, "main", "member", point.Ref()))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "prepared metadata changed its admitted contract or projection")
		})
	}
}

type wireMetadataDriver struct {
	point    framehost.ContractRef
	metadata framevalue.JSON
}

func (wireMetadataDriver) Profile() framehost.Profile { return "test.wire-metadata" }
func (d wireMetadataDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	return []framehost.ExportValue{{Name: "member", Contract: d.point, Metadata: d.metadata, Value: "original value"}}, nil
}

func (d wireMetadataDriver) ValidateExport(instanceID string, export framehost.ExportValue) error {
	if !frame.ValidName(instanceID) || export.Name != "member" || export.Contract != d.point {
		return frame.ErrContractMismatch
	}
	if _, ok := export.Value.(string); !ok {
		return frame.ErrContractMismatch
	}
	return nil
}

func TestPublishedWireMetadataHasNoFrozenGoTarget(t *testing.T) {
	type metadata struct {
		Label *string `json:"label,omitzero"`
	}
	capability, err := frame.NewCapability("example.wire-metadata.value", frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`)})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[string]("1", capability)
	testcheck.NoError(t, err)
	schema, err := framevalue.SchemaFor[metadata]()
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[metadata]("example.wire-metadata.point", "1", schema, service)
	testcheck.NoError(t, err)
	encoded, err := framevalue.ParseJSON([]byte(`{"label":"original"}`))
	testcheck.NoError(t, err)
	driver := wireMetadataDriver{point: point.Ref(), metadata: encoded}
	host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
	for _, declaration := range []framehost.Declaration{service, point} {
		testcheck.NoError(t, host.Register(publishedDeclaration(t, declaration)))
	}
	plugin := installNative(t, host, "provider", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}}})
	_, err = host.Activate(t.Context(), source("provider", plugin, "main", "member", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(t.Context(), point.Ref())
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("local binding invalidated the original snapshot: candidates=%d, error=%v", len(candidates), err)
	}
	first := candidates[0].Metadata
	if first.Label == nil || *first.Label != "original" {
		t.Fatalf("typed metadata did not decode its original wire value: %+v", first)
	}
	*first.Label = "changed"
	wirePoint, err := framehost.BindPoint[framevalue.JSON, string](point.Ref(), point.Descriptor())
	testcheck.NoError(t, err)
	wireCandidates, err := framehost.Candidates(snapshot, wirePoint)
	if err != nil || len(wireCandidates) != 1 {
		t.Fatalf("wire view lost the original snapshot: candidates=%d, error=%v", len(wireCandidates), err)
	}
	if wire := wireCandidates[0].Metadata; wire.String() != encoded.String() {
		t.Fatalf("wire view changed the original value: %s", wire.String())
	}
	selection, err := framehost.Select(snapshot, point, "original", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, host)
	testcheck.NoError(t, host.With(t.Context(), scope, plan, func(access framehost.Access) error {
		member, err := selection.One(access)
		if err != nil {
			return err
		}
		if member.Metadata.Label == nil || *member.Metadata.Label != "original" || member.Value != "original value" {
			t.Errorf("selected view changed its original wire value: %+v", member)
		}
		return nil
	}))
}

func TestPortableMetadataUsesAdmittedValueShape(t *testing.T) {
	t.Run("plain-integer-control", func(t *testing.T) {
		checkPortableMetadata[struct {
			Count int `json:"count"`
		}](t, `{"count":1}`)
	})
	t.Run("opaque-json-control", func(t *testing.T) {
		checkPortableMetadata[framevalue.JSON](t, `{"payload":null}`)
	})
	t.Run("nullable-interface", func(t *testing.T) {
		checkPortableMetadata[any](t, `null`)
	})
	t.Run("nested-opaque-json", func(t *testing.T) {
		checkPortableMetadata[struct {
			Payload framevalue.JSON `json:"payload"`
		}](t, `{"payload":null}`)
	})
	t.Run("exact-number", func(t *testing.T) {
		checkPortableMetadata[struct {
			Count framevalue.Number `json:"count"`
		}](t, `{"count":9007199254740993}`)
	})
	t.Run("optional-field-present", func(t *testing.T) {
		type metadata struct {
			Label *string `json:"label,omitzero"`
		}
		checkPortableMetadata(t, `{"label":"present"}`, func(value metadata) { *value.Label = "changed" })
	})
	t.Run("optional-field-absent", func(t *testing.T) {
		checkPortableMetadata[struct {
			Label *string `json:"label,omitzero"`
		}](t, `{}`)
	})
}

func TestPointRejectsUnencodableMetadataProjection(t *testing.T) {
	if _, err := framehost.NewPoint[float64, string]("test.native-lossy", "1"); err == nil {
		t.Error("native constructor admitted a lossy metadata projection")
	}
	capability, err := frame.NewCapability("test.metadata-projection", frame.MethodDescriptor{
		Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`),
	})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[string]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[framevalue.JSON]("test.metadata-projection", "1", []byte(`true`), service)
	testcheck.NoError(t, err)
	if _, err := framehost.NewPortablePoint[float64]("test.lossy-projection", "1", []byte(`true`), service); err == nil {
		t.Error("constructor admitted a lossy metadata projection")
	}
	if _, err := framehost.BindPoint[float64, string](point.Ref(), point.Descriptor()); err == nil {
		t.Error("binding admitted a lossy metadata projection")
	}
	if _, err := framehost.BindPoint[chan string, string](point.Ref(), point.Descriptor()); err == nil {
		t.Error("binding admitted a live metadata projection")
	}
}

func checkPortableMetadata[M any](t *testing.T, document string, mutate ...func(M)) {
	t.Helper()
	rawSchema, err := framevalue.SchemaFor[M]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(rawSchema)
	testcheck.NoError(t, err)
	if err := schema.Validate([]byte(document)); err != nil {
		t.Fatalf("canonical schema refused input: %v", err)
	}
	var decoded M
	if err := framevalue.DecodeValue([]byte(document), &decoded, "metadata"); err != nil {
		t.Fatalf("canonical value decoder refused input: %v", err)
	}
	capability, err := frame.NewCapability("portable.metadata.service", frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`)})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[string]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[M]("portable.metadata.point", "1", rawSchema, service)
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{})
	testcheck.NoError(t, host.Register(service, point))
	if _, err := host.PrepareMetadata(point.Ref(), []byte(document)); err != nil {
		t.Fatalf("registered portable metadata rejected its own admitted representation: %v", err)
	}

	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("member", point).Value(decoded, "callable")}, nil
		},
	})
	ctx := testContext(t)
	_, err = host.Activate(ctx, source("metadata", plugin, "main", "member", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	if len(candidates) != 1 {
		t.Fatalf("candidates=%d", len(candidates))
	}
	check := func(metadata M) {
		t.Helper()
		wire, err := framevalue.EncodeJSON(metadata)
		testcheck.NoError(t, err)
		if wire.String() != document {
			t.Fatalf("metadata wire=%s, want %s", wire, document)
		}
	}
	read := func() M {
		t.Helper()
		fresh, err := framehost.Candidates(snapshot, point)
		testcheck.NoError(t, err)
		return fresh[0].Metadata
	}
	check(read())
	for _, change := range mutate {
		change(decoded)
		change(read())
		check(read())
	}
	refs, err := snapshot.Candidates(point.Ref())
	testcheck.NoError(t, err)
	wire := refs[0].MetadataJSON().String()
	if wire != document {
		t.Fatalf("candidate wire=%s, want %s", wire, document)
	}
	selection, err := framehost.Select(snapshot, point, "only-member", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, host)
	testcheck.NoError(t, host.With(ctx, scope, plan, func(access framehost.Access) error {
		member, err := selection.One(access)
		if err != nil {
			return err
		}
		check(member.Metadata)
		if member.Value != "callable" {
			t.Fatalf("value=%q", member.Value)
		}
		return nil
	}))
}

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

type accessCodecMetadata string

type metadataAccessHook struct {
	call    func() error
	entered atomic.Bool
}

// A codec has no context parameter; this test hook connects its invocation to
// the one borrow being exercised. These tests do not run in parallel.
var activeMetadataAccess atomic.Pointer[metadataAccessHook]

func (m accessCodecMetadata) MarshalJSON() ([]byte, error) { return json.Marshal(string(m)) }
func (accessCodecMetadata) JSONSchemaModel() any           { return "" }
func (m *accessCodecMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*m = accessCodecMetadata(decoded)
	if hook := activeMetadataAccess.Load(); hook != nil && hook.entered.CompareAndSwap(false, true) {
		return hook.call()
	}
	return nil
}

type metadataAccessFixture struct {
	host      framehost.Host
	owner     frame.Lifetime
	scope     framehost.ScopeGrant
	plan      framehost.BindingPlan
	selection framehost.Selection[accessCodecMetadata, string]
}

func newMetadataAccess(t *testing.T) metadataAccessFixture {
	t.Helper()
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	capability, err := frame.NewCapability("test.access-metadata-service", frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`)})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[string]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[accessCodecMetadata]("test.access-metadata", "1", []byte(`{"type":"string"}`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("member", point).Value(accessCodecMetadata("metadata"), "value")}, nil
		},
	})
	_, err = host.Activate(ctx, source("metadata", plugin, "main", "member", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	selection, err := framehost.Select(snapshot, point, "test.metadata-access", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	return metadataAccessFixture{host, owner, scope, plan, selection}
}

func TestMetadataCodecCanReenterItsOriginalAccess(t *testing.T) {
	f := newMetadataAccess(t)
	ctx := testContext(t)
	reentered := make(chan error, 1)
	var copied framehost.Access
	defer activeMetadataAccess.Store(nil)
	err := f.host.With(ctx, f.scope, f.plan, func(access framehost.Access) error {
		copied = access
		hook := &metadataAccessHook{call: func() error {
			go func() {
				member, err := f.selection.One(access)
				if err == nil && (member.Metadata != "metadata" || member.Value != "value") {
					err = errors.New("reentered access changed its original member")
				}
				reentered <- err
			}()
			select {
			case err := <-reentered:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		activeMetadataAccess.Store(hook)
		_, err := f.selection.One(access)
		return err
	})
	activeMetadataAccess.Store(nil)
	if err != nil {
		t.Fatalf("codec could not reenter the original access: %v", err)
	}
	_, err = f.selection.One(copied)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "copied access survived its original borrow")
}

func TestBorrowJoinsAnAcceptedMetadataReadBeforeReleasingItsWork(t *testing.T) {
	f := newMetadataAccess(t)
	ctx := testContext(t)
	entered, release := make(chan struct{}), make(chan struct{})
	callbackReturned := make(chan struct{})
	read := make(chan error, 1)
	borrowed := make(chan error, 1)
	var copied framehost.Access
	activeMetadataAccess.Store(&metadataAccessHook{call: func() error {
		close(entered)
		<-release
		return nil
	}})
	defer activeMetadataAccess.Store(nil)
	go func() {
		borrowed <- f.host.With(ctx, f.scope, f.plan, func(access framehost.Access) error {
			copied = access
			go func() { _, err := f.selection.One(copied); read <- err }()
			<-entered
			close(callbackReturned)
			return nil
		})
	}()
	select {
	case <-callbackReturned:
	case <-ctx.Done():
		close(release)
		t.Fatal(ctx.Err())
	}
	var early error
	finishedEarly := false
	select {
	case early = <-borrowed:
		finishedEarly = true
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	readErr := <-read
	if !finishedEarly {
		early = <-borrowed
	}
	if finishedEarly || early != nil {
		t.Fatalf("borrow did not join its original metadata read: early=%v, error=%v", finishedEarly, early)
	}
	if readErr != nil && !errors.Is(readErr, frame.ErrClosed) {
		t.Fatalf("accepted metadata read failed: %v", readErr)
	}
	_, err := f.selection.One(copied)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed access accepted another metadata read")
}

func TestMetadataReadUsesTheOriginalBorrowWorkBudget(t *testing.T) {
	f := newMetadataAccess(t)
	ctx := testContext(t)
	use, err := f.host.Acquire(ctx, f.plan, framehost.UseConfig{Owner: f.owner, Scope: f.scope})
	testcheck.NoError(t, err)
	var held []frame.Work
	defer func() {
		for _, work := range held {
			work.Finish()
		}
		if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
			t.Errorf("Use cleanup: %+v, %v", outcome, err)
		}
	}()
	for {
		work, err := use.Enter(ctx)
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		testcheck.NoError(t, err)
		held = append(held, work)
	}
	if len(held) == 0 {
		t.Fatal("Use had no work budget")
	}
	held[len(held)-1].Finish()
	held = held[:len(held)-1]
	err = framehost.Borrow(ctx, use, f.selection, func(_ context.Context, values []string) error {
		if len(values) != 1 || values[0] != "value" {
			return errors.New("borrow lost its original selected value")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("one available Work could not admit one borrow: %v", err)
	}
}
