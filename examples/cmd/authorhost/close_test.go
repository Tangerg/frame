package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/browser"
	browserauthor "github.com/Tangerg/frame/sdk/go/browser/author"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func authorFixture(t *testing.T) browserauthor.Artifact {
	t.Helper()
	directory := t.TempDir()
	declaration := filepath.Join(directory, "manifest.json")
	module := filepath.Join(directory, "plugin.mjs")
	testcheck.NoError(t, os.WriteFile(declaration, []byte(`{"package":"test","version":"dev","artifacts":[{"path":"plugin.mjs"}],"units":[{"id":"view","profile":"browser-js","module":{"entry":"plugin.mjs"}}]}`), 0600))
	testcheck.NoError(t, os.WriteFile(module, []byte("export const units = [{id: 'view', imports: {}, exports: {}}];\n"), 0600))
	artifact, err := browserauthor.ReadArtifact(t.Context(), directory)
	testcheck.NoError(t, err)
	return artifact
}

func TestSealRouteClosesOriginalRealmAfterActivationWaitWasCancelled(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), closeTimeout)
	defer cancel()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "author.db"), Admission: admission})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, closeHost(host)) })
	author := authorFixture(t)
	modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return author })
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: modules})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(bridge))
	installed, err := host.Install(ctx, framehost.InstallationConfig{ID: installationID, Plugin: author.Plugin(), Enabled: true})
	testcheck.NoError(t, err)
	credentials, err := bridge.OpenRealm(ctx, "author-client", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, bridge.SealRealm(context.Background(), credentials.Token)) })
	other, err := bridge.OpenRealm(ctx, "other-client", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)
	view := installed.Unit("view")
	handler := routes(bridge, modules, view.ReleaseRef, credentials)
	for _, token := range []string{"", other.Token} {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/realm/seal", strings.NewReader("not-json"))
		request.Header.Set("Authorization", "Bearer "+token)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		if reply.Code != http.StatusForbidden {
			t.Fatalf("foreign application credential sealed Realm: status %d", reply.Code)
		}
	}
	activationContext, cancelActivation := context.WithCancel(ctx)
	defer cancelActivation()
	request := httptest.NewRequestWithContext(activationContext, http.MethodPost, "/activate", strings.NewReader(`{"unit":"view"}`))
	request.Header.Set("Authorization", "Bearer "+credentials.Token)
	activation := httptest.NewRecorder()
	activated := make(chan struct{})
	go func() {
		handler.ServeHTTP(activation, request)
		close(activated)
	}()
	var plan browser.LocalPlan
	for plan.Execution.ID == "" {
		pending, err := bridge.Poll(ctx, credentials.Token, browser.PollRequest{})
		testcheck.NoError(t, err)
		if len(pending.Plans) == 1 {
			plan = pending.Plans[0]
			break
		}
		select {
		case <-activated:
			t.Fatalf("activation finished before an approved plan: %d %s", activation.Code, activation.Body)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	cancelActivation()
	select {
	case <-activated:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if activation.Code != http.StatusConflict {
		t.Fatalf("cancelled activation waiter returned %d", activation.Code)
	}
	pending, err := bridge.Poll(ctx, credentials.Token, browser.PollRequest{})
	if err != nil || len(pending.Plans) != 1 || pending.Plans[0].Execution != plan.Execution {
		t.Fatalf("wait cancellation was mistaken for execution exit: %+v %v", pending, err)
	}
	invalidSeal := httptest.NewRequestWithContext(ctx, http.MethodPost, "/realm/seal", strings.NewReader(`{"token":"`+other.Token+`"}`))
	invalidSeal.Header.Set("Authorization", "Bearer "+credentials.Token)
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, invalidSeal)
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("seal accepted undeclared input: %d %s", refused.Code, refused.Body)
	}
	for range 2 {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/realm/seal", strings.NewReader(`{}`))
		request.Header.Set("Authorization", "Bearer "+credentials.Token)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		if reply.Code != http.StatusNoContent || reply.Body.Len() != 0 {
			t.Fatalf("seal did not acknowledge original Realm: %d %s", reply.Code, reply.Body)
		}
	}
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, plan.Execution.ID))
	record, err := store.Attempt(ctx, plan.Execution.ID)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "not-admitted" {
		t.Fatalf("unobserved plan was not retired by its Host owner: %+v %v", record, err)
	}
	dependencies, err := store.ExecutionDependencies(ctx)
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("sealed plan retained dependencies: %+v %v", dependencies, err)
	}
	_, err = host.ActivateUnit(ctx, credentials.Realm.HostRealm(), view)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "sealed Realm admitted another activation")
	reconnected, err := bridge.Reconnect(ctx, other.Token, browser.ReconnectRequest{Authority: other.Authority, Realm: other.Realm, Executions: []browser.Execution{}})
	if err != nil || reconnected.Mode != browser.Revalidated {
		t.Fatalf("seal changed the Realm named by untrusted request data: %+v %v", reconnected, err)
	}
}

func TestActivateRejectsInvalidCompleteBodyBeforeCreatingExecution(t *testing.T) {
	const prefix = "{\"unit\":\"view\"}"
	cases := []struct {
		name   string
		body   string
		status int
	}{
		{"second-json-value", prefix + "{\"unit\":\"ignored\"}", http.StatusBadRequest},
		{"invalid-trailing-data", prefix + " not-json", http.StatusBadRequest},
		{"body-beyond-capacity", prefix + strings.Repeat(" ", browserauthor.MaxRequestBytes), http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), closeTimeout)
			defer cancel()
			admission := framehost.NewAdmission()
			store, err := sqlite.Open(ctx, sqlite.Config{
				Path:      filepath.Join(t.TempDir(), "author.db"),
				Admission: admission,
			})
			testcheck.NoError(t, err)
			t.Cleanup(func() { testcheck.Check(t, store.Close()) })
			host, err := framehost.New(ctx, framehost.Config{
				Authority: store,
			})
			testcheck.NoError(t, err)
			t.Cleanup(func() { testcheck.Check(t, closeHost(host)) })
			author := authorFixture(t)
			modules := browserauthor.NewModuleSource(installationID, func() browserauthor.Artifact { return author })
			bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{
				Host:   host,
				Source: modules,
			})
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.RegisterDriver(bridge))
			installed, err := host.Install(ctx, framehost.InstallationConfig{
				ID: installationID, Plugin: author.Plugin(), Enabled: true,
			})
			testcheck.NoError(t, err)
			credentials, err := bridge.OpenRealm(ctx, "audit-client", "0123456789abcdef0123456789abcdef")
			testcheck.NoError(t, err)
			t.Cleanup(func() { testcheck.Check(t, bridge.SealRealm(context.Background(), credentials.Token)) })
			handler := routes(bridge, modules, installed.Unit("view").ReleaseRef, credentials)
			requestContext, cancelRequest := context.WithCancel(ctx)
			defer cancelRequest()
			request := httptest.NewRequestWithContext(
				requestContext, http.MethodPost, "/activate", strings.NewReader(tc.body),
			)
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				handler.ServeHTTP(response, request)
			}()

			var plan browser.LocalPlan
		observe:
			for {
				projection, err := bridge.Poll(ctx, credentials.Token, browser.PollRequest{})
				testcheck.NoError(t, err)
				if len(projection.Plans) != 0 {
					plan = projection.Plans[0]
					break
				}
				select {
				case <-done:
					break observe
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}

			cancelRequest()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			testcheck.NoError(t, bridge.SealRealm(ctx, credentials.Token))
			if plan.Execution.ID != "" {
				testcheck.NoError(t, host.WaitInstanceRetired(ctx, plan.Execution.ID))
				t.Fatalf("invalid complete request activated BrowserJS execution: bodyBytes=%d limit=%d execution=%s unit=%s responseAfterWaitCancellation=%d; expected boundary rejection before activation",
					len(tc.body), browserauthor.MaxRequestBytes, plan.Execution.ID,
					plan.Unit.Source.UnitID, response.Code)
			}
			if response.Code != tc.status {
				t.Fatalf("invalid body response = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}
