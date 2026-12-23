package runner

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// maxControlBytes bounds one line of the protocol, including its line feed.
const maxControlBytes = 4 << 20

// controlParameters are validated before a client dispatches them. The Server's
// own operations validate what arrives.
type controlParameters interface{ Validate() error }

// controlResult reports nothing while it is zero, which only a failure may do.
type controlResult interface {
	comparable
	validate() error
}

// controlMethod is one operation of the control protocol. The client that calls
// it and the Server that answers it read the same declaration.
type controlMethod[P controlParameters, R controlResult] struct {
	name string
	// answer replies on the connection, which an attachment then keeps.
	answer func(*Server, context.Context, *servedConnection, P)
}

var (
	identityMethod = requestMethod("identity", func(s *Server, ctx context.Context, _ noParameters) (Identity, error) {
		return s.Identity(ctx)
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

// servedMethods is every operation that a Server answers.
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
		return nil, frame.ErrCapacity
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
		return frame.ErrInvalid
	}
	return nil
}

type controlReply[R any] struct {
	Result R              `json:"result,omitzero"`
	Error  controlFailure `json:"error,omitzero"`
}

// decodeReply admits a result beside a failure, because a close that failed
// still reports the state of its attempt.
func decodeReply[R controlResult](line []byte) (R, error) {
	var nothing R
	reply, err := decodeControl[controlReply[R]](line)
	if err != nil {
		return nothing, err
	}
	failure := reply.Error.cause()
	if failure != nil && reply.Result == nothing {
		return nothing, failure
	}
	if err := reply.Result.validate(); err != nil {
		return nothing, err
	}
	return reply.Result, failure
}

// accepted is the result of an operation that only succeeds or fails.
type accepted bool

func (a accepted) validate() error {
	if !a {
		return frame.ErrInvalid
	}
	return nil
}

// controlFailure is the category of a failure. Its detail stays with the runner.
type controlFailure string

const unclassifiedFailure controlFailure = "failed"

var failureCategories = []struct {
	code controlFailure
	err  error
}{
	{"unknown", ErrUnknown}, {"conflict", ErrConflict}, {"fenced", ErrFenced}, {"attached", ErrAttached},
	{"not_found", ErrNotFound}, {"unavailable", frame.ErrProcessUnavailable}, {"closed", frame.ErrClosed}, {"capacity", frame.ErrCapacity}, {"invalid", frame.ErrInvalid},
}

func (controlFailure) JSONSchemaEnum() []string {
	codes := []string{string(unclassifiedFailure)}
	for _, category := range failureCategories {
		codes = append(codes, string(category.code))
	}
	return codes
}

func classifyFailure(err error) controlFailure {
	if err == nil {
		return ""
	}
	for _, category := range failureCategories {
		if errors.Is(err, category.err) {
			return category.code
		}
	}
	return unclassifiedFailure
}

func (f controlFailure) cause() error {
	if f == "" {
		return nil
	}
	for _, category := range failureCategories {
		if category.code == f {
			return category.err
		}
	}
	return errors.New("runner: control request failed")
}

func decodeControl[T any](data []byte) (T, error) {
	var decoded T
	if err := value.DecodeValue(data, &decoded, "runner control"); err != nil {
		return decoded, errors.Join(frame.ErrInvalid, err)
	}
	return decoded, nil
}

// controlConnection carries one request line and one reply line. Bytes that
// arrived behind a line belong to the attachment that it opened.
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
