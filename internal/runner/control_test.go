package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func controlLaunchFixture(t *testing.T, arg string) LaunchRequest {
	t.Helper()
	return LaunchRequest{
		AttemptRef: AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"},
		Command:    filepath.Join(t.TempDir(), "program"), ExecutableDigest: framevalue.Hash(nil), Configuration: framevalue.Hash(nil),
		Args: []string{arg}, Env: []string{"SystemRoot=C:\\Windows"},
	}
}

func encoded[P controlParameters, R controlResult](t *testing.T, method controlMethod[P, R], params P) []byte {
	t.Helper()
	request, err := method.encode(params)
	testcheck.NoError(t, err)
	return request
}

func TestControlRequestLimitIncludesLineFeed(t *testing.T) {
	request := controlLaunchFixture(t, "")
	request.Args[0] += strings.Repeat("x", maxControlBytes-len(encoded(t, launchMethod, request)))
	largest := encoded(t, launchMethod, request)
	line, err := controlConnection{reader: bufio.NewReader(bytes.NewReader(largest))}.readLine()
	if err != nil || len(line) != maxControlBytes {
		t.Fatalf("accepted wire size %d: %v", len(line), err)
	}
	request.Args[0] += "x"
	_, err = launchMethod.encode(request)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized request")
}

func TestControlReaderRefusesAnImpossibleLineBeforeTheNextRead(t *testing.T) {
	nextRead := errors.New("unexpected read beyond the control limit")
	input := io.MultiReader(strings.NewReader(strings.Repeat("x", maxControlBytes)), iotest.ErrReader(nextRead))
	_, err := controlConnection{reader: bufio.NewReader(input)}.readLine()
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "full control line without space for its terminator")
}

func TestInadmissibleRequestsAreNotDispatched(t *testing.T) {
	directory := listenerDirectory(t)
	dialed, err := NewClient(filepath.Join(directory, "missing.sock"))
	testcheck.NoError(t, err)
	daemon, err := NewDaemon(DaemonConfig{Executable: filepath.Join(directory, "missing-runner"), Directory: directory, StartTimeout: time.Second})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		testcheck.Check(t, daemon.Close(ctx))
	})
	ref := AttemptRef{AttemptID: "attempt", RunnerID: "runner"}
	running := ExitReceipt{AttemptRef: AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}, State: Running, ProofID: "proof"}
	oversized := controlLaunchFixture(t, strings.Repeat("x", maxControlBytes))
	for _, endpoint := range []struct {
		name   string
		client *Client
	}{{"dialed", dialed}, {"daemon", daemon.Client()}} {
		client := endpoint.client
		for _, operation := range []struct {
			name    string
			refusal error
			call    func(context.Context) error
		}{
			{"fence", frame.ErrInvalid, func(ctx context.Context) error { return client.Fence(ctx, 0) }},
			{"inspect", frame.ErrInvalid, func(ctx context.Context) error { _, err := client.Inspect(ctx, ref); return err }},
			{"close", frame.ErrInvalid, func(ctx context.Context) error { _, err := client.CloseAttempt(ctx, ref); return err }},
			{"absence", frame.ErrInvalid, func(ctx context.Context) error { _, err := client.ProveAbsent(ctx, ref); return err }},
			{"attach", frame.ErrInvalid, func(ctx context.Context) error { _, err := client.Attach(ctx, ref); return err }},
			{"acknowledge", frame.ErrInvalid, func(ctx context.Context) error { return client.AcknowledgeExit(ctx, running) }},
			{"launch", frame.ErrInvalid, func(ctx context.Context) error {
				_, err := client.Launch(ctx, LaunchRequest{AttemptRef: ref})
				return err
			}},
			{"oversized launch", frame.ErrCapacity, func(ctx context.Context) error { _, err := client.Launch(ctx, oversized); return err }},
		} {
			t.Run(endpoint.name+"/"+operation.name, func(t *testing.T) {
				err := operation.call(t.Context())
				testcheck.ErrorIs(t, err, operation.refusal, "local refusal")
				testcheck.ErrorIs(t, err, ErrNotDispatched, "refused request")
			})
		}
	}
}

func handled(t *testing.T, server *Server, line []byte) string {
	t.Helper()
	host, endpoint := net.Pipe()
	defer host.Close()
	go func() {
		defer endpoint.Close()
		server.handle(t.Context(), endpoint, func() {})
	}()
	answer, err := newControlConnection(host).exchange(t.Context(), line)
	testcheck.NoError(t, err)
	return strings.TrimSuffix(string(answer), "\n")
}

func answeredCode(t *testing.T, server *Server, line []byte) failureCode {
	t.Helper()
	answer, err := decodeControl[controlReply[accepted]]([]byte(handled(t, server, line)))
	testcheck.NoError(t, err)
	testcheck.Equal(t, answer.Error.Message == "", answer.Error.Code == "", "a refusal must explain itself")
	return answer.Error.Code
}

func TestServerRefusesRequestsThatNameNoExactOperation(t *testing.T) {
	server := openListenerServer(t, listenerDirectory(t))
	const fenced = `"attemptId":"attempt","epoch":0,"runnerId":"runner"`
	for _, line := range []string{
		`null`, `{}`, `{"operation":"identity"}`, `{"operation":"identity","params":null}`,
		`{"operation":null,"params":{}}`, `{"operation":"future","params":{}}`,
		`{"operation":"identity","params":{},"launch":{}}`,
		`{"operation":"identity","params":{"launch":{}}}`,
		`{"operation":"fence","params":{"epoch":0}}`,
		`{"operation":"inspect","params":{` + fenced + `}}`,
		`{"operation":"close","params":{` + fenced + `}}`,
		`{"operation":"prove_absent","params":{` + fenced + `}}`,
		`{"operation":"attach_control","params":{` + fenced + `}}`,
		`{"operation":"attach_stream","params":{` + fenced + `}}`,
		`{"operation":"acknowledge_exit","params":{` + fenced + `,"state":"not_created","proofId":"proof"}}`,
	} {
		testcheck.Equal(t, answeredCode(t, server, []byte(line+"\n")), "invalid", line)
	}
}

func TestServerRequiresEveryParameterMember(t *testing.T) {
	server := openListenerServer(t, listenerDirectory(t))
	ref := AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}
	attempt := []string{"attemptId", "epoch", "runnerId"}
	for _, test := range []struct {
		request  []byte
		answer   failureCode
		required []string
	}{
		{encoded(t, fenceMethod, fenceRequest{Epoch: 1}), "", []string{"epoch"}},
		{encoded(t, inspectMethod, ref), "not_found", attempt},
		{encoded(t, acknowledgeExitMethod, ExitReceipt{AttemptRef: ref, ProofID: "proof", State: NotCreated}), "not_found", append(attempt, "proofId", "state")},
		{encoded(t, launchMethod, controlLaunchFixture(t, "")), "fenced", append(attempt, "command", "executableDigest", "env", "configuration")},
	} {
		testcheck.Equal(t, answeredCode(t, server, test.request), test.answer, "exact request")
		envelope, err := decodeControl[controlRequest[map[string]jsontext.Value]](test.request)
		testcheck.NoError(t, err)
		for _, params := range incompleteMembers(envelope.Params, append(test.required, "foreign")) {
			line, err := json.Marshal(controlRequest[map[string]jsontext.Value]{Operation: envelope.Operation, Params: params})
			testcheck.NoError(t, err)
			testcheck.Equal(t, answeredCode(t, server, append(line, '\n')), "invalid", string(line))
		}
	}
}

func incompleteMembers(object map[string]jsontext.Value, names []string) []map[string]jsontext.Value {
	var incomplete []map[string]jsontext.Value
	for _, name := range names {
		if _, declared := object[name]; declared {
			missing := maps.Clone(object)
			delete(missing, name)
			incomplete = append(incomplete, missing)
		}
		null := maps.Clone(object)
		null[name] = jsontext.Value("null")
		incomplete = append(incomplete, null)
	}
	return incomplete
}

func assertInvalidReplies[R controlResult](t *testing.T, lines ...string) {
	t.Helper()
	const failure = `"error":{"code":"unknown","message":"lost"}`
	for _, line := range append(lines, `null`, `{}`, `{"result":null}`, `{"error":null}`, `{"error":{}}`, `{"error":{"code":"unknown"}}`, `{"error":{"message":"lost"}}`,
		`{"error":{"code":"unrecognized","message":"lost"}}`, `{"result":null,`+failure+`}`, `{`+failure+`,"identity":{}}`) {
		if result, err := decodeReply[R]([]byte(line)); !errors.Is(err, frame.ErrInvalid) || result != *new(R) {
			t.Errorf("%T admitted %s: %+v %v", result, line, result, err)
		}
	}
}

func TestClientAdmitsOnlyTheResultOfItsOperation(t *testing.T) {
	const attempt = `"attemptId":"attempt","epoch":1,"runnerId":"runner"`
	assertInvalidReplies[accepted](t, `{"result":"runner"}`, `{"result":false}`, `{"result":true,"error":null}`)
	assertInvalidReplies[runnerID](t, `{"result":true}`, `{"result":""}`)
	assertInvalidReplies[AbsenceProof](t, `{"result":true}`, `{"result":{`+attempt+`,"fenceEpoch":1}}`)
	assertInvalidReplies[Observation](t, `{"result":true}`,
		`{"result":{`+attempt+`,"state":"future"}}`,
		`{"result":{`+attempt+`,"state":"exited","proofId":"proof"}}`,
		`{"result":{`+attempt+`,"state":"not_created","pid":1,"proofId":"proof"}}`,
		`{"result":{`+attempt+`,"state":"running","pid":1,"proofId":"proof"}}`,
	)
	refused, err := decodeReply[Observation]([]byte(`{"result":{` + attempt + `,"state":"not_created","proofId":"proof"},"error":{"code":"capacity","message":"two processes run"}}`))
	if !errors.Is(err, frame.ErrCapacity) || err.Error() != "two processes run" || refused.State != NotCreated {
		t.Fatalf("refusal lost its original observation: %+v %v", refused, err)
	}
}

func assertCompleteResult[R controlResult](t *testing.T, result R, required ...string) {
	t.Helper()
	line, err := json.Marshal(controlReply[R]{Result: result})
	testcheck.NoError(t, err)
	if decoded, err := decodeReply[R](line); err != nil || decoded != result {
		t.Fatalf("result changed across the wire: %+v %v", decoded, err)
	}
	reply, err := decodeControl[controlReply[map[string]jsontext.Value]](line)
	testcheck.NoError(t, err)
	for _, members := range incompleteMembers(reply.Result, required) {
		line, err := json.Marshal(controlReply[map[string]jsontext.Value]{Result: members})
		testcheck.NoError(t, err)
		if admitted, err := decodeReply[R](line); admitted != *new(R) || !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("invented %T evidence from %s: %+v %v", result, line, admitted, err)
		}
	}
}

func TestClientRequiresEveryResultMember(t *testing.T) {
	ref := AttemptRef{AttemptID: "attempt", Epoch: 1, RunnerID: "runner"}

	assertCompleteResult(t, AbsenceProof{AttemptRef: ref, FenceEpoch: 2}, "attemptId", "epoch", "runnerId", "fenceEpoch")
	assertCompleteResult(t, Observation{AttemptRef: ref, State: NotCreated, ProofID: "proof"}, "attemptId", "epoch", "runnerId", "state", "proofId")
}

func TestClientRejectsEvidenceForAnotherAttempt(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	socket := filepath.Join(directory, "socket")
	listener, err := server.Listen(socket)
	testcheck.NoError(t, err)
	defer listener.Close()
	client, err := NewClient(socket)
	testcheck.NoError(t, err)
	ref := AttemptRef{AttemptID: "child", Epoch: 1, RunnerID: "runner"}
	answer := func(reply string) <-chan error {
		replied := make(chan error, 1)
		go func() {
			connection, err := listener.Accept()
			if err == nil {
				defer connection.Close()
				if _, err = newControlConnection(connection).readLine(); err == nil {
					_, err = io.WriteString(connection, reply+"\n")
				}
			}
			replied <- err
		}()
		return replied
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	replied := answer(`{"result":{"attemptId":"child","epoch":2,"runnerId":"runner","state":"not_created","proofId":"exit"},"error":{"code":"capacity","message":"two processes run"}}`)
	observed, err := client.CloseAttempt(ctx, ref)
	if !errors.Is(err, ErrUnknown) || errors.Is(err, frame.ErrCapacity) || observed != (Observation{}) {
		t.Fatalf("foreign exit or diagnostic reached the caller: %+v %v", observed, err)
	}
	testcheck.NoError(t, <-replied)
	replied = answer(`{"result":{"attemptId":"sibling","epoch":1,"runnerId":"runner","fenceEpoch":2}}`)
	proof, err := client.ProveAbsent(ctx, ref)
	if !errors.Is(err, ErrUnknown) || proof != (AbsenceProof{}) {
		t.Fatalf("absence of a sibling reached the caller: %+v %v", proof, err)
	}
	testcheck.NoError(t, <-replied)
}

func listenerDirectory(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "frame-listener-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}

func openListenerServer(t *testing.T, directory string) *Server {
	t.Helper()
	server, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	return server
}

func assertSocketIdentity(t *testing.T, path string, original os.FileInfo) {
	t.Helper()
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("original socket was replaced: %v", err)
	}
}

func TestClosedServerAndListenerCannotReplaceSuccessorSocket(t *testing.T) {
	directory := listenerDirectory(t)
	first := openListenerServer(t, directory)
	path := filepath.Join(directory, "socket")
	old, err := first.Listen(path)
	testcheck.NoError(t, err)
	testcheck.NoError(t, first.Close())
	_, err = old.Accept()
	testcheck.ErrorIs(t, err, net.ErrClosed, "closed authority left its listener open")
	next := openListenerServer(t, directory)
	_, err = next.Listen(path)
	testcheck.NoError(t, err)
	original, err := os.Lstat(path)
	testcheck.NoError(t, err)
	if stale, err := first.Listen(path); !errors.Is(err, frame.ErrClosed) {
		if stale != nil {
			_ = stale.Close()
		}
		t.Fatalf("closed authority published an endpoint: %v", err)
	}
	assertSocketIdentity(t, path, original)
	testcheck.NoError(t, old.Close())
	assertSocketIdentity(t, path, original)
}

func TestListenerPublicationHasOneActiveOwner(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	path := filepath.Join(directory, "socket")
	first, err := server.Listen(path)
	testcheck.NoError(t, err)
	original, err := os.Lstat(path)
	testcheck.NoError(t, err)
	if duplicate, err := server.Listen(path); !errors.Is(err, ErrConflict) {
		if duplicate != nil {
			_ = duplicate.Close()
		}
		t.Fatalf("duplicate publication: %v", err)
	}
	assertSocketIdentity(t, path, original)
	testcheck.NoError(t, first.Close())
	_, err = server.Listen(path)
	testcheck.ErrorIs(t, err, nil, "released publication retained its slot")
	replacement, err := os.Lstat(path)
	testcheck.NoError(t, err)
	testcheck.NoError(t, first.Close())
	assertSocketIdentity(t, path, replacement)
}

func TestListenerCloseDoesNotUnlinkAReplacedPath(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	path := filepath.Join(directory, "socket")
	listener, err := server.Listen(path)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Remove(path))
	testcheck.NoError(t, os.WriteFile(path, []byte("another owner's file"), 0o600))
	original, err := os.Lstat(path)
	testcheck.NoError(t, err)
	testcheck.NoError(t, listener.Close())
	assertSocketIdentity(t, path, original)
}

func TestListenAndCloseSerializeDirectoryAuthority(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	path := filepath.Join(directory, "socket")
	start := make(chan struct{})
	var listener net.Listener
	var listenErr, closeErr error
	var concurrent sync.WaitGroup
	concurrent.Go(func() { <-start; listener, listenErr = server.Listen(path) })
	concurrent.Go(func() { <-start; closeErr = server.Close() })
	close(start)
	concurrent.Wait()
	if closeErr != nil || (listenErr != nil && !errors.Is(listenErr, frame.ErrClosed)) {
		t.Fatalf("concurrent authority transitions: listen=%v close=%v", listenErr, closeErr)
	}
	_, err := os.Lstat(path)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "closed authority retained a published socket")
	replacement := openListenerServer(t, directory)
	_, err = replacement.Listen(path)
	testcheck.NoError(t, err)
	original, err := os.Lstat(path)
	testcheck.NoError(t, err)
	if listener != nil {
		testcheck.NoError(t, listener.Close())
	}
	assertSocketIdentity(t, path, original)
}

func TestServerCloseJoinsItsAcceptedConnections(t *testing.T) {
	server, client, ctx := serveFixture(t)
	connection, err := client.dial(ctx)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	_, err = client.Identity(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.Close())
	testcheck.NoError(t, connection.SetReadDeadline(time.Now().Add(time.Second)))
	_, err = connection.Read(make([]byte, 1))
	testcheck.ErrorIs(t, err, io.EOF, "shutdown did not close its accepted connection")
	server.mu.Lock()
	served := server.listener.served
	server.mu.Unlock()
	if !served.Completed() {
		t.Fatal("directory authority was released before Serve joined")
	}
}

func TestServeRefusesListenersItDidNotPublish(t *testing.T) {
	directory := listenerDirectory(t)
	server := openListenerServer(t, directory)
	unowned, err := net.Listen("unix", filepath.Join(directory, "foreign"))
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = unowned.Close() })
	network, err := net.Listen("tcp4", "127.0.0.1:0")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = network.Close() })
	for _, listener := range []net.Listener{unowned, network} {
		testcheck.ErrorIs(t, server.Serve(context.Background(), listener), frame.ErrInvalid, "Serve adopted an independent publication owner")
	}
}
