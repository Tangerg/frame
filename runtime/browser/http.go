package browser

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Handler serves the control requests of authenticated Realms. Authentication
// of the page, TLS and the origin policy are left to the application.
func (b *Bridge) Handler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Content-Type", "application/json")
		if request.Method != http.MethodPost {
			writer.Header().Set("Allow", http.MethodPost)
			writeProblem(writer, http.StatusMethodNotAllowed, invalidProblem.code, "use the method POST")
			return
		}
		token, bearer := strings.CutPrefix(request.Header.Get(authorizationHeader), bearerScheme)
		if !bearer {
			writeProblem(writer, http.StatusUnauthorized, deniedProblem.code, "the request needs the token of a Realm")
			return
		}
		session, err := b.anySession(token)
		if err != nil {
			writeProblem(writer, http.StatusUnauthorized, deniedProblem.code, "the Host does not know this token; open the Realm again or resume it")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, b.config.MaxMessageBytes))
		if _, exceeded := errors.AsType[*http.MaxBytesError](err); exceeded {
			writeProblem(writer, http.StatusRequestEntityTooLarge, capacityProblem.code, fmt.Sprintf("the request has more than %d bytes", b.config.MaxMessageBytes))
			return
		}
		if err != nil {
			writeProblem(writer, http.StatusBadRequest, invalidProblem.code, "the request could not be read")
			return
		}
		var envelope HTTPEnvelope
		if err := framevalue.DecodeValue(body, &envelope, "the request"); err != nil {
			writeProblem(writer, http.StatusBadRequest, invalidProblem.code, err.Error())
			return
		}
		result, err := b.dispatch(request.Context(), token, envelope)
		if err != nil {
			problem, explained := answer(err)
			if !explained {
				b.logFailure(request.Context(), session.realm, envelope.Method, problem, err)
			}
			writeProblem(writer, problem.status, problem.code, problem.message)
			return
		}
		_, _ = writer.Write(wireBytes(result))
	})
}

func (b *Bridge) logFailure(ctx context.Context, realm framehost.RealmID, method string, problem controlProblem, err error) {
	// When a page leaves, net/http cancels its requests without a cause. That is
	// no failure as long as their outcome is known.
	if context.Cause(ctx) == context.Canceled && problem.code != uncertainProblem.code {
		return
	}
	b.config.Host.Log().Log(ctx, problem.level, "request failed", "realm", realm, "method", method, "error", err)
}

const (
	authorizationHeader = "Authorization"
	bearerScheme        = "Bearer "
)

func decodeInput[T any](input jsontext.Value) (T, error) {
	var value T
	if err := framevalue.DecodeValue(input, &value, "the input of the request"); err != nil {
		return value, tell(frame.ErrInvalid, "%v", err)
	}
	return value, nil
}

func writeProblem(writer http.ResponseWriter, status int, code, message string) {
	writer.WriteHeader(status)
	_, _ = writer.Write(wireBytes(HTTPProblem{Code: code, Message: message}))
}
