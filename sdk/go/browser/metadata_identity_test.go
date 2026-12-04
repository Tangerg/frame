package browser_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

var readyMetadataBoundary func()

type foldedMetadata string

func (foldedMetadata) JSONSchemaModel() any { return "" }
func (m foldedMetadata) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(m))
}
func (m *foldedMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*m = foldedMetadata(strings.ToLower(decoded))
	return nil
}

type boundaryMetadata string

func (boundaryMetadata) JSONSchemaModel() any { return "" }
func (m boundaryMetadata) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(m))
}
func (m *boundaryMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if readyMetadataBoundary != nil {
		readyMetadataBoundary()
	}
	*m = boundaryMetadata(decoded)
	return nil
}

func TestReadyRevalidatesAfterMetadataPreparation(t *testing.T) {
	for _, boundary := range []struct {
		name          string
		cancelRequest bool
	}{
		{name: "cancellation", cancelRequest: true},
		{name: "recovery"},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "metadata.db"), true)
			point, err := framehost.NewPoint[boundaryMetadata, browser.Object]("test.metadata-admission", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, e.host.Register(point))
			e.plugin, err = framehost.Define(framehost.Definition{
				Revision: value.Hash([]byte("metadata-admission")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
					ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{
						{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "guarded", Contract: point.Ref()},
					},
				}}},
			})
			testcheck.NoError(t, err)
			plan, activated := e.beginActivation("publisher")
			report := e.readyReport(plan)
			for index, contribution := range report.Objects {
				if contribution.Object.Export.Contract == point.Ref() {
					report.Objects[index].MetadataJSON = `"Original"`
				}
			}
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			cause := framehost.ErrRecoveryRequired
			readyMetadataBoundary = func() { e.host.Admission().RequireRecovery(cause) }
			if boundary.cancelRequest {
				cause = context.Canceled
				readyMetadataBoundary = cancel
			}
			result, err := e.bridge.Ready(ctx, e.credentials.Token, report)
			readyMetadataBoundary = nil
			if !errors.Is(err, cause) || result.Decision == browser.Accepted {
				t.Fatalf("metadata preparation advanced Ready after %s: result=%+v, error=%v", boundary.name, result, err)
			}
			testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
			if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
				t.Fatalf("original report did not resume: result=%+v, error=%v", result, err)
			}
			testcheck.NoError(t, <-activated)
		})
	}
}

func TestPortablePublicationsPreserveOriginalWireMetadata(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "metadata.db"), true)
	capability, err := frame.NewCapability("test.metadata-value", frame.MethodDescriptor{
		Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`),
	})
	testcheck.NoError(t, err)
	service, err := framehost.NewPortableContract[browser.Object]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[foldedMetadata]("test.precise-metadata", "1", []byte(`{"type":"string"}`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(service, point))
	e.plugin, err = framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("precise-metadata")),
		Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
			ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{
				{Name: "preview", Contract: e.first.Ref()},
				{Name: "theme", Contract: e.second.Ref()},
				{Name: "precise", Contract: point.Ref()},
			},
		}}},
	})
	testcheck.NoError(t, err)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	const originalMetadata = `"Original"`
	for index, contribution := range report.Objects {
		if contribution.Object.Export.Contract == point.Ref() {
			report.Objects[index].MetadataJSON = originalMetadata
		}
	}
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("Ready: %+v, %v", result, err)
	}
	testcheck.NoError(t, <-activated)
	request := browser.PublicationRequest{
		OperationID: "precise-dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object: browser.ObjectRef{ObjectID: "precise-object", Export: browser.LocalExport{
			InstanceID: plan.Execution.ID, Name: "dynamic", Contract: point.Ref(),
		}},
		MetadataJSON: originalMetadata,
	}
	if result, err := e.bridge.Publish(e.ctx, e.credentials.Token, request); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("Publish: %+v, %v", result, err)
	}
	snapshot, err := e.host.Snapshot(e.ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := snapshot.Candidates(point.Ref())
	if err != nil || len(candidates) != 2 {
		t.Fatalf("published metadata: candidates=%d, error=%v", len(candidates), err)
	}
	for _, candidate := range candidates {
		encoded := candidate.MetadataJSON().String()
		if encoded != originalMetadata {
			t.Errorf("Go projection rewrote %s metadata: got=%s, want=%s", candidate.Source().Export, encoded, originalMetadata)
		}
	}
}
