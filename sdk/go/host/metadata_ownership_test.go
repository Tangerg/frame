package host_test

import (
	"context"
	"encoding/json"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
)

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
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(point); err != nil {
		t.Fatal(err)
	}
	plugin := installNative(t, host, "metadata", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("member", point).Value(mutatingMetadata{Items: []string{"before"}}, "value")}, nil
		},
	})
	if _, err := host.Activate(ctx, source("metadata", plugin, "main", "member", point.Ref())); err != nil {
		t.Fatal(err)
	}
	snapshot, err := host.Snapshot(ctx, point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	beforeRevision, err := snapshot.Revision(point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	before, err := framehost.Candidates(snapshot, point)
	if err != nil {
		t.Fatal(err)
	}
	beforeMetadata := before[0].Metadata
	if beforeMetadata.Items[0] != "after" {
		t.Fatalf("typed reader did not see the published value: %v", beforeMetadata.Items)
	}
	refs, err := snapshot.Candidates(point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	encoded := refs[0].MetadataJSON()
	if encoded.String() != `{"items":["after"]}` {
		t.Fatalf("wire metadata: %s", encoded)
	}
	beforeMetadata.Items[0] = "edited by reader"
	fresh, err := host.Snapshot(ctx, point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	freshRevision, err := fresh.Revision(point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	after, err := framehost.Candidates(fresh, point)
	if err != nil {
		t.Fatal(err)
	}
	afterMetadata := after[0].Metadata
	if got := afterMetadata.Items[0]; got != "after" || beforeRevision != freshRevision {
		t.Fatalf("metadata encoder mutated the admitted publication: metadata=%s revision before=%d after=%d", got, beforeRevision, freshRevision)
	}
}
