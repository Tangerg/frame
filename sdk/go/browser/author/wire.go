package author

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"reflect"

	"github.com/Tangerg/frame/sdk/go/browser"
	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

const (
	ControlPath     = "/frame/control"
	MaxRequestBytes = 4096
)

type SourceConfiguration struct {
	AssetBase string `json:"assetBase"`
}

type Bootstrap struct {
	Origin      string              `json:"origin"`
	Credentials browser.Credentials `json:"credentials"`
}

type ActivationRequest struct {
	Unit host.UnitID `json:"unit"`
}

type RealmTarget struct {
	Token   string
	Release host.ReleaseRef
}

func RequireRealmCredential(w http.ResponseWriter, r *http.Request, token string) bool {
	if token != "" && r.Header.Get("Authorization") == "Bearer "+token {
		return true
	}
	http.Error(w, "application credential required", http.StatusForbidden)
	return false
}

type realmOperation struct {
	browser.HTTPOperation
	serve func(http.ResponseWriter, *http.Request, *browser.Bridge, RealmTarget)
}

var realmOperations = []realmOperation{
	realmCommand("activate", "/activate", http.StatusOK, func(ctx context.Context, bridge *browser.Bridge, target RealmTarget, input ActivationRequest) (browser.Execution, error) {
		return bridge.ActivateUnit(ctx, target.Token, host.UnitRef{ReleaseRef: target.Release, UnitID: input.Unit})
	}),
	realmCommand("sealRealm", "/realm/seal", http.StatusNoContent, func(ctx context.Context, bridge *browser.Bridge, target RealmTarget, _ struct{}) (struct{}, error) {
		return struct{}{}, bridge.SealRealm(ctx, target.Token)
	}),
}

func RealmOperations() []browser.HTTPOperation {
	operations := make([]browser.HTTPOperation, 0, len(realmOperations))
	for _, operation := range realmOperations {
		operations = append(operations, operation.HTTPOperation)
	}
	return operations
}

// MountRealm captures the target once per request. Authentication and dispatch
// use that same Realm and release even if the development Host replaces it.
func MountRealm(mux *http.ServeMux, bridge *browser.Bridge, current func() RealmTarget) {
	for _, operation := range realmOperations {
		mux.HandleFunc(operation.Method+" "+operation.Path, func(w http.ResponseWriter, r *http.Request) {
			target := current()
			if RequireRealmCredential(w, r, target.Token) {
				operation.serve(w, r, bridge, target)
			}
		})
	}
}

func realmCommand[I, O any](name, path string, status int, run func(context.Context, *browser.Bridge, RealmTarget, I) (O, error)) realmOperation {
	operation := browser.HTTPOperation{
		Name: name, Method: http.MethodPost, Path: path,
		SuccessStatus: status, Input: reflect.TypeFor[I](),
	}
	if status != http.StatusNoContent {
		operation.Output = reflect.TypeFor[O]()
	}
	return realmOperation{operation, func(w http.ResponseWriter, r *http.Request, bridge *browser.Bridge, target RealmTarget) {
		var input I
		if !readRequest(w, r, &input) {
			return
		}
		result, err := run(r.Context(), bridge, target, input)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if operation.Output != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(operation.SuccessStatus)
		if operation.Output != nil {
			_ = json.MarshalWrite(w, result)
		}
	}}
}

func readRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequestBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return false
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	if err := value.DecodeValue(data, target, "author request"); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}
