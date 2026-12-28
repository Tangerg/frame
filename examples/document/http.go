package document

import (
	"context"
	"crypto/subtle"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type HTTPConfig struct {
	ApplicationToken string
	WebDirectory     string
}

// A JavaScript number cannot represent every 64-bit identity.
type SubmissionView struct {
	Store    string `json:"store"`
	Owner    string `json:"owner"`
	Sequence string `json:"sequence"`
}

type PublicationView struct {
	PublicationReceipt
	Path     string `json:"path"`
	Filename string `json:"filename"`
}

type TaskResultView struct {
	Converted   Converted        `json:"converted"`
	Diagnostics []Diagnostic     `json:"diagnostics"`
	Publication *PublicationView `json:"publication,omitempty"`
}

type TaskView struct {
	ID         string                    `json:"id"`
	Source     DocumentRef               `json:"source"`
	Binding    framehost.BindingSnapshot `json:"binding"`
	State      TaskState                 `json:"state"`
	RunStatus  TaskRunStatus             `json:"runStatus,omitempty"`
	RunEpoch   string                    `json:"runEpoch"`
	Submission SubmissionView            `json:"submission"`
	Result     *TaskResultView           `json:"result,omitempty"`
	Failure    string                    `json:"failure,omitempty"`
}

func view(task Task) TaskView {
	projected := TaskView{
		ID: task.Definition.ID, Source: task.Definition.Source, Binding: task.Definition.Binding,
		State: task.State, RunStatus: task.RunStatus, RunEpoch: strconv.FormatUint(task.RunEpoch, 10), Failure: task.Failure,
		Submission: SubmissionView{Store: task.Submission.Store, Owner: task.Submission.Owner, Sequence: strconv.FormatUint(task.Submission.Sequence, 10)},
	}
	if task.Result == nil {
		return projected
	}
	projected.Result = &TaskResultView{Converted: task.Result.Converted, Diagnostics: task.Result.Diagnostics}
	if receipt, published := task.publishedReceipt(); published {
		query := url.Values{"id": {projected.ID}}
		projected.Result.Publication = &PublicationView{
			PublicationReceipt: receipt,
			Path:               publicationPath + "?" + query.Encode(),
			Filename:           publicationFilename,
		}
	}
	return projected
}

const (
	minApplicationTokenBytes = 32
	maxRequestBytes          = 64 << 10
	publicationPath          = "/api/publication"
	publicationFilename      = "document.html"
)

func (a App) servePublication(writer http.ResponseWriter, request *http.Request) {
	var input TaskRequest
	if err := decodeQuery(request, &input); err != nil {
		a.writeFailure(writer, request, nil, err)
		return
	}
	data, err := a.readPublication(request.Context(), input.ID)
	if err != nil {
		a.writeFailure(writer, request, nil, err)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": publicationFilename}))
	writer.Header().Set("Content-Length", strconv.Itoa(len(data)))
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = writer.Write(data)
}

func (a App) Handler(config HTTPConfig) (http.Handler, error) {
	if len(config.ApplicationToken) < minApplicationTokenBytes {
		return nil, fmt.Errorf("document: HTTPConfig.ApplicationToken needs at least %d bytes", minApplicationTokenBytes)
	}
	mux := http.NewServeMux()
	mux.Handle("/frame/control", a.bridge.Handler())
	mux.HandleFunc(http.MethodGet+" "+artifactPathPrefix, func(writer http.ResponseWriter, request *http.Request) {
		data, kind, err := a.artifact(request.Context(), strings.TrimPrefix(request.URL.Path, artifactPathPrefix))
		if err != nil {
			a.writeFailure(writer, request, nil, err)
			return
		}
		writer.Header().Set("Content-Type", kind)
		writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = writer.Write(data)
	})
	api := http.NewServeMux()
	for _, operation := range applicationOperations() {
		api.HandleFunc(operation.contract.Method+" "+operation.contract.Path, func(writer http.ResponseWriter, request *http.Request) {
			operation.serve(a, writer, request)
		})
	}
	api.HandleFunc(http.MethodGet+" "+publicationPath, a.servePublication)
	mux.Handle("/api/", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		scheme, received, ok := strings.Cut(request.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(received), []byte(config.ApplicationToken)) != 1 {
			writer.Header().Set("WWW-Authenticate", "Bearer")
			a.writeFailure(writer, request, nil, errAuthentication)
			return
		}
		api.ServeHTTP(writer, request)
	}))
	if config.WebDirectory != "" {
		mux.Handle("/", http.FileServerFS(os.DirFS(config.WebDirectory)))
	}
	return mux, nil
}

func decodeRequest(writer http.ResponseWriter, request *http.Request, target any) error {
	data, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maxRequestBytes))
	if _, exceeded := errors.AsType[*http.MaxBytesError](err); exceeded {
		return fmt.Errorf("%w: the request has more than %d bytes", frame.ErrCapacity, maxRequestBytes)
	}
	if err != nil {
		return fmt.Errorf("%w: the request could not be read: %w", frame.ErrInvalid, err)
	}
	if err := framevalue.DecodeValue(data, target, "the request"); err != nil {
		return fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return nil
}

func decodeQuery(request *http.Request, target any) error {
	if len(request.URL.RawQuery) > maxRequestBytes {
		return fmt.Errorf("%w: the query has more than %d bytes", frame.ErrCapacity, maxRequestBytes)
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	members := make(map[string]string, len(query))
	for name, values := range query {
		if len(values) != 1 {
			return fmt.Errorf("%w: the query has %q more than once", frame.ErrInvalid, name)
		}
		members[name] = values[0]
	}
	data, err := json.Marshal(members)
	if err == nil {
		err = framevalue.DecodeValue(data, target, "the query")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return nil
}

var errAuthentication = errors.New("document: the application token is missing or wrong")

type FailureCode string

const (
	FailureUnauthenticated   FailureCode = "unauthenticated"
	FailureNotFound          FailureCode = "not_found"
	FailureCapacity          FailureCode = "capacity"
	FailureInvalidRequest    FailureCode = "invalid_request"
	FailureFenced            FailureCode = "fenced"
	FailurePreviewUnreleased FailureCode = "preview_unreleased"
	FailureRestartRequired   FailureCode = "restart_required"
	FailureConflict          FailureCode = "conflict"
	FailureRequestEnded      FailureCode = "request_ended"
	FailureInternal          FailureCode = "internal"
)

func (FailureCode) JSONSchemaEnum() []string {
	return []string{
		string(FailureUnauthenticated), string(FailureNotFound), string(FailureCapacity), string(FailureInvalidRequest),
		string(FailureFenced), string(FailurePreviewUnreleased), string(FailureRestartRequired), string(FailureConflict),
		string(FailureRequestEnded), string(FailureInternal),
	}
}

type APIFailure struct {
	Code    FailureCode `json:"code"`
	Message string      `json:"error"`
	Task    *TaskView   `json:"task,omitempty"`
}

var conflicts = []error{
	ErrIDTaken, ErrTaskRunning, ErrTaskFinished, ErrTaskOutcomeUnknown, ErrSourceChanged, ErrPublicationRefused, ErrConverterUpdating,
	sqlite.ErrConflict, framehost.ErrInUse, framehost.ErrStaleBinding, framehost.ErrUnavailable,
}

func (a App) describe(ctx context.Context, err error) (int, APIFailure) {
	switch {
	case errors.Is(err, errAuthentication):
		return http.StatusUnauthorized, APIFailure{Code: FailureUnauthenticated, Message: "The application token is missing or wrong."}
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, fs.ErrNotExist):
		return http.StatusNotFound, APIFailure{Code: FailureNotFound, Message: "Not found. Check the ID and the document path."}
	case errors.Is(err, frame.ErrCapacity):
		return http.StatusRequestEntityTooLarge, APIFailure{Code: FailureCapacity, Message: "The request or the document is too large, or the server is at its limit."}
	case errors.Is(err, frame.ErrInvalid):
		return http.StatusBadRequest, APIFailure{Code: FailureInvalidRequest, Message: "The request is invalid. Check the ID and the document path."}
	case errors.Is(err, framehost.ErrFenced):
		return http.StatusForbidden, APIFailure{Code: FailureFenced, Message: "This page has lost its access. Release the preview and reload the page."}
	case errors.Is(err, framehost.ErrRecoveryRequired), errors.Is(err, sqlite.ErrIndeterminate):
		if _, waiting := a.taskScope(); waiting != nil {
			return http.StatusServiceUnavailable, APIFailure{Code: FailurePreviewUnreleased, Message: "The server was restarted, and a page has not released its preview since. Release it there. If that page is gone, choose Other pages are closed."}
		}
		return http.StatusServiceUnavailable, APIFailure{Code: FailureRestartRequired, Message: "The server does not know whether its last change was stored. Restart the server."}
	case slices.ContainsFunc(conflicts, func(conflict error) bool { return errors.Is(err, conflict) }):
		return http.StatusConflict, APIFailure{Code: FailureConflict, Message: frame.Diagnostic(err)}
	case errors.Is(err, context.Cause(ctx)):
		return http.StatusServiceUnavailable, APIFailure{Code: FailureRequestEnded, Message: "The server ended the request before it finished."}
	default:
		return http.StatusInternalServerError, APIFailure{Code: FailureInternal, Message: "The server could not complete the request. Its log shows the reason."}
	}
}

func (a App) writeFailure(writer http.ResponseWriter, request *http.Request, output any, err error) {
	status, failure := a.describe(request.Context(), err)
	if failure.Code == FailureInternal || failure.Code == FailureRestartRequired {
		a.host.Log().ErrorContext(request.Context(), "request failed", "method", request.Method, "path", request.URL.Path, "error", err)
	}
	if task, ok := output.(TaskView); ok && task.ID != "" {
		failure.Task = &task
	}
	writeResponse(writer, status, failure)
}

func writeResponse(writer http.ResponseWriter, status int, output any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.MarshalWrite(writer, output)
}
