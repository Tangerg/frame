package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

func authorFixture(t *testing.T) browserauthor.Artifact {
	t.Helper()
	directory := t.TempDir()
	declaration := filepath.Join(directory, "manifest.json")
	module := filepath.Join(directory, "plugin.mjs")
	testcheck.NoError(t, os.WriteFile(declaration, []byte(`{"package":"test","version":"dev","artifacts":[{"path":"plugin.mjs"}],"units":[{"id":"view","profile":"browser-js","module":{"entry":"plugin.mjs"}}]}`), 0o600))
	testcheck.NoError(t, os.WriteFile(module, []byte("export const units = [{id: 'view', imports: {}, exports: {}}];\n"), 0o600))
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
		testcheck.Equal(t, reply.Code, http.StatusForbidden, "foreign application credential sealed Realm: status")
	}
	activationContext, cancelActivation := context.WithCancel(ctx)
	defer cancelActivation()
	request := httptest.NewRequestWithContext(activationContext, http.MethodPost, "/activate", strings.NewReader(`{"unit":"view"}`))
	request.Header.Set("Authorization", "Bearer "+credentials.Token)
	activation := httptest.NewRecorder()
	activated := make(chan struct{})
	go func() {
		defer cancelActivation()
		handler.ServeHTTP(activation, request)
		close(activated)
	}()
	var poll browser.PollRequest
	var plan browser.LocalPlan
	for {
		pending, err := bridge.Poll(activationContext, credentials.Token, poll)
		testcheck.NoError(t, err)
		if len(pending.Plans) == 1 {
			plan = pending.Plans[0]
			break
		}
		poll.After = pending.Revision
	}
	cancelActivation()
	testcheck.Await(ctx, t, activated, "activated")
	testcheck.Equal(t, activation.Code, http.StatusConflict, "cancelled activation waiter returned")
	pending, err := bridge.Poll(ctx, credentials.Token, browser.PollRequest{})
	if err != nil || len(pending.Plans) != 1 || pending.Plans[0].ExecutionID != plan.ExecutionID {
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
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, plan.ExecutionID))
	record, err := store.Attempt(ctx, plan.ExecutionID)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "not-admitted" {
		t.Fatalf("unobserved plan was not retired by its Host owner: %+v %v", record, err)
	}
	dependencies, err := store.ExecutionDependencies(ctx)
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("sealed plan retained dependencies: %+v %v", dependencies, err)
	}
	next, err := host.Plan(ctx, framehost.PlanRequest{Realm: credentials.Realm, UnitRoots: []frame.UnitRef{view}})
	testcheck.NoError(t, err)
	_, err = host.Activate(ctx, next)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "sealed Realm admitted another activation")
	untouched, err := bridge.Poll(ctx, other.Token, browser.PollRequest{})
	if err != nil || untouched.Sealed {
		t.Fatalf("seal changed the Realm named by untrusted request data: %+v %v", untouched, err)
	}
}

func TestActivateRejectsInvalidCompleteBodyBeforeCreatingExecution(t *testing.T) {
	const prefix = "{\"unit\":\"view\"}"
	cases := []struct {
		name   string
		body   string
		status int
	}{
		{name: "second-json-value", body: prefix + "{\"unit\":\"ignored\"}", status: http.StatusBadRequest},
		{name: "invalid-trailing-data", body: prefix + " not-json", status: http.StatusBadRequest},
		{name: "body-beyond-capacity", body: prefix + strings.Repeat(" ", browserauthor.MaxRequestBytes), status: http.StatusRequestEntityTooLarge},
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
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/activate", strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			attempts, err := store.Attempts(ctx)
			testcheck.NoError(t, err)
			if len(attempts) != 0 {
				t.Fatalf("invalid request created %d execution attempts", len(attempts))
			}
			if response.Code != tc.status {
				t.Fatalf("invalid body response = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}
