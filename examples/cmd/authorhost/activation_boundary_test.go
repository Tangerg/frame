package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			})
			host, err := framehost.New(ctx, framehost.Config{
				Authority: store,
			})
			testcheck.NoError(t, err)
			t.Cleanup(func() {
				if err := closeHost(host); err != nil {
					t.Error(err)
				}
			})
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
			t.Cleanup(func() {
				if err := bridge.SealRealm(context.Background(), credentials.Token); err != nil {
					t.Error(err)
				}
			})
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
