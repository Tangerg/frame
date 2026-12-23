package browser

import (
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Handler exposes only an authenticated Realm's control port. The application
// owns bootstrap authentication, TLS, origin policy and the URL where it mounts
// this handler; no plugin can install a package or mint Realm credentials here.
func (b *Bridge) Handler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Content-Type", "application/json")
		if request.Method != http.MethodPost {
			writer.Header().Set("Allow", http.MethodPost)
			writeProblem(writer, http.StatusMethodNotAllowed, invalidProblem.code, "POST is required")
			return
		}
		token, bearer := strings.CutPrefix(request.Header.Get(authorizationHeader), bearerScheme)
		if !bearer {
			writeProblem(writer, http.StatusUnauthorized, deniedProblem.code, "Realm authentication is required")
			return
		}
		if _, err := b.anySession(token); err != nil {
			writeProblem(writer, http.StatusUnauthorized, deniedProblem.code, "Realm authentication failed")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, b.config.MaxMessageBytes))
		if _, exceeded := errors.AsType[*http.MaxBytesError](err); exceeded {
			writeProblem(writer, http.StatusRequestEntityTooLarge, capacityProblem.code, "control request exceeds its byte limit")
			return
		}
		if err != nil {
			writeProblem(writer, http.StatusBadRequest, invalidProblem.code, "control request could not be read")
			return
		}
		var envelope HTTPEnvelope
		if err := framevalue.DecodeValue(body, &envelope, "control request"); err != nil {
			writeProblem(writer, http.StatusBadRequest, invalidProblem.code, "invalid control request")
			return
		}
		result, err := b.dispatch(request.Context(), token, envelope)
		if err != nil {
			problem := problemOf(err)
			writeProblem(writer, problem.status, problem.code, problem.message)
			return
		}
		encoded, err := marshalControl(result)
		if err != nil {
			writeProblem(writer, http.StatusInternalServerError, uncertainProblem.code, "control response could not be encoded")
			return
		}
		if int64(len(encoded)) > b.config.MaxMessageBytes {
			writeProblem(writer, http.StatusServiceUnavailable, uncertainProblem.code, "control response exceeds its byte limit")
			return
		}
		_, _ = writer.Write(encoded)
	})
}

const (
	authorizationHeader = "Authorization"
	bearerScheme        = "Bearer "
)

func decodeInput[T any](input jsontext.Value) (T, error) {
	var value T
	err := framevalue.DecodeValue(input, &value, "control input")
	if err != nil {
		return value, errors.Join(frame.ErrInvalid, err)
	}
	return value, nil
}

func writeProblem(writer http.ResponseWriter, status int, code, message string) {
	writer.WriteHeader(status)
	_, _ = writer.Write(wireBytes(HTTPProblem{Code: code, Message: message}))
}
