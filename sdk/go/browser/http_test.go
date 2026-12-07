package browser_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestControlHTTPRejectsInvalidShapeBeforeDispatch(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "http-shape", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	authority, err := json.Marshal(credentials.Authority)
	testcheck.NoError(t, err)
	realm, err := json.Marshal(credentials.Realm)
	testcheck.NoError(t, err)
	reconnect := `{"authority":` + string(authority) + `,"realm":` + string(realm)
	proof := `{"closeId":"close","authority":` + string(authority) + `,"realm":` + string(realm) + `,"execution":{"id":"unavailable","generation":"1"},"scopeId":"scope","scopeGeneration":"1","scopeKind":"invented","instances":[],"status":"released"}`
	cases := []struct {
		name string
		body string
	}{
		{"null envelope", `null`},
		{"missing method", `{"input":{}}`},
		{"null method", `{"method":null,"input":{}}`},
		{"wrong method type", `{"method":1,"input":{}}`},
		{"missing input", `{"method":"poll"}`},
		{"unknown envelope field", `{"method":"poll","input":{},"extra":true}`},
		{"null poll", `{"method":"poll","input":null}`},
		{"wrong poll type", `{"method":"poll","input":[]}`},
		{"unknown poll field", `{"method":"poll","input":{"extra":true}}`},
		{"missing executions", `{"method":"reconnect","input":` + reconnect + `}}`},
		{"null executions", `{"method":"reconnect","input":` + reconnect + `,"executions":null}}`},
		{"wrong executions type", `{"method":"reconnect","input":` + reconnect + `,"executions":{}}}`},
		{"null execution", `{"method":"reconnect","input":` + reconnect + `,"executions":[null]}}`},
		{"missing authority epoch", `{"method":"reconnect","input":{"authority":{"id":"` + credentials.Authority.ID + `"},"realm":` + string(realm) + `,"executions":[]}}`},
		{"unknown proof scope", `{"method":"prove","input":` + proof + `}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewBufferString(test.body))
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			e.bridge.Handler().ServeHTTP(response, request)
			var problem browser.HTTPProblem
			testcheck.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
			if response.Code != http.StatusBadRequest || problem.Code != "invalid_plan" {
				t.Fatalf("invalid request admitted: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	request := browser.ReconnectRequest{Authority: credentials.Authority, Realm: credentials.Realm, Executions: []browser.Execution{}}
	response := controlReply(t, e.bridge, credentials.Token, "reconnect", request)
	var result browser.ReconnectResult
	testcheck.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	if response.Code != http.StatusOK || result.Mode != browser.Revalidated || len(result.Executions) != 0 {
		t.Fatalf("malformed requests sealed the original Realm: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := controlReply(t, e.bridge, credentials.Token, "poll", browser.PollRequest{}); response.Code != http.StatusOK {
		t.Fatalf("valid empty input refused: status=%d body=%s", response.Code, response.Body.String())
	}
}

type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

func TestControlHTTPSeparatesReadFailureFromByteLimit(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "http-read", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name   string
		body   io.Reader
		status int
	}{
		{"interrupted body", failingBody{io.ErrUnexpectedEOF}, http.StatusBadRequest},
		{"oversized body", bytes.NewReader(bytes.Repeat([]byte(" "), 8<<20)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/control", test.body)
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			e.bridge.Handler().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status=%d, want %d: %s", response.Code, test.status, response.Body.String())
			}
		})
	}
}

func TestControlResponsesMatchGeneratedSDK(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	var samples []struct {
		Method string          `json:"method"`
		Body   json.RawMessage `json:"body"`
	}
	capture := func(method string, input any) json.RawMessage {
		t.Helper()
		response := controlReply(t, e.bridge, e.credentials.Token, method, input)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, response.Code, response.Body.String())
		}
		sample := struct {
			Method string          `json:"method"`
			Body   json.RawMessage `json:"body"`
		}{Method: method, Body: bytes.Clone(response.Body.Bytes())}
		samples = append(samples, sample)
		return sample.Body
	}
	plan, activated := e.beginActivation("component")
	capture("poll", browser.PollRequest{})
	capture("admitPlan", plan)
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)
	capture("poll", browser.PollRequest{})
	var snapshot browser.Snapshot
	testcheck.NoError(t, json.Unmarshal(capture("snapshot", snapshotRequest(e.first.Ref().Name)), &snapshot))
	capture("closeSnapshot", snapshot.ID)
	request := e.selectionRequest(plan, "acquire")
	var grant browser.UseGrant
	testcheck.NoError(t, json.Unmarshal(capture("acquire", request), &grant))
	capture("validateUse", grant)
	publicationRequest := browser.PublicationRequest{OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}}, MetadataJSON: `{"label":"dynamic"}`}
	var publication browser.PublicationResult
	testcheck.NoError(t, json.Unmarshal(capture("publish", publicationRequest), &publication))
	capture("publication", publicationRequest.OperationID)
	capture("withdraw", browser.Withdrawal{Authority: plan.Authority, OperationID: publication.Publication.OperationID})
	capture("prove", useProof(plan, grant))
	capture("reconnect", browser.ReconnectRequest{Authority: plan.Authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}})

	var err error
	e.plugin, err = framehost.Define(framehost.Definition{Revision: value.Hash([]byte("no-export-unit")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "view", Profile: framehost.BrowserJS}}}})
	testcheck.NoError(t, err)
	activated = beginBrowserActivation(e, "no-exports")
	for {
		projection, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		testcheck.NoError(t, err)
		if len(projection.Plans) > 0 {
			plan = projection.Plans[0]
			break
		}
		select {
		case err := <-activated:
			t.Fatalf("activation ended before plan: %v", err)
		case <-e.ctx.Done():
			t.Fatal(e.ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	var received browser.Poll
	testcheck.NoError(t, json.Unmarshal(capture("poll", browser.PollRequest{}), &received))
	plan = received.Plans[0]
	e.admit(plan)
	capture("admitPlan", plan)
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)

	var generated bytes.Buffer
	testcheck.NoError(t, browser.WriteControlProtocol(io.Discard, &generated))
	module := filepath.Join(t.TempDir(), "protocol.generated.ts")
	testcheck.NoError(t, os.WriteFile(module, generated.Bytes(), 0600))
	input, err := json.Marshal(samples)
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const { decodeControlOutput } = await import(pathToFileURL(process.argv[1]));
for (const { method, body } of JSON.parse(readFileSync(0, "utf8")))
  assert.doesNotThrow(() => decodeControlOutput(method, body), method + ": " + JSON.stringify(body));
`, module)
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("actual Handler replies failed SDK admission: %s\n%v", output, err)
	}
}

func TestShutdownCompletesAPollAndClosesABrowserPreconnect(t *testing.T) {
	entered := make(chan struct{})
	server := browser.NewWorkbenchServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		w.WriteHeader(http.StatusNoContent)
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	accepted := make(chan struct{}, 2)
	observe := server.ConnState
	server.ConnState = func(c net.Conn, state http.ConnState) {
		observe(c, state)
		if state == http.StateNew {
			accepted <- struct{}{}
		}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				t.Errorf("poll returned %s", response.Status)
			}
			err = response.Body.Close()
		}
		reply <- err
	}()
	<-entered
	<-accepted
	preconnect, err := net.Dial("tcp", listener.Addr().String())
	testcheck.NoError(t, err)
	defer preconnect.Close()
	<-accepted

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	testcheck.NoError(t, server.Shutdown(ctx))
	testcheck.NoError(t, <-reply)
	_, err = preconnect.Read(make([]byte, 1))
	testcheck.ErrorIs(t, err, io.EOF, "preconnected socket after shutdown")
}

func TestServeDeliversAnAdmittedPollAfterItsOwnerStops(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	entered := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- browser.ServeWorkbench(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			w.WriteHeader(http.StatusNoContent)
		}))
	}()
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				err = errors.New("poll returned " + response.Status)
			}
			err = errors.Join(err, response.Body.Close())
		}
		reply <- err
	}()
	<-entered
	stop()
	if err := <-reply; err != nil {
		t.Fatalf("admitted poll lost its reply: %v", err)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve after its owner stopped: %v", err)
	}
}
