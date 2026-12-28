package runner

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const maxControlBytes = 4 << 20

type controlParameters interface{ Validate() error }

type controlResult interface {
	comparable
	validate() error
}

type controlMethod[P controlParameters, R controlResult] struct {
	name   string
	answer func(*Server, context.Context, *servedConnection, P)
}

var (
	identityMethod = requestMethod("identity", func(s *Server, ctx context.Context, _ noParameters) (runnerID, error) {
		id, err := s.Identity(ctx)
		return runnerID(id), err
	})
	fenceMethod = acknowledgement("fence", func(s *Server, ctx context.Context, request fenceRequest) error {
		return s.Fence(ctx, request.Epoch)
	})
	proveAbsentMethod     = requestMethod("prove_absent", (*Server).ProveAbsent)
	acknowledgeExitMethod = acknowledgement("acknowledge_exit", (*Server).AcknowledgeExit)
	launchMethod          = requestMethod("launch", (*Server).Launch)
	inspectMethod         = requestMethod("inspect", (*Server).Inspect)
	closeMethod           = requestMethod("close", (*Server).CloseAttempt)
	attachControlMethod   = controlMethod[AttemptRef, accepted]{"attach_control", (*Server).serveAttachmentControl}
	attachStreamMethod    = controlMethod[AttemptRef, accepted]{"attach_stream", (*Server).serveAttachmentStream}
)

var servedMethods = []interface {
	operation() string
	serve(*Server, context.Context, *servedConnection, jsontext.Value)
}{
	identityMethod, fenceMethod, proveAbsentMethod, acknowledgeExitMethod, launchMethod, inspectMethod, closeMethod,
	attachControlMethod, attachStreamMethod,
}

func requestMethod[P controlParameters, R controlResult](name string, call func(*Server, context.Context, P) (R, error)) controlMethod[P, R] {
	return controlMethod[P, R]{name, func(s *Server, ctx context.Context, connection *servedConnection, params P) {
		result, err := call(s, ctx, params)
		_ = reply(connection, result, err)
	}}
}

func acknowledgement[P controlParameters](name string, call func(*Server, context.Context, P) error) controlMethod[P, accepted] {
	return requestMethod(name, func(s *Server, ctx context.Context, params P) (accepted, error) {
		err := call(s, ctx, params)
		return err == nil, err
	})
}

func (m controlMethod[P, R]) operation() string { return m.name }

func (m controlMethod[P, R]) serve(s *Server, ctx context.Context, connection *servedConnection, data jsontext.Value) {
	params, err := decodeControl[P](data)
	if err != nil {
		connection.refuse(err)
		return
	}
	m.answer(s, ctx, connection, params)
}

func (m controlMethod[P, R]) encode(params P) ([]byte, error) {
	if err := params.Validate(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(controlRequest[P]{Operation: m.name, Params: params})
	if err != nil {
		return nil, err
	}
	if len(data)+1 > maxControlBytes {
		return nil, fmt.Errorf("%w: a runner request can have %d bytes", frame.ErrCapacity, maxControlBytes)
	}
	return append(data, '\n'), nil
}

type controlRequest[P any] struct {
	Operation string `json:"operation"`
	Params    P      `json:"params"`
}

type noParameters struct{}

func (noParameters) Validate() error { return nil }

type fenceRequest struct {
	Epoch uint64 `json:"epoch"`
}

func (r fenceRequest) Validate() error {
	if r.Epoch == 0 {
		return fmt.Errorf("%w: the first epoch is 1", frame.ErrInvalid)
	}
	return nil
}

type controlReply[R any] struct {
	Result R              `json:"result,omitzero"`
	Error  controlFailure `json:"error,omitzero"`
}

func decodeReply[R controlResult](line []byte) (R, error) {
	var nothing R
	reply, err := decodeControl[controlReply[R]](line)
	if err != nil {
		return nothing, err
	}
	var failure error
	if reply.Error != (controlFailure{}) {
		failure = reply.Error
	}
	if failure != nil && reply.Result == nothing {
		return nothing, failure
	}
	if err := reply.Result.validate(); err != nil {
		return nothing, err
	}
	return reply.Result, failure
}

type runnerID string

func (id runnerID) validate() error { return frame.ValidateName("runner ID", string(id)) }

type accepted bool

func (a accepted) validate() error {
	if !a {
		return fmt.Errorf("%w: the answer must be true", frame.ErrInvalid)
	}
	return nil
}

// controlFailure is an error on the wire: its text for people, and a code for
// errors.Is.
type controlFailure struct {
	Code    failureCode `json:"code"`
	Message string      `json:"message"`
}

func (f controlFailure) Error() string { return f.Message }

func (f controlFailure) Unwrap() error {
	for _, category := range failureCategories {
		if category.code == f.Code {
			return category.err
		}
	}
	return nil
}

type failureCode string

const unclassifiedFailure failureCode = "failed"

var failureCategories = []struct {
	code failureCode
	err  error
}{
	{"unknown", ErrUnknown}, {"conflict", ErrConflict}, {"fenced", ErrFenced}, {"attached", ErrAttached},
	{"not_found", ErrNotFound}, {"unavailable", frame.ErrProcessUnavailable}, {"closed", frame.ErrClosed}, {"capacity", frame.ErrCapacity}, {"invalid", frame.ErrInvalid},
}

func (failureCode) JSONSchemaEnum() []string {
	codes := []string{string(unclassifiedFailure)}
	for _, category := range failureCategories {
		codes = append(codes, string(category.code))
	}
	return codes
}

func describeFailure(err error) controlFailure {
	if err == nil {
		return controlFailure{}
	}
	for _, category := range failureCategories {
		if errors.Is(err, category.err) {
			return controlFailure{category.code, err.Error()}
		}
	}
	return controlFailure{unclassifiedFailure, err.Error()}
}

func decodeControl[T any](data []byte) (T, error) {
	var decoded T
	if err := framevalue.DecodeValue(data, &decoded, "runner control"); err != nil {
		return decoded, errors.Join(frame.ErrInvalid, err)
	}
	return decoded, nil
}

type controlConnection struct {
	net.Conn
	reader *bufio.Reader
}

func newControlConnection(connection net.Conn) controlConnection {
	return controlConnection{connection, bufio.NewReader(connection)}
}

func (c controlConnection) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c controlConnection) readLine() ([]byte, error) {
	return boundedio.ReadLine(c.reader, maxControlBytes)
}
