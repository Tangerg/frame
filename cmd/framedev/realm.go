package main

import (
	"bufio"
	"cmp"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/runtime/browser"
	browserauthor "github.com/Tangerg/frame/runtime/browser/author"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type bootstrap struct {
	browserauthor.Bootstrap
	browserauthor.SourceConfiguration
	ClientPath string `json:"clientPath"`
}

type realmMethod string

const (
	prepareRealm realmMethod = "prepare"
	queryRealm   realmMethod = "query"
	closeRealm   realmMethod = "close"
)

func (realmMethod) JSONSchemaEnum() []string {
	return []string{string(prepareRealm), string(queryRealm), string(closeRealm)}
}

const (
	maximumRealmRequestBytes = 64 << 10
	maximumRealmReplyBytes   = 16 << 20
)

type realmRequest struct {
	ID     uint32      `json:"id"`
	Method realmMethod `json:"method"`
}

type realmLocation struct {
	DocumentInProcess bool `json:"documentInProcess"`
}

type realmReply struct {
	ID     uint32           `json:"id"`
	Result *framevalue.JSON `json:"result,omitempty"`
	Error  string           `json:"error,omitempty"`
}

type realmResult struct {
	data *framevalue.JSON
	err  error
}

type pendingRequest struct {
	method realmMethod
	result chan realmResult
}

type realmExit struct {
	process    *os.ProcessState
	observedAt time.Time
	location   realmLocation
	confirmed  bool
}

type realmClosed struct {
	released   bool
	diagnostic error
}

type realmRefusal struct{ message string }

func (e *realmRefusal) Error() string { return e.message }

type realmProcess struct {
	credentials browser.Credentials
	candidate   candidate
	pid         int
	input       io.WriteCloser
	exited      *operation.Completion[realmExit]
	closing     *operation.Retryable[realmClosed]

	mu       sync.Mutex
	sequence uint32
	pending  map[uint32]pendingRequest
	prepared bool
	output   *operation.Completion[struct{}]
}

func newRealmProcess(candidate candidate, credentials browser.Credentials, input io.WriteCloser, pid int) *realmProcess {
	p := &realmProcess{
		credentials: credentials, candidate: candidate, input: input, pid: pid,
		exited: operation.NewCompletion[realmExit](), output: operation.NewCompletion[struct{}](),
		pending: make(map[uint32]pendingRequest),
	}
	p.closing = operation.NewRetryable(p.finishClose)
	return p
}

func (p *realmProcess) matches(next candidate) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.prepared && !p.exited.Completed() && !p.closing.Started() && !p.output.Completed() &&
		p.candidate.artifact.Release() == next.artifact.Release() && p.candidate.clientDigest == next.clientDigest
}

func startRealm(node, script string, candidate candidate, credentials browser.Credentials, destroyed func() error, diagnostics io.Writer) (*realmProcess, error) {
	command := exec.Command(node, script)
	command.Stderr = diagnostics
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	command.Stdout = writer
	// Only Start closes the child's end of this pipe, so nothing may come between them.
	input, err := command.StdinPipe()
	if err == nil {
		err = command.Start()
	}
	_ = writer.Close()
	if err != nil {
		return nil, errors.Join(err, reader.Close())
	}
	p := newRealmProcess(candidate, credentials, input, command.Process.Pid)
	located := operation.NewCompletion[realmLocation]()
	go p.read(reader, located)
	go func() {
		waitErr := command.Wait()
		location, _ := located.Wait(context.Background())
		var destroyErr error
		if command.ProcessState != nil && location.DocumentInProcess {
			destroyErr = destroyed()
		}
		p.exited.Complete(realmExit{
			process: command.ProcessState, observedAt: time.Now().UTC(), location: location,
			confirmed: command.ProcessState != nil && destroyErr == nil,
		}, errors.Join(waitErr, destroyErr))
	}()
	return p, nil
}

func (p *realmProcess) open(initial bootstrap) error {
	if err := writeRealmRequest(p.input, initial); err != nil {
		return errors.Join(err, p.input.Close())
	}
	return nil
}

func (p *realmProcess) release() frame.ReleaseRef {
	return frame.ReleaseRef{InstallationID: installationID, Release: p.candidate.artifact.Release()}
}

func (p *realmProcess) read(output *os.File, located *operation.Completion[realmLocation]) {
	defer output.Close()
	reader := bufio.NewReader(output)
	var location realmLocation
	data, err := boundedio.ReadLine(reader, maximumRealmReplyBytes)
	if err == nil {
		err = framevalue.DecodeValue(data, &location, "the first line of the Realm program")
	}
	located.Complete(location, err)
	for err == nil {
		data, err = boundedio.ReadLine(reader, maximumRealmReplyBytes)
		if err == nil {
			err = p.deliver(data)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.output.Complete(struct{}{}, err)
	for id, pending := range p.pending {
		pending.result <- realmResult{err: err}
		delete(p.pending, id)
	}
}

func (p *realmProcess) deliver(data []byte) error {
	var reply realmReply
	if err := framevalue.DecodeValue(data, &reply, "an answer of the Realm program"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pending, ok := p.pending[reply.ID]
	if !ok {
		return fmt.Errorf("the Realm program answered the request %d, which is not open", reply.ID)
	}
	needsResult := reply.Error == "" && pending.method != closeRealm
	if needsResult != (reply.Result != nil) {
		return fmt.Errorf("the Realm program answered %q wrongly: an answer has an error or a result, and for %q no result", pending.method, closeRealm)
	}
	if pending.method == prepareRealm && needsResult {
		p.prepared = true
	}
	delete(p.pending, reply.ID)
	result := realmResult{data: reply.Result}
	if reply.Error != "" {
		result.err = &realmRefusal{reply.Error}
	}
	pending.result <- result
	return nil
}

func (p *realmProcess) request(ctx context.Context, method realmMethod) (*framevalue.JSON, error) {
	if err := ctx.Err(); err != nil {
		return nil, frame.ContextError(ctx)
	}
	completion, err := p.send(method)
	if err != nil {
		return nil, err
	}
	result, err := operation.Await(ctx, completion)
	if err != nil {
		return nil, err
	}
	return result.data, result.err
}

func (p *realmProcess) send(method realmMethod) (<-chan realmResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if method != closeRealm && (p.closing.Started() || method == queryRealm && !p.prepared) {
		return nil, errors.New("the Realm is closing or not ready yet")
	}
	if p.output.Completed() {
		_, err := p.output.Wait(context.Background())
		return nil, err
	}
	if method != closeRealm && len(p.pending) != 0 {
		return nil, errors.New("another query is still running")
	}
	p.sequence++
	id := p.sequence
	completion := make(chan realmResult, 1)
	p.pending[id] = pendingRequest{method: method, result: completion}
	if err := writeRealmRequest(p.input, realmRequest{ID: id, Method: method}); err != nil {
		delete(p.pending, id)
		return nil, err
	}
	return completion, nil
}

func writeRealmRequest(output io.Writer, request any) error {
	data, err := jsonv1.Marshal(request)
	if err != nil {
		return err
	}
	if len(data)+1 > maximumRealmRequestBytes {
		return fmt.Errorf("a request to the Realm program has %d bytes; the limit is %d", len(data)+1, maximumRealmRequestBytes)
	}
	_, err = output.Write(append(data, '\n'))
	return err
}

func (p *realmProcess) close(ctx context.Context) (bool, error) {
	closed, err := p.closing.Attempt().Wait(ctx)
	return closed.released, cmp.Or(err, closed.diagnostic)
}

func (p *realmProcess) finishClose() (realmClosed, error) {
	var requestErr, inputErr error
	if !p.documentExited() {
		_, requestErr = p.request(context.Background(), closeRealm)
		if _, refused := errors.AsType[*realmRefusal](requestErr); refused {
			return realmClosed{}, fmt.Errorf("the Realm program could not close the Realm: %w", requestErr)
		}
		inputErr = p.input.Close()
		if errors.Is(inputErr, os.ErrClosed) {
			inputErr = nil
		}
		<-p.output.Done()
	}
	exit, exitErr := p.exited.Wait(context.Background())
	return realmClosed{
		released:   exit.confirmed && (requestErr == nil || exit.location.DocumentInProcess),
		diagnostic: errors.Join(requestErr, inputErr, exitErr),
	}, nil
}

func (p *realmProcess) documentExited() bool {
	if !p.exited.Completed() {
		return false
	}
	exit, _ := p.exited.Wait(context.Background())
	return exit.location.DocumentInProcess
}
