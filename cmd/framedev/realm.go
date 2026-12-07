package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	browserauthor "github.com/Tangerg/frame/sdk/go/browser/author"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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

// The trusted launcher identifies the document location before running author code.
type realmLocation struct {
	DocumentInProcess bool `json:"documentInProcess"`
}

type realmReply struct {
	ID     uint32      `json:"id"`
	Method realmMethod `json:"method"`
	Result *value.JSON `json:"result,omitempty"`
	Error  string      `json:"error,omitempty"`
}

type realmResult struct {
	data *value.JSON
	err  error
}
type pendingRequest struct {
	method realmMethod
	result chan realmResult
}
type realmClose struct {
	done     chan struct{}
	released bool
	err      error
}

type realmRefusal struct{ message string }

func (e *realmRefusal) Error() string { return e.message }

// The coordinator can host the document itself or control it in another process.
type realmProcess struct {
	credentials  browser.Credentials
	candidate    candidate
	pid          int
	input        io.WriteCloser
	mu           sync.Mutex
	sequence     uint32
	pending      map[uint32]pendingRequest
	readError    error
	closing      *realmClose
	prepared     bool
	located      chan struct{}
	location     realmLocation
	waited       chan struct{}
	waitError    error
	destroyError error
	process      *os.ProcessState
	waitedAt     time.Time
	readDone     chan struct{}
}

func (p *realmProcess) matches(next candidate) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.waited:
		return false
	default:
		return p.prepared && p.closing == nil && p.readError == nil &&
			p.candidate.artifact.Release() == next.artifact.Release() && p.candidate.clientDigest == next.clientDigest
	}
}

func startRealm(node, script string, candidate candidate, credentials browser.Credentials, destroyed func(context.Context) error, diagnostics io.Writer) (*realmProcess, error) {
	command := exec.Command(node, script)
	command.Stderr = diagnostics
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	command.Stdout = writer
	if err := command.Start(); err != nil {
		_ = input.Close()
		_ = reader.Close()
		_ = writer.Close()
		return nil, err
	}
	_ = writer.Close()
	p := &realmProcess{
		credentials: credentials, candidate: candidate, input: input, pid: command.Process.Pid,
		pending: make(map[uint32]pendingRequest), located: make(chan struct{}), waited: make(chan struct{}), readDone: make(chan struct{}),
	}
	go func() {
		p.waitError = command.Wait()
		p.process = command.ProcessState
		<-p.located
		if p.process != nil && p.location.DocumentInProcess {
			p.destroyError = destroyed(context.Background())
		}
		p.waitedAt = time.Now().UTC()
		close(p.waited)
	}()
	go p.read(reader)
	return p, nil
}

func (p *realmProcess) open(initial bootstrap) error {
	if err := writeRealmRequest(p.input, initial); err != nil {
		return errors.Join(err, p.input.Close())
	}
	return nil
}

func (p *realmProcess) release() framehost.ReleaseRef {
	return framehost.ReleaseRef{InstallationID: installationID, Release: p.candidate.artifact.Release()}
}

func (p *realmProcess) read(output *os.File) {
	defer close(p.readDone)
	defer output.Close()
	reader := bufio.NewReader(output)
	data, err := boundedio.ReadLine(reader, maximumRealmReplyBytes)
	if err == nil {
		err = value.DecodeValue(data, &p.location, "development document location")
	}
	close(p.located)
	for err == nil {
		data, err = boundedio.ReadLine(reader, maximumRealmReplyBytes)
		if err == nil {
			err = p.deliver(data)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.readError = err
	for id, pending := range p.pending {
		pending.result <- realmResult{err: err}
		delete(p.pending, id)
	}
}

func (p *realmProcess) deliver(data []byte) error {
	var reply realmReply
	if err := value.DecodeValue(data, &reply, "development Realm reply"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pending, ok := p.pending[reply.ID]
	if !ok || pending.method != reply.Method {
		return errors.New("development Realm replied to another request")
	}
	needsResult := reply.Error == "" && reply.Method != closeRealm
	if needsResult != (reply.Result != nil) {
		return errors.New("development Realm reply has an invalid result shape")
	}
	if reply.Method == prepareRealm && needsResult {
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

func (p *realmProcess) request(ctx context.Context, method realmMethod) (*value.JSON, error) {
	if err := ctx.Err(); err != nil {
		return nil, frame.ContextError(ctx)
	}
	completion, err := p.send(method)
	if err != nil {
		return nil, err
	}
	result, err := frame.AwaitCompletion(ctx, completion)
	if err != nil {
		return nil, err
	}
	return result.data, result.err
}

func (p *realmProcess) send(method realmMethod) (<-chan realmResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if method != closeRealm && (p.closing != nil || method == queryRealm && !p.prepared) {
		return nil, errors.New("development Realm is not callable")
	}
	if p.readError != nil {
		return nil, p.readError
	}
	if method != closeRealm && len(p.pending) != 0 {
		return nil, errors.New("development query already in progress")
	}
	if p.sequence == ^uint32(0) {
		return nil, errors.New("development Realm exhausted its request identities")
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
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if len(data)+1 > maximumRealmRequestBytes {
		return errors.New("development Realm request exceeds its byte budget")
	}
	_, err = output.Write(append(data, '\n'))
	return err
}

func (p *realmProcess) documentExited() bool {
	select {
	case <-p.waited:
		return p.location.DocumentInProcess
	default:
		return false
	}
}

func (p *realmProcess) close(ctx context.Context) (bool, error) {
	p.mu.Lock()
	closing := p.closing
	documentExited := p.documentExited()
	if closing != nil {
		select {
		case <-closing.done:
			// An actual document exit can settle a request the Runtime refused.
			if _, refused := errors.AsType[*realmRefusal](closing.err); refused && (documentExited || p.readError == nil) {
				closing = nil
			}
		default:
		}
	}
	if closing == nil {
		closing = &realmClose{done: make(chan struct{})}
		p.closing = closing
		if documentExited {
			p.finishClose(closing, true)
		} else {
			go p.finishClose(closing, false)
		}
	}
	p.mu.Unlock()
	if _, err := frame.AwaitCompletion(ctx, closing.done); err != nil {
		return false, err
	}
	return closing.released, closing.err
}

func (p *realmProcess) finishClose(closing *realmClose, documentExited bool) {
	defer close(closing.done)
	var requestErr, inputErr error
	if !documentExited {
		_, requestErr = p.request(context.Background(), closeRealm)
		if _, refused := errors.AsType[*realmRefusal](requestErr); refused {
			closing.err = fmt.Errorf("original Realm cleanup: %w", requestErr)
			return
		}
		inputErr = p.input.Close()
		if errors.Is(inputErr, os.ErrClosed) {
			inputErr = nil
		}
		<-p.waited
		<-p.readDone
	}
	closing.released = p.process != nil && p.destroyError == nil && (requestErr == nil || p.location.DocumentInProcess)
	closing.err = errors.Join(requestErr, inputErr, p.waitError, p.destroyError)
}
