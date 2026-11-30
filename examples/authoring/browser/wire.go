package browserauthor

import (
	"errors"
	"io"
	"net/http"
	"reflect"

	"github.com/Tangerg/frame/browser"
	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

const (
	ControlPath  = "/frame/control"
	activatePath = "/activate"
	sealPath     = "/realm/seal"

	MaxRequestBytes = 4096
)

type SourceConfiguration struct {
	DocumentBase string `json:"documentBase"`
}

type Bootstrap struct {
	Origin      string              `json:"origin"`
	Credentials browser.Credentials `json:"credentials"`
}

type ActivationRequest struct {
	Unit host.UnitID `json:"unit"`
}

func ActivationHTTP() browser.HTTPOperation {
	return browser.HTTPOperation{
		Name: "activate", Method: http.MethodPost, Path: activatePath,
		SuccessStatus: http.StatusNoContent, Input: reflect.TypeFor[ActivationRequest](),
	}
}

func SealHTTP() browser.HTTPOperation {
	return browser.HTTPOperation{
		Name: "sealRealm", Method: http.MethodPost, Path: sealPath,
		SuccessStatus: http.StatusNoContent, Input: reflect.TypeFor[struct{}](),
	}
}

func Activate(w http.ResponseWriter, r *http.Request, h host.Host, realm host.RealmID, release host.ReleaseRef) {
	var input ActivationRequest
	if !readRequest(w, r, &input) {
		return
	}
	if _, err := h.ActivateUnit(r.Context(), realm, host.UnitRef{ReleaseRef: release, UnitID: input.Unit}); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func Seal(w http.ResponseWriter, r *http.Request, bridge *browser.Bridge, token string) {
	if !readRequest(w, r, &struct{}{}) {
		return
	}
	if err := bridge.SealRealm(r.Context(), token); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
